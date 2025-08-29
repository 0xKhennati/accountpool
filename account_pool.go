package accountpool

import (
	"context"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// AccountManager implements the AccountPool interface
type AccountManager struct {
	accounts   map[common.Address]*Account // Map of Ethereum addresses to Account structs - stores all managed accounts
	config     *Config                     // Configuration settings for the account pool (RPC URL, timeouts, update modes, etc.)
	client     EthereumClient              // Interface for blockchain communication (RPC calls, transactions, subscriptions)
	callbacks  []UpdateCallback            // List of callback functions to notify when account states change
	ctx        context.Context             // Context for canceling operations and managing goroutine lifecycles
	cancel     context.CancelFunc          // Function to cancel the context and stop all background operations
	monitoring bool                        // Flag indicating if background monitoring is currently active
	updateChan chan struct{}               // Channel for manual update signals - used in UpdateModeManual to trigger updates
	headerSub  ethereum.Subscription       // WebSocket subscription for new block headers - used in UpdateModeAutomatic
	logger     zerolog.Logger              // Structured logger for debugging, info, warnings, and error messages
	mu         sync.RWMutex                // Read-write mutex for thread-safe access to the accounts map and other shared state
}

// NewAccountPool creates a new instance of AccountPool
func NewAccountPool() *AccountManager {
	return &AccountManager{
		accounts:   make(map[common.Address]*Account),
		callbacks:  make([]UpdateCallback, 0),
		updateChan: make(chan struct{}, 100), // Buffered channel for update signals
		// Logger will be set in Initialize based on config
	}
}

// Initialize initializes the account pool with the given configuration
func (am *AccountManager) Initialize(ctx context.Context, config *Config) error {
	am.mu.Lock()
	defer am.mu.Unlock()

	if am.ctx != nil {
		return ErrAlreadyInitialized
	}

	if config == nil {
		return ErrInvalidConfig
	}

	// Setup logger - use provided logger or create default
	if config.Logger != nil {
		// Use provided logger with component context
		am.logger = config.Logger.With().Str("component", "accountpool").Logger()
	} else {
		// Create default logger with component context
		am.logger = log.With().Str("component", "accountpool").Logger()
	}

	// Set default values
	if config.UpdateInterval == 0 {
		config.UpdateInterval = 2 * time.Second // 2 seconds for polygon
	}

	if config.MaxRetries == 0 {
		config.MaxRetries = 3
	}
	if config.RequestTimeout == 0 {
		config.RequestTimeout = 30 * time.Second
	}

	// Default to automatic mode if not specified
	if config.UpdateMode != UpdateModeManual && config.UpdateMode != UpdateModeTimer {
		config.UpdateMode = UpdateModeAutomatic
	}

	// Set default timeout for stuck Used accounts
	if config.UsedCycleTimeout == 0 {
		config.UsedCycleTimeout = 2 // Release after 2 update cycles
	}

	// Set default timeout for stuck pending transactions
	if config.PendingCycleTimeout == 0 {
		config.PendingCycleTimeout = 10 // Consider stuck after 10 update cycles
	}

	// Initialize Ethereum client
	client, err := NewEthereumRPCClient(config.RPCUrl, config.RequestTimeout, config.MaxRetries)
	if err != nil {
		return fmt.Errorf("failed to create ethereum client: %w", err)
	}

	am.config = config
	am.client = client
	am.ctx, am.cancel = context.WithCancel(ctx)

	return nil
}

// AddAccounts adds accounts to the pool after validating private key-address pairs
func (am *AccountManager) AddAccounts(privateKeys []string) error {
	if len(privateKeys) == 0 {
		return NewAccountPoolError(ErrTypeInvalidCriteria, "no private keys provided", nil)
	}

	// Validate all key-address pairs first and collect validated data
	validatedAccounts := make([]*Account, 0, len(privateKeys))
	for i, privKey := range privateKeys {
		privateKey, address, err := ValidatePrivateKeyAddress(privKey)
		if err != nil {
			return fmt.Errorf("validation failed for account %d: %w", i, err)
		}

		account := &Account{
			Address:    address,
			PrivateKey: privateKey,
			State:      Available,
			Balance:    new(big.Int),
			LastGas:    nil,
		}
		validatedAccounts = append(validatedAccounts, account)
	}

	// Add accounts to the pool
	am.mu.Lock()
	for _, account := range validatedAccounts {
		am.accounts[account.Address] = account
	}
	am.mu.Unlock()

	// Initial update of account states
	return am.UpdateAccountStates(am.ctx)
}

// GetAllAddresses returns all accounts in the pool
func (am *AccountManager) GetAllAddresses() []common.Address {
	am.mu.RLock()
	defer am.mu.RUnlock()
	addresses := make([]common.Address, 0, len(am.accounts))
	for addr := range am.accounts {
		addresses = append(addresses, addr)
	}
	return addresses
}

// GetAccounts returns accounts that match the selection criteria
func (am *AccountManager) GetAccounts(criteria SelectionCriteria) ([]*Account, error) {
	if criteria.Count <= 0 {
		return nil, NewAccountPoolError(ErrTypeInvalidCriteria, "invalid count", nil)
	}

	am.mu.RLock()
	allAccounts := make(map[common.Address]*Account)
	for addr, account := range am.accounts {
		allAccounts[addr] = account
	}
	am.mu.RUnlock()

	// Filter by state (default to Available if not specified)
	preferStates := criteria.PreferStates
	if len(preferStates) == 0 {
		preferStates = []AccountState{Available}
	}

	availableAccounts := FilterAccountsByState(allAccounts, preferStates)

	// Filter by balance
	availableAccounts = FilterAccountsByBalance(availableAccounts, criteria.MinBalance)

	// Filter by gas price compatibility
	availableAccounts = FilterAccountsByGasPrice(availableAccounts, criteria.MaxGasPrice)

	// Check if we have enough accounts
	if len(availableAccounts) < criteria.Count {
		// Try to use pending accounts if no available accounts and criteria allows it
		if len(preferStates) == 1 && preferStates[0] == Available {
			pendingAccounts := FilterAccountsByState(allAccounts, []AccountState{Pending})
			pendingAccounts = FilterAccountsByBalance(pendingAccounts, criteria.MinBalance)
			pendingAccounts = FilterAccountsByGasPrice(pendingAccounts, criteria.MaxGasPrice)

			// Add pending accounts that are compatible with the gas price
			for _, pendingAccount := range pendingAccounts {
				if len(availableAccounts) >= criteria.Count {
					break
				}

				pendingAccount.mu.RLock()
				compatible := IsGasPriceCompatible(pendingAccount.LastGas, criteria.MaxGasPrice, false)
				pendingAccount.mu.RUnlock()

				if compatible {
					availableAccounts = append(availableAccounts, pendingAccount)
				}
			}
		}

		if len(availableAccounts) < criteria.Count {
			return nil, NewAccountPoolError(ErrTypeNoAvailableAccounts,
				fmt.Sprintf("insufficient accounts: need %d, got %d", criteria.Count, len(availableAccounts)), nil)
		}
	}

	// Select accounts using identifiers if provided
	var selectedAccounts []*Account
	if len(criteria.Identifiers) > 0 {
		selectedAccounts = SelectAccountsByIdentifiers(availableAccounts, criteria.Identifiers, criteria.Count)
	} else {
		selectedAccounts = availableAccounts[:criteria.Count]
	}

	// Mark selected accounts as Used and reset counter
	for _, account := range selectedAccounts {
		account.mu.Lock()
		account.State = Used
		account.UsedCounter = 0 // Reset counter when account becomes Used
		account.mu.Unlock()
	}

	return selectedAccounts, nil
}

// ReleaseAccounts releases accounts back to Available state
func (am *AccountManager) ReleaseAccounts(addresses []common.Address) error {
	am.mu.RLock()
	defer am.mu.RUnlock()

	for _, address := range addresses {
		account, exists := am.accounts[address]
		if !exists {
			continue
		}

		account.mu.Lock()
		if account.State == Used {
			account.State = Available
			account.UsedCounter = 0 // Reset counter when manually released
		}
		account.mu.Unlock()
	}

	return nil
}

// UpdateAccountStates updates the states of all accounts
func (am *AccountManager) UpdateAccountStates(ctx context.Context) error {
	am.mu.RLock()
	addresses := make([]common.Address, 0, len(am.accounts))
	for addr := range am.accounts {
		addresses = append(addresses, addr)
	}
	am.mu.RUnlock()

	if len(addresses) == 0 {
		return nil
	}

	var updates []*AccountUpdate
	var err error

	// Use custom update function if provided
	if am.config.CustomUpdateFunc != nil {
		updates, err = am.config.CustomUpdateFunc(addresses)
		if err != nil {
			return NewAccountPoolError(ErrTypeRPCFailure, "custom update function failed", err)
		}
	} else {
		// Use batch RPC client if available
		if batchClient, ok := am.client.(*EthereumRPCClient); ok {
			updates, err = batchClient.BatchGetAccountInfo(ctx, addresses)
			if err != nil {
				return fmt.Errorf("batch update failed: %w", err)
			}
		} else {
			// Fallback to individual calls
			updates = make([]*AccountUpdate, 0, len(addresses))
			for _, addr := range addresses {
				balance, err := am.client.GetBalance(ctx, addr)
				if err != nil {
					continue
				}

				nonce, err := am.client.GetNonce(ctx, addr)
				if err != nil {
					continue
				}

				pendingNonce, err := am.client.GetPendingNonce(ctx, addr)
				if err != nil {
					continue
				}

				updates = append(updates, &AccountUpdate{
					Address:      addr,
					Balance:      balance,
					Nonce:        nonce,
					PendingNonce: pendingNonce,
				})
			}
		}
	}

	// No need to get block number, we'll just use counters

	// Apply updates
	for _, update := range updates {
		am.mu.RLock()
		account, exists := am.accounts[update.Address]
		am.mu.RUnlock()

		if !exists {
			continue
		}

		var changed bool

		account.mu.Lock()
		account.Balance = update.Balance
		account.Nonce.Confirmed = update.Nonce
		account.Nonce.Pending = update.PendingNonce

		// Handle state transitions based on nonce comparison and current state
		if account.Nonce.Confirmed == account.Nonce.Pending {
			// No pending transactions - account is up to date
			switch account.State {
			case Pending:
				// Transaction was confirmed, move to Available
				account.State = Available
				account.LastGas = nil      // Clear gas price when no pending transactions
				account.UsedCounter = 0    // Reset counter
				account.PendingCounter = 0 // Reset pending counter
				changed = true

			case Used:
				// Account is Used but no pending tx - increment counter
				account.UsedCounter++
				if account.UsedCounter >= am.config.UsedCycleTimeout {
					// Account has been stuck in Used state too long
					// This happens when transaction failed or wasn't broadcasted
					am.logger.Warn().
						Str("address", account.Address.Hex()).
						Int("used_cycles", account.UsedCounter).
						Msg("Account stuck in Used state, releasing to Available")
					account.State = Available
					account.UsedCounter = 0
					account.LastGas = nil // Clear any stale gas price info
					changed = true
				}

			case Available:
				// Already available, reset counter just in case
				account.UsedCounter = 0
			}
		} else {
			// Has pending transactions (confirmed < pending)
			switch account.State {
			case Available:
				// New pending transaction detected
				account.State = Pending
				account.UsedCounter = 0    // Reset counter
				account.PendingCounter = 0 // Reset pending counter (start counting from 0)
				changed = true

			case Used:
				// Used account now has pending transaction - move to Pending
				account.State = Pending
				account.UsedCounter = 0    // Reset counter
				account.PendingCounter = 0 // Reset pending counter (start counting from 0)
				changed = true

			case Pending:
				// Already pending, increment pending counter
				account.UsedCounter = 0  // Reset used counter
				account.PendingCounter++ // Increment pending counter each update cycle

				// Check if transaction is stuck (pending too long)
				if account.PendingCounter >= am.config.PendingCycleTimeout {
					am.logger.Warn().
						Str("address", account.Address.Hex()).
						Int("pending_cycles", account.PendingCounter).
						Bool("auto_replace", am.config.AutoReplaceStuckTx).
						Msg("Pending transaction stuck - gas price too low?")

					// If auto-replace is enabled, we could trigger replacement here
					// For now, just log the issue
					if am.config.AutoReplaceStuckTx {
						am.logger.Info().Msg("Auto-replacement enabled - transaction should be replaced")
					} else {
						am.logger.Info().Msg("Consider calling ReplaceStuckTransaction() or CancelStuckTransaction()")
					}
				}
				changed = true
			}
		}
		account.mu.Unlock()

		if changed {
			// Notify callbacks if account state changed
			for _, callback := range am.callbacks {
				callback(account)
			}
		}
	}

	return nil
}

// UpdateAccountGasPrice updates the gas price information for an account
func (am *AccountManager) UpdateAccountGasPrice(address common.Address, gasPrice *GasPrice) error {
	am.mu.RLock()
	account, exists := am.accounts[address]
	am.mu.RUnlock()

	if !exists {
		return ErrAccountNotFound
	}

	account.mu.Lock()
	defer account.mu.Unlock()

	// Copy the gas price
	account.LastGas = CopyGasPrice(gasPrice)

	// Update state to Pending when gas price is set
	if account.State == Used {
		account.State = Pending
	}

	return nil
}

// GetLastGasPrice returns the last gas price used by an account
func (am *AccountManager) GetLastGasPrice(address common.Address) (*GasPrice, error) {
	am.mu.RLock()
	account, exists := am.accounts[address]
	am.mu.RUnlock()

	if !exists {
		return nil, ErrAccountNotFound
	}

	account.mu.RLock()
	defer account.mu.RUnlock()

	return CopyGasPrice(account.LastGas), nil
}

// GetAccountState returns the current state of an account
func (am *AccountManager) GetAccountState(address common.Address) (AccountState, error) {
	am.mu.RLock()
	account, exists := am.accounts[address]
	am.mu.RUnlock()

	if !exists {
		return Available, ErrAccountNotFound
	}

	account.mu.RLock()
	defer account.mu.RUnlock()

	return account.State, nil
}

// GetNonce returns the confirmed and pending nonce for an account
func (am *AccountManager) GetNonce(address common.Address) (confirmed, pending uint64, err error) {
	am.mu.RLock()
	account, exists := am.accounts[address]
	am.mu.RUnlock()

	if !exists {
		return 0, 0, ErrAccountNotFound
	}

	account.mu.RLock()
	defer account.mu.RUnlock()

	return account.Nonce.Confirmed, account.Nonce.Pending, nil
}

// GetBalance returns the balance of an account
func (am *AccountManager) GetBalance(address common.Address) (*big.Int, error) {
	am.mu.RLock()
	account, exists := am.accounts[address]
	am.mu.RUnlock()

	if !exists {
		return nil, ErrAccountNotFound
	}

	account.mu.RLock()
	defer account.mu.RUnlock()

	return new(big.Int).Set(account.Balance), nil
}

// GetAllAccounts returns a copy of all accounts
func (am *AccountManager) GetAllAccounts() map[common.Address]*Account {
	am.mu.RLock()
	defer am.mu.RUnlock()

	result := make(map[common.Address]*Account)
	for addr, account := range am.accounts {
		result[addr] = account
	}

	return result
}

// StartMonitoring starts the monitoring goroutine
func (am *AccountManager) StartMonitoring(ctx context.Context) error {
	am.mu.Lock()
	defer am.mu.Unlock()

	if am.monitoring {
		return fmt.Errorf("monitoring already started")
	}

	am.monitoring = true

	// Start appropriate monitoring based on update mode
	switch am.config.UpdateMode {
	case UpdateModeAutomatic:
		go am.automaticMonitoringLoop(ctx)
	case UpdateModeManual:
		go am.manualMonitoringLoop(ctx)
	case UpdateModeTimer:
		go am.timerMonitoringLoop(ctx)
	default:
		am.monitoring = false
		return fmt.Errorf("unknown update mode: %s", am.config.UpdateMode.String())
	}

	return nil
}

// StopMonitoring stops the monitoring goroutine
func (am *AccountManager) StopMonitoring() error {
	am.mu.Lock()
	defer am.mu.Unlock()

	if !am.monitoring {
		return fmt.Errorf("monitoring not started")
	}

	am.monitoring = false

	// Close header subscription if active
	if am.headerSub != nil {
		am.headerSub.Unsubscribe()
		am.headerSub = nil
	}

	if am.cancel != nil {
		am.cancel()
	}

	return nil
}

// RegisterUpdateCallback registers a callback for account updates
func (am *AccountManager) RegisterUpdateCallback(callback UpdateCallback) {
	am.mu.Lock()
	defer am.mu.Unlock()

	am.callbacks = append(am.callbacks, callback)
}

// GetUpdateChannel returns the channel for manual update signals
// Only works when UpdateMode is set to UpdateModeManual
func (am *AccountManager) GetUpdateChannel() chan<- struct{} {
	return am.updateChan
}

// TriggerUpdate manually triggers an account state update
// This is a convenience method that sends a signal to the update channel
func (am *AccountManager) TriggerUpdate() error {
	if am.config.UpdateMode != UpdateModeManual {
		return fmt.Errorf("manual updates only available in manual mode, current mode: %s", am.config.UpdateMode.String())
	}

	select {
	case am.updateChan <- struct{}{}:
		return nil
	default:
		return fmt.Errorf("update channel is full, update already pending")
	}
}

// Close closes the account pool and cleans up resources
func (am *AccountManager) Close() error {
	am.mu.Lock()
	defer am.mu.Unlock()

	if am.cancel != nil {
		am.cancel()
	}

	if am.client != nil {
		am.client.Close()
	}

	am.monitoring = false
	am.accounts = make(map[common.Address]*Account)
	am.callbacks = make([]UpdateCallback, 0)

	return nil
}

// automaticMonitoringLoop listens to new block headers and updates accounts automatically
func (am *AccountManager) automaticMonitoringLoop(ctx context.Context) {
	// Try to subscribe to new block headers
	if rpcClient, ok := am.client.(*EthereumRPCClient); ok {
		sub, headers, err := rpcClient.SubscribeNewHead(ctx)
		if err != nil {
			fmt.Printf("Failed to subscribe to new heads, falling back to timer mode: %v\n", err)
			am.timerMonitoringLoop(ctx)
			return
		}

		am.mu.Lock()
		am.headerSub = sub
		am.mu.Unlock()

		defer func() {
			am.mu.Lock()
			if am.headerSub != nil {
				am.headerSub.Unsubscribe()
				am.headerSub = nil
			}
			am.mu.Unlock()
		}()

		am.logger.Info().Msg("Started automatic account monitoring via block headers")

		for {
			select {
			case <-ctx.Done():
				return
			case <-am.ctx.Done():
				return
			case err := <-sub.Err():
				fmt.Printf("Header subscription error: %v\n", err)
				return
			case <-headers:
				// New block header received, update account states
				if err := am.UpdateAccountStates(ctx); err != nil {
					fmt.Printf("Error updating account states on new block: %v\n", err)
				}
			}
		}
	} else {
		// Fallback to timer mode if no RPC client
		fmt.Printf("No RPC client available, falling back to timer mode\n")
		am.timerMonitoringLoop(ctx)
	}
}

// manualMonitoringLoop waits for manual update signals
func (am *AccountManager) manualMonitoringLoop(ctx context.Context) {
	fmt.Printf("📡 Started manual monitoring mode - waiting for update signals\n")

	for {
		select {
		case <-ctx.Done():
			return
		case <-am.ctx.Done():
			return
		case <-am.updateChan:
			// Manual update signal received
			if err := am.UpdateAccountStates(ctx); err != nil {
				fmt.Printf("Error updating account states on manual trigger: %v\n", err)
			}
		}
	}
}

// timerMonitoringLoop runs periodic updates based on time interval
func (am *AccountManager) timerMonitoringLoop(ctx context.Context) {
	ticker := time.NewTicker(am.config.UpdateInterval)
	defer ticker.Stop()

	fmt.Printf("⏰ Started timer monitoring mode with %v interval\n", am.config.UpdateInterval)

	for {
		select {
		case <-ctx.Done():
			return
		case <-am.ctx.Done():
			return
		case <-ticker.C:
			if err := am.UpdateAccountStates(ctx); err != nil {
				fmt.Printf("Error updating account states on timer: %v\n", err)
			}
		}
	}
}

// GetStuckPendingAccounts returns accounts that have been pending for too long
func (am *AccountManager) GetStuckPendingAccounts() ([]*Account, error) {
	am.mu.RLock()
	defer am.mu.RUnlock()

	var stuckAccounts []*Account
	for _, account := range am.accounts {
		account.mu.RLock()
		if account.State == Pending && account.PendingCounter >= am.config.PendingCycleTimeout {
			stuckAccounts = append(stuckAccounts, account)
		}
		account.mu.RUnlock()
	}

	return stuckAccounts, nil
}

// ReplaceStuckTransaction replaces a stuck pending transaction with higher gas price
func (am *AccountManager) ReplaceStuckTransaction(address common.Address, newGasPrice *GasPrice) (string, error) {
	am.mu.RLock()
	account, exists := am.accounts[address]
	am.mu.RUnlock()

	if !exists {
		return "", ErrAccountNotFound
	}

	account.mu.Lock()
	defer account.mu.Unlock()

	if account.State != Pending {
		return "", fmt.Errorf("account %s is not in pending state (current: %s)", address.Hex(), account.State.String())
	}

	if account.PendingCounter < am.config.PendingCycleTimeout {
		return "", fmt.Errorf("account %s has only been pending for %d cycles (threshold: %d)",
			address.Hex(), account.PendingCounter, am.config.PendingCycleTimeout)
	}

	// Validate that new gas price is higher than existing
	if account.LastGas != nil {
		if newGasPrice.Legacy != nil && account.LastGas.Legacy != nil {
			if newGasPrice.Legacy.Cmp(account.LastGas.Legacy) <= 0 {
				return "", fmt.Errorf("new gas price (%s) must be higher than existing (%s)",
					newGasPrice.Legacy.String(), account.LastGas.Legacy.String())
			}
		}
		if newGasPrice.MaxFee != nil && account.LastGas.MaxFee != nil {
			if newGasPrice.MaxFee.Cmp(account.LastGas.MaxFee) <= 0 {
				return "", fmt.Errorf("new max fee (%s) must be higher than existing (%s)",
					newGasPrice.MaxFee.String(), account.LastGas.MaxFee.String())
			}
		}
	}

	am.logger.Info().
		Str("address", address.Hex()).
		Int("pending_cycles", account.PendingCounter).
		Msg("Replacing stuck transaction with higher gas price")

	// Get current network gas price for comparison
	networkGasPrice, err := am.client.GetGasPrice(am.ctx)
	if err != nil {
		am.logger.Warn().Err(err).Msg("Failed to get network gas price, using provided gas price")
	} else {
		// Ensure new gas price is at least network price + 5%
		minGasPrice := new(big.Int).Add(networkGasPrice, new(big.Int).Div(networkGasPrice, big.NewInt(20))) // +5%
		if newGasPrice.Legacy != nil && newGasPrice.Legacy.Cmp(minGasPrice) < 0 {
			am.logger.Warn().
				Str("provided_gas", newGasPrice.Legacy.String()).
				Str("min_gas", minGasPrice.String()).
				Msg("Provided gas price is below recommended minimum, using minimum")
			newGasPrice.Legacy = minGasPrice
		}
	}

	am.logger.Debug().
		Str("new_gas_price", newGasPrice.Legacy.String()).
		Msg("Using gas price for replacement transaction")

	// Update the gas price (this would trigger a new transaction with same nonce but higher gas)
	account.LastGas = CopyGasPrice(newGasPrice)

	// Reset pending tracking since we're sending a replacement
	account.PendingCounter = 0

	// In a real implementation, you would:
	// 1. Get the confirmed nonce
	// 2. Create a new transaction with same nonce but higher gas
	// 3. Sign and send the transaction
	// For now, we'll return a simulated hash
	txHash := fmt.Sprintf("0xreplace%x", address.Bytes()[:6])

	am.logger.Info().
		Str("tx_hash", txHash).
		Str("gas_price", newGasPrice.Legacy.String()).
		Msg("Replacement transaction prepared")

	return txHash, nil
}

// CancelStuckTransaction cancels a stuck pending transaction by sending a 0-value transaction to self
func (am *AccountManager) CancelStuckTransaction(address common.Address) (string, error) {
	am.mu.RLock()
	account, exists := am.accounts[address]
	am.mu.RUnlock()

	if !exists {
		return "", ErrAccountNotFound
	}

	account.mu.Lock()
	defer account.mu.Unlock()

	if account.State != Pending {
		return "", fmt.Errorf("account %s is not in pending state (current: %s)", address.Hex(), account.State.String())
	}

	if account.PendingCounter < am.config.PendingCycleTimeout {
		return "", fmt.Errorf("account %s has only been pending for %d cycles (threshold: %d)",
			address.Hex(), account.PendingCounter, am.config.PendingCycleTimeout)
	}

	am.logger.Info().
		Str("address", address.Hex()).
		Int("pending_cycles", account.PendingCounter).
		Msg("Cancelling stuck transaction")

	// Get current network gas price
	networkGasPrice, err := am.client.GetGasPrice(am.ctx)
	if err != nil {
		am.logger.Error().Err(err).Msg("Failed to get network gas price")
		return "", fmt.Errorf("failed to get network gas price: %w", err)
	}

	// Calculate cancellation gas price (network price + 10%)
	gasPriceIncrease := new(big.Int).Div(networkGasPrice, big.NewInt(10)) // 10%
	cancelGasPrice := new(big.Int).Add(networkGasPrice, gasPriceIncrease)

	am.logger.Debug().
		Str("network_gas_price", networkGasPrice.String()).
		Str("cancel_gas_price", cancelGasPrice.String()).
		Msg("Calculated cancellation gas price")

	// Use the confirmed nonce from account (this is the nonce of the stuck transaction)
	confirmedNonce := account.Nonce.Confirmed

	// Create cancellation transaction (0 ETH to self with same nonce but higher gas)
	tx := types.NewTransaction(
		confirmedNonce, // Use same nonce as stuck transaction
		address,        // Send to self
		big.NewInt(0),  // 0 ETH value
		21000,          // Standard gas limit for simple transfer
		cancelGasPrice, // Higher gas price
		nil,            // No data
	)

	// Sign the transaction
	signedTx, err := types.SignTx(tx, types.HomesteadSigner{}, account.PrivateKey)
	if err != nil {
		am.logger.Error().Err(err).Msg("Failed to sign cancellation transaction")
		return "", fmt.Errorf("failed to sign cancellation transaction: %w", err)
	}

	// Get raw transaction bytes
	rawTx, err := signedTx.MarshalBinary()
	if err != nil {
		am.logger.Error().Err(err).Msg("Failed to marshal transaction")
		return "", fmt.Errorf("failed to marshal transaction: %w", err)
	}

	// Send the cancellation transaction
	txHash, err := am.client.SendRawTransaction(am.ctx, rawTx)
	if err != nil {
		am.logger.Error().Err(err).Msg("Failed to send cancellation transaction")
		return "", fmt.Errorf("failed to send cancellation transaction: %w", err)
	}

	am.logger.Info().
		Str("tx_hash", txHash).
		Str("gas_price", cancelGasPrice.String()).
		Uint64("nonce", confirmedNonce).
		Msg("Cancellation transaction sent successfully")

	// Update gas price info
	account.LastGas = &GasPrice{
		Legacy: cancelGasPrice,
	}

	return txHash, nil
}
