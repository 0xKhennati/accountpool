package accountpool

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// ========================================
// ACCOUNT STATE MANAGEMENT
// ========================================

// GetAccounts selects accounts deterministically starting from a hash-based index.
// It skips Used/Pending accounts and returns Available accounts with sufficient balance.
// Returns up to the requested count, but will return fewer if not enough Available accounts exist.
// Only returns an error if NO Available accounts are found.
// This method is thread-safe and uses a single mutex for the entire operation.
func (am *AccountManager) GetAccounts(criteria SelectionCriteria) ([]*Account, error) {
	// Input validation
	if criteria.Count <= 0 {
		return nil, NewAccountPoolError(ErrTypeInvalidCriteria, "count must be positive", nil)
	}

	// Early return for empty pool
	if am.totalAccounts == 0 {
		return nil, NewAccountPoolError(ErrTypeNoAvailableAccounts, "no accounts configured", nil)
	}

	am.mu.Lock()
	defer am.mu.Unlock()

	if len(criteria.Identifiers) == 0 {
		return nil, NewAccountPoolError(ErrTypeInvalidCriteria, "no identifiers provided", nil)
	}

	// Calculate starting index once

	startIndex, err := GenerateConsistentIndex(criteria.Identifiers, am.totalAccounts)
	if err != nil {
		return nil, err
	}

	// Initialize result slice without pre-allocating capacity
	// We don't know how many Available accounts exist, so let it grow naturally
	result := make([]*Account, 0)

	// Track account states for diagnostic information
	var usedCount, pendingCount, insufficientBalanceCount int

	// Single pass selection with early termination when requested count is reached
	for i := 0; i < am.totalAccounts; i++ {
		if len(result) == criteria.Count {
			break // Found requested number of accounts
		}

		idx := (startIndex + i) % am.totalAccounts
		account := am.sortedAccounts[idx]

		// Skip invalid accounts (defensive programming)
		if account == nil {
			continue
		}

		// Check account state and balance for diagnostics
		switch account.State {
		case Available:
			if criteria.MinBalance == nil || account.Balance.Cmp(criteria.MinBalance) >= 0 {
				result = append(result, account)
			} else {
				insufficientBalanceCount++
			}
		case Used:
			usedCount++
		case Pending:
			pendingCount++
		}
	}

	// Return error with diagnostic information if NO accounts are available
	if len(result) == 0 {
		errorMsg := fmt.Sprintf("no available accounts found: %d used, %d pending", usedCount, pendingCount)
		if insufficientBalanceCount > 0 {
			errorMsg += fmt.Sprintf(", %d insufficient balance", insufficientBalanceCount)
		}
		return nil, NewAccountPoolError(ErrTypeNoAvailableAccounts, errorMsg, nil)
	}

	// Atomically update all selected accounts
	for _, account := range result {
		account.State = Used
		account.UsedCounter = 0
	}

	return result, nil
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
	// Use cached addresses list - no need to rebuild every call
	am.mu.RLock()
	addresses := am.cachedAddresses
	am.mu.RUnlock()

	if len(addresses) == 0 {
		return NewAccountPoolError(ErrTypeNoAvailableAccounts, "no accounts configured", nil)
	}

	var updates []*AccountUpdate
	var err error

	if am.config.UseCustomRPCFunction {
		// Use custom eth_getAccountsData method (1 call for all accounts)
		accountsData, err := am.client.GetAccountsData(ctx, addresses)
		if err != nil {
			return NewAccountPoolError(ErrTypeRPCFailure, "custom eth_getAccountsData failed", err)
		}

		// Convert AccountData to AccountUpdate format
		am.logger.Debug().Int("accounts", len(accountsData)).Msg("Using custom eth_getAccountsData method")
		updates = make([]*AccountUpdate, 0, len(accountsData))
		for _, data := range accountsData {
			// Convert hexutil types back to native Go types
			var balance *big.Int
			if data.Balance != nil {
				balance = (*big.Int)(data.Balance)
			}

			var nonce uint64
			if data.Nonce != nil {
				nonce = uint64(*data.Nonce)
			}

			var pendingNonce uint64
			if data.PendingNonce != nil {
				pendingNonce = uint64(*data.PendingNonce)
			}

			updates = append(updates, &AccountUpdate{
				Address:      data.Account,
				Balance:      balance,
				Nonce:        nonce,
				PendingNonce: pendingNonce,
			})
		}
	} else {
		// Use standard RPC methods (600 calls for 200 accounts)
		// Method 1: Try batch RPC calls first
		if batchClient, ok := am.client.(*EthereumRPCClient); ok {
			updates, err = batchClient.BatchGetAccountInfo(ctx, addresses)
			if err != nil {
				am.logger.Debug().Err(err).Msg("Batch RPC failed, falling back to individual calls")

				// Method 2: Fallback to individual calls
				updates = make([]*AccountUpdate, 0, len(addresses))
				for _, addr := range addresses {
					balance, err := am.client.GetBalance(ctx, addr)
					if err != nil {
						am.logger.Error().Err(err).Str("address", addr.Hex()).Msg("Failed to get balance")
						continue
					}

					nonce, err := am.client.GetNonce(ctx, addr)
					if err != nil {
						am.logger.Error().Err(err).Str("address", addr.Hex()).Msg("Failed to get nonce")
						continue
					}

					pendingNonce, err := am.client.GetPendingNonce(ctx, addr)
					if err != nil {
						am.logger.Error().Err(err).Str("address", addr.Hex()).Msg("Failed to get pending nonce")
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
		} else {
			// Direct individual calls if not EthereumRPCClient
			updates = make([]*AccountUpdate, 0, len(addresses))
			for _, addr := range addresses {
				balance, err := am.client.GetBalance(ctx, addr)
				if err != nil {
					am.logger.Error().Err(err).Str("address", addr.Hex()).Msg("Failed to get balance")
					continue
				}

				nonce, err := am.client.GetNonce(ctx, addr)
				if err != nil {
					am.logger.Error().Err(err).Str("address", addr.Hex()).Msg("Failed to get nonce")
					continue
				}

				pendingNonce, err := am.client.GetPendingNonce(ctx, addr)
				if err != nil {
					am.logger.Error().Err(err).Str("address", addr.Hex()).Msg("Failed to get pending nonce")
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

	var shouldCancelStuckTransactions []*Account
	// Apply updates
	for _, update := range updates {
		am.mu.RLock()
		account, exists := am.accounts[update.Address]
		am.mu.RUnlock()

		if !exists {
			am.logger.Error().Str("address", update.Address.Hex()).Msg("Account not found")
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
				account.UsedCounter = 0    // Reset counter
				account.PendingCounter = 0 // Reset pending counter
				changed = true

			case Used:
				// Account is Used but no pending tx - increment counter
				account.UsedCounter++
				if account.UsedCounter >= am.config.UsedCycleTimeout {
					// Account has been stuck in Used state too long
					// This happens when transaction failed or wasn't broadcasted
					am.logger.Debug().
						Str("address", account.Address.Hex()).
						Int("used_cycles", account.UsedCounter).
						Msg("Account stuck in Used state, releasing to Available")
					account.State = Available
					account.UsedCounter = 0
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
						Msg("Pending transaction stuck")

					shouldCancelStuckTransactions = append(shouldCancelStuckTransactions, account)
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
	if len(shouldCancelStuckTransactions) > 0 {
		go am.CancelStuckTransactions(shouldCancelStuckTransactions...)
	}

	return nil
}

// ========================================
// STATE QUERIES
// ========================================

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

// GetAllAddresses returns all account addresses in the pool
func (am *AccountManager) GetAllAddresses() []common.Address {
	am.mu.RLock()
	defer am.mu.RUnlock()
	addresses := make([]common.Address, 0, len(am.accounts))
	for addr := range am.accounts {
		addresses = append(addresses, addr)
	}
	return addresses
}

// ========================================
// MONITORING AND EVENTS
// ========================================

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
		am.logger.Debug().Msg("Starting automatic monitoring mode")
		go am.automaticMonitoringLoop(ctx)
	case UpdateModeManual:
		am.logger.Debug().Msg("Starting manual monitoring mode")
		go am.manualMonitoringLoop(ctx)
	case UpdateModeTimer:
		am.logger.Debug().Msg("Starting timer monitoring mode")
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

// ========================================
// MANUAL UPDATE CONTROL
// ========================================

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

// ========================================
// STUCK TRANSACTION MANAGEMENT
// ========================================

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

// CancelStuckTransaction cancels a stuck pending transaction by sending a 0-value transaction to self
func (am *AccountManager) CancelStuckTransaction(address common.Address) (string, error) {
	am.mu.RLock()
	account, exists := am.accounts[address]
	am.mu.RUnlock()

	if !exists {
		return "", ErrAccountNotFound
	}

	// Call the internal cancellation method
	go am.CancelStuckTransactions(account)

	return "cancellation_initiated", nil
}

// CancelStuckTransactions cancels stuck transactions for one or more accounts.
// Can be called with a single account or multiple accounts:
//
//	CancelStuckTransactions(account1)
//	CancelStuckTransactions(account1, account2, account3)
//	CancelStuckTransactions(accountSlice...)
func (am *AccountManager) CancelStuckTransactions(accounts ...*Account) error {
	if len(accounts) == 0 {
		return NewAccountPoolError(ErrTypeInvalidCriteria, "no accounts provided", nil)
	}

	// Initialize Ethereum client
	client, err := NewEthereumRPCClient(am.config.RPCUrl, am.config.RequestTimeout, am.config.MaxRetries)
	if err != nil {
		return fmt.Errorf("failed to create ethereum client: %w", err)
	}
	defer client.Close()

	// Cancel transactions for all provided accounts
	for _, account := range accounts {
		if account != nil {
			am.cancelStuckTransactionInternal(client, account)
		}
	}

	return nil
}

// cancelStuckTransactionInternal is the internal implementation of CancelStuckTransaction
// This function is thread-safe and can be called from multiple goroutines
func (am *AccountManager) cancelStuckTransactionInternal(client *EthereumRPCClient, account *Account) {
	// Check if this address is already being cancelled
	am.cancelMu.Lock()
	if am.cancellingTx[account.Address] {
		am.cancelMu.Unlock()
		am.logger.Debug().
			Str("address", account.Address.Hex()).
			Msg("Cancellation already in progress for this address")
		return
	}
	am.cancellingTx[account.Address] = true
	am.cancelMu.Unlock()

	// Ensure we clean up the tracking when done
	defer func() {
		am.cancelMu.Lock()
		delete(am.cancellingTx, account.Address)
		am.cancelMu.Unlock()
	}()

	// Use semaphore to limit concurrent cancellations
	select {
	case am.cancelSemaphore <- struct{}{}:
		// Got semaphore, proceed
		defer func() { <-am.cancelSemaphore }()
	case <-am.ctx.Done():
		// Context cancelled, abort
		return
	default:
		// Too many concurrent cancellations, skip this one
		am.logger.Warn().
			Str("address", account.Address.Hex()).
			Msg("Too many concurrent cancellations, skipping")
		return
	}

	account.mu.Lock()
	defer account.mu.Unlock()

	if account.State != Pending {
		return
	}

	if account.PendingCounter < am.config.PendingCycleTimeout {
		am.logger.Info().
			Str("address", account.Address.Hex()).
			Int("pending_counter", account.PendingCounter).
			Int("pending_cycle_timeout", am.config.PendingCycleTimeout).
			Msg("Account has not been stuck long enough")
		return
	}

	// Create a timeout context for RPC calls to prevent hanging
	rpcCtx, cancel := context.WithTimeout(am.ctx, am.config.RequestTimeout)
	defer cancel()

	// Get current network gas price
	networkGasPrice, err := client.GetGasPrice(rpcCtx)
	if err != nil {
		am.logger.Error().Err(err).Msg("Failed to get network gas price")
		return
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
		confirmedNonce,  // Use same nonce as stuck transaction
		account.Address, // Send to self
		big.NewInt(0),   // 0 ETH value
		21000,           // Standard gas limit for simple transfer
		cancelGasPrice,  // Higher gas price
		nil,             // No data
	)

	// Use chain ID from config for EIP-155 compliance
	if am.config.ChainID == nil {
		am.logger.Error().Msg("Chain ID not configured - required for EIP-155 transaction signing")
		return
	}

	// Sign the transaction with EIP-155 (replay protection)
	signer := types.NewEIP155Signer(am.config.ChainID)
	signedTx, err := types.SignTx(tx, signer, account.PrivateKey)
	if err != nil {
		am.logger.Error().Err(err).Msg("Failed to sign cancellation transaction")
		return
	}

	// Get raw transaction bytes
	rawTx, err := signedTx.MarshalBinary()
	if err != nil {
		am.logger.Error().Err(err).Msg("Failed to marshal transaction")
		return
	}

	// Send the cancellation transaction
	txHash, err := client.SendRawTransaction(rpcCtx, rawTx)
	if err != nil {
		am.logger.Error().Err(err).Msg("Failed to send cancellation transaction")
		return
	}

	am.logger.Info().
		Str("tx_hash", txHash).
		Msg("Stuck transaction cancelled")

	// Reset pending counter since we've initiated cancellation
	account.PendingCounter = 0
}

// ========================================
// ACCOUNT HELPER METHODS
// ========================================

// GetNonce returns the confirmed and pending nonce for an account (Account method)
func (a *Account) GetNonce() (confirmed, pending uint64) {
	a.mu.RLock()
	defer a.mu.RUnlock()

	return a.Nonce.Confirmed, a.Nonce.Pending
}

// GetBalance returns the balance of an account (Account method)
func (a *Account) GetBalance() (*big.Int, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()

	return new(big.Int).Set(a.Balance), nil
}

// GetAddress returns the address of an account (Account method)
func (a *Account) GetAddress() common.Address {
	return a.Address
}

// GetPrivateKey returns the private key of an account (Account method)
func (a *Account) GetPrivateKey() *ecdsa.PrivateKey {
	return a.PrivateKey
}
