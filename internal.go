package accountpool

import (
	"context"
	"fmt"
	"math/big"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/rs/zerolog"
)

// AccountManager implements the AccountPool interface.
// Fields are ordered for optimal memory alignment and cache locality.
type AccountManager struct {
	// 8-byte aligned: pointers, slices, maps, channels, interfaces
	accounts        map[common.Address]*Account // Map of Ethereum addresses to Account structs - stores all managed accounts
	config          *Config                     // Configuration settings for the account pool (RPC URL, timeouts, update modes, etc.)
	client          EthereumClient              // Interface for blockchain communication (RPC calls, transactions, subscriptions)
	callbacks       []UpdateCallback            // List of callback functions to notify when account states change
	ctx             context.Context             // Context for canceling operations and managing goroutine lifecycles
	cancel          context.CancelFunc          // Function to cancel the context and stop all background operations
	sortedAccounts  []*Account                  // Pre-sorted list of account pointers for deterministic and efficient account selection - eliminates map lookups
	cachedAddresses []common.Address            // Cached list of addresses for UpdateAccountStates - updated only when accounts change
	updateChan      chan struct{}               // Channel for manual update signals - used in UpdateModeManual to trigger updates
	headerSub       ethereum.Subscription       // WebSocket subscription for new block headers - used in UpdateModeAutomatic
	cancelSemaphore chan struct{}               // Semaphore to limit concurrent cancellation operations
	cancellingTx    map[common.Address]bool     // Track addresses currently being cancelled to prevent duplicates

	// 8-byte aligned: mutexes and logger
	mu       sync.RWMutex   // Read-write mutex for thread-safe access to the accounts map and other shared state
	cancelMu sync.Mutex     // Mutex for cancellingTx map
	logger   zerolog.Logger // Structured logger for debugging, info, warnings, and error messages

	// 4-byte aligned: integers and booleans
	totalAccounts int  // Cached count of total accounts - set once at initialization to avoid len() calls
	monitoring    bool // Flag indicating if background monitoring is currently active
}

// NewAccountPool creates a new instance of AccountPool
func NewAccountPool() *AccountManager {
	return &AccountManager{
		accounts:        make(map[common.Address]*Account),
		callbacks:       make([]UpdateCallback, 0),
		updateChan:      make(chan struct{}, 100), // Buffered channel for update signals
		cancelSemaphore: make(chan struct{}, 3),   // Allow max 3 concurrent cancellations
		cancellingTx:    make(map[common.Address]bool),
		// Logger will be set in Initialize based on config
	}
}

// ========================================
// INITIALIZATION AND CONFIGURATION
// ========================================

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
	if config.Logger == nil {
		am.logger = NewLogger(LoggerConfig{
			Level:      zerolog.InfoLevel,
			Output:     os.Stdout,
			Pretty:     true,
			TimeFormat: time.RFC3339,
			Service:    "accountpool",
		})
	} else {
		am.logger = *config.Logger
	}

	// Set default values
	if config.UpdateInterval == 0 {
		config.UpdateInterval = 2 * time.Second // 2 seconds for polygon
	}

	if config.MaxRetries == 0 {
		config.MaxRetries = 3
	}
	if config.RequestTimeout == 0 {
		config.RequestTimeout = 5 * time.Second
	}

	// Validate required ChainID for EIP-155 transaction signing
	if config.ChainID == nil {
		return NewAccountPoolError(ErrTypeInvalidConfig, "ChainID is required for EIP-155 transaction signing", nil)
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
		privateKey, address, err := validatePrivateKeyAddress(privKey)
		if err != nil {
			return fmt.Errorf("validation failed for account %d: %w", i, err)
		}

		account := &Account{
			Address:    address,
			PrivateKey: privateKey,
			State:      Available,
			Balance:    new(big.Int),
		}
		validatedAccounts = append(validatedAccounts, account)
	}

	// Add accounts to the pool
	am.mu.Lock()
	for _, account := range validatedAccounts {
		am.accounts[account.Address] = account
	}

	// Update sorted accounts for efficient deterministic selection
	am.updateSortedAccounts()

	// log the accounts
	for index, account := range validatedAccounts {
		am.logger.Info().Int("index", index).Str("address", account.Address.Hex()).Msg("sorted accounts")
	}

	am.mu.Unlock()

	am.logger.Info().Int("count", len(validatedAccounts)).Msg("loaded accounts")
	// Initial update of account states
	return am.UpdateAccountStates(am.ctx)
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

// ========================================
// INTERNAL/PRIVATE MONITORING METHODS
// ========================================

// automaticMonitoringLoop listens to new block headers and updates accounts automatically
func (am *AccountManager) automaticMonitoringLoop(ctx context.Context) {
	// Try to subscribe to new block headers
	if rpcClient, ok := am.client.(*EthereumRPCClient); ok {
		sub, headers, err := rpcClient.SubscribeNewHead(ctx)
		if err != nil {
			am.logger.Warn().Err(err).Msg("Failed to subscribe to new heads, falling back to timer mode")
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

		am.logger.Debug().Msg("Started automatic account monitoring via block headers")

		for {
			select {
			case <-ctx.Done():
				return
			case <-am.ctx.Done():
				return
			case err := <-sub.Err():
				am.logger.Error().Err(err).Msg("Header subscription error")
				return
			case <-headers:
				// New block header received, update account states
				if err := am.UpdateAccountStates(ctx); err != nil {
					am.logger.Error().Err(err).Msg("Error updating account states on new block")
				}
			}
		}
	} else {
		// Fallback to timer mode if no RPC client
		am.logger.Warn().Msg("No RPC client available, falling back to timer mode")
		am.timerMonitoringLoop(ctx)
	}
}

// manualMonitoringLoop waits for manual update signals
func (am *AccountManager) manualMonitoringLoop(ctx context.Context) {
	am.logger.Debug().Msg("Started manual monitoring mode - waiting for update signals")

	for {
		select {
		case <-ctx.Done():
			return
		case <-am.ctx.Done():
			return
		case <-am.updateChan:
			// Manual update signal received
			if err := am.UpdateAccountStates(ctx); err != nil {
				am.logger.Error().Err(err).Msg("Error updating account states on manual trigger")
			}
		}
	}
}

// timerMonitoringLoop runs periodic updates based on time interval
func (am *AccountManager) timerMonitoringLoop(ctx context.Context) {
	ticker := time.NewTicker(am.config.UpdateInterval)
	defer ticker.Stop()

	am.logger.Debug().
		Str("interval", am.config.UpdateInterval.String()).
		Msg("Started timer monitoring mode")

	for {
		select {
		case <-ctx.Done():
			return
		case <-am.ctx.Done():
			return
		case <-ticker.C:
			if err := am.UpdateAccountStates(ctx); err != nil {
				am.logger.Error().Err(err).Msg("Error updating account states on timer")
			}
		}
	}
}

// ========================================
// INTERNAL HELPER METHODS
// ========================================

// updateSortedAccounts updates the sorted accounts slice and cached addresses for efficient access
// This method should be called while holding the write lock (am.mu.Lock())
func (am *AccountManager) updateSortedAccounts() {
	accountCount := len(am.accounts)
	am.sortedAccounts = make([]*Account, 0, accountCount)
	am.cachedAddresses = make([]common.Address, 0, accountCount)

	// Collect all accounts and addresses
	for addr, account := range am.accounts {
		am.sortedAccounts = append(am.sortedAccounts, account)
		am.cachedAddresses = append(am.cachedAddresses, addr)
	}

	// Sort accounts consistently by their address hex representation (case-insensitive)
	sort.Slice(am.sortedAccounts, func(i, j int) bool {
		return strings.ToLower(am.sortedAccounts[i].Address.Hex()) < strings.ToLower(am.sortedAccounts[j].Address.Hex())
	})

	// Sort addresses to match the sorted accounts order
	sort.Slice(am.cachedAddresses, func(i, j int) bool {
		return strings.ToLower(am.cachedAddresses[i].Hex()) < strings.ToLower(am.cachedAddresses[j].Hex())
	})

	// Cache the total count to avoid len() calls during GetAccounts
	am.totalAccounts = len(am.sortedAccounts)
}
