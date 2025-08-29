package accountpool

import (
	"context"
	"crypto/ecdsa"
	"math/big"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/rs/zerolog"
)

// AccountState represents the current state of an account
type AccountState int

const (
	Available AccountState = iota
	Used
	Pending
)

// String returns the string representation of AccountState
func (as AccountState) String() string {
	switch as {
	case Available:
		return "available"
	case Used:
		return "used"
	case Pending:
		return "pending"
	default:
		return "unknown"
	}
}

// GasPrice represents gas pricing for both legacy and EIP1559 transactions
type GasPrice struct {
	Legacy         *big.Int // Gas price in wei for Type 0 (legacy) transactions - single price for all gas
	MaxFee         *big.Int // Maximum fee per gas in wei for Type 2 (EIP1559) transactions - total fee cap
	MaxPriorityFee *big.Int // Maximum priority fee per gas in wei for Type 2 (EIP1559) transactions - miner tip
}

// Account represents a single Ethereum account with its current state
type Account struct {
	Address    common.Address    // Ethereum address derived from the private key (e.g., 0x742d35Cc6634C0532925a3b8D5c4c9c)
	PrivateKey *ecdsa.PrivateKey // Private key for signing transactions - kept in memory for fast access
	State      AccountState      // Current state: Available, Used, or Pending - controls account selection logic
	Balance    *big.Int          // Current ETH balance in wei - updated on each blockchain sync
	Nonce      struct {          // Transaction nonce tracking for proper transaction ordering
		Confirmed uint64 // Last confirmed nonce on blockchain - used for new transactions
		Pending   uint64 // Highest pending nonce in mempool - tracks unconfirmed transactions
	}
	LastGas        *GasPrice    // Gas price of the last transaction sent by this account - cleared when account becomes Available
	UsedCounter    int          // Counter for how many update cycles the account has been in Used state - auto-releases stuck Used accounts
	PendingCounter int          // Counter for how many update cycles the account has been Pending - detects stuck transactions
	mu             sync.RWMutex // Read-write mutex for thread-safe access to account fields during concurrent operations
}

// UpdateMode defines how account states are updated
type UpdateMode int

const (
	// UpdateModeAutomatic automatically listens to new block headers and updates accounts
	UpdateModeAutomatic UpdateMode = iota
	// UpdateModeManual waits for manual signals to update accounts
	UpdateModeManual
	// UpdateModeTimer updates accounts on a fixed time interval (fallback mode)
	UpdateModeTimer
)

// String returns the string representation of UpdateMode
func (um UpdateMode) String() string {
	switch um {
	case UpdateModeAutomatic:
		return "automatic"
	case UpdateModeManual:
		return "manual"
	case UpdateModeTimer:
		return "timer"
	default:
		return "unknown"
	}
}

// Config holds the configuration for the account pool
type Config struct {
	RPCUrl              string                                           // Ethereum RPC URL (supports http://, https://, ws://, wss://) - e.g., "https://mainnet.infura.io/v3/KEY"
	ChainID             *big.Int                                         // Blockchain chain ID for EIP-155 transaction signing (1=Ethereum, 137=Polygon, 56=BSC)
	UpdateMode          UpdateMode                                       // How to trigger account updates: Automatic (WebSocket), Manual (channel), or Timer (interval)
	UpdateInterval      time.Duration                                    // Time interval for timer mode updates and fallback when WebSocket fails (default: 12 seconds)
	CustomUpdateFunc    func([]common.Address) ([]*AccountUpdate, error) // Optional batch function to update multiple accounts in one call - more efficient than individual RPC calls
	MaxRetries          int                                              // Maximum number of retry attempts for failed RPC calls (default: 3)
	RequestTimeout      time.Duration                                    // Timeout for individual RPC requests to prevent hanging calls (default: 5 seconds) using local node is recommended
	UsedCycleTimeout    int                                              // Number of update cycles before auto-releasing stuck Used accounts back to Available (default: 2)
	PendingCycleTimeout int                                              // Number of update cycles before flagging Pending transactions as stuck and eligible for replacement (default: 10)
	Logger              *zerolog.Logger                                  // Optional external logger instance - if nil, creates default logger with component="accountpool"
}

// AccountUpdate represents the update data for an account
type AccountUpdate struct {
	Address      common.Address // Ethereum address being updated
	Balance      *big.Int       // Current balance in wei from the blockchain
	Nonce        uint64         // Confirmed nonce (latest transaction count) on blockchain
	PendingNonce uint64         // Pending nonce (including unconfirmed transactions) in mempool
}

// SelectionCriteria defines parameters for account selection
type SelectionCriteria struct {
	Count        int            // Number of accounts to select (e.g., 5 for 5 parallel transactions)
	Identifiers  []string       // String identifiers for consistent account selection across multiple bots (hashed for deterministic selection)
	MinBalance   *big.Int       // Minimum balance required in wei (accounts below this are excluded)
	MaxGasPrice  *GasPrice      // Maximum gas price filter (accounts with higher LastGas are excluded)
	PreferStates []AccountState // Preferred account states in priority order (e.g., [Available, Pending])
}

// AccountPool interface defines the methods that must be implemented
type AccountPool interface {
	// Initialization and configuration
	Initialize(ctx context.Context, config *Config) error
	AddAccounts(privateKeys, addresses []string) error

	// Account state management
	GetAccounts(criteria SelectionCriteria) ([]*Account, error)
	ReleaseAccounts(addresses []common.Address) error
	UpdateAccountStates(ctx context.Context) error

	// Gas price tracking
	UpdateAccountGasPrice(address common.Address, gasPrice *GasPrice) error
	GetLastGasPrice(address common.Address) (*GasPrice, error)

	// State queries
	GetAccountState(address common.Address) (AccountState, error)
	GetNonce(address common.Address) (confirmed, pending uint64, err error)
	GetBalance(address common.Address) (*big.Int, error)
	GetAllAccounts() map[common.Address]*Account

	// Monitoring and events
	StartMonitoring(ctx context.Context) error
	StopMonitoring() error
	RegisterUpdateCallback(func(*AccountUpdate))

	// Manual update control (only for UpdateModeManual)
	GetUpdateChannel() chan<- struct{}
	TriggerUpdate() error

	// Stuck transaction management
	GetStuckPendingAccounts() ([]*Account, error)
	ReplaceStuckTransaction(address common.Address, newGasPrice *GasPrice) (string, error)
	CancelStuckTransaction(address common.Address) (string, error)

	// Cleanup
	Close() error
}

// EthereumClient interface defines required blockchain interaction methods
type EthereumClient interface {
	GetBalance(ctx context.Context, address common.Address) (*big.Int, error)
	GetNonce(ctx context.Context, address common.Address) (uint64, error)
	GetPendingNonce(ctx context.Context, address common.Address) (uint64, error)
	GetBlockNumber(ctx context.Context) (uint64, error)
	GetGasPrice(ctx context.Context) (*big.Int, error)
	SendRawTransaction(ctx context.Context, signedTx []byte) (string, error)
	Close() error
}

// UpdateCallback is a function type for account update notifications
type UpdateCallback func(*Account)
