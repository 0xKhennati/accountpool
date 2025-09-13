package main

import (
	"context"
	"fmt"
	"log"
	"math/big"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/joho/godotenv"
	"github.com/khennati22/accountpool"
	"github.com/rs/zerolog"
)

func main() {

	// Load environment variables from .env file
	if err := godotenv.Load(); err != nil {
		log.Fatalf("Could not load .env file: %v", err)
	}

	// Get configuration from environment variables
	rpcUrl := getEnvOrDefault("RPC_URL", "ws://localhost:8548")
	chainIDStr := getEnvOrDefault("CHAIN_ID", "1") // Default to Ethereum mainnet
	updateModeStr := getEnvOrDefault("UPDATE_MODE", "manual")
	maxRetries := getEnvIntOrDefault("MAX_RETRIES", 3)
	requestTimeoutStr := getEnvOrDefault("REQUEST_TIMEOUT", "30s")
	usedCycleTimeout := getEnvIntOrDefault("USED_CYCLE_TIMEOUT", 2)
	pendingCycleTimeout := getEnvIntOrDefault("PENDING_CYCLE_TIMEOUT", 10)
	mainLoggerLevel := getEnvIntOrDefault("MAIN_LOGGER_LEVEL", 1)
	accountPoolLoggerLevel := getEnvIntOrDefault("ACCOUNT_POOL_LOGGER_LEVEL", 0)

	consoleOutput := zerolog.ConsoleWriter{Out: os.Stdout, NoColor: false}
	logger := zerolog.New(consoleOutput).
		Level(zerolog.Level(mainLoggerLevel)).
		With().
		Timestamp().
		Str("service", "arbitrage-bot").
		Logger()

	accountPoolLogger := logger.
		Level(zerolog.Level(accountPoolLoggerLevel)).
		With().
		Str("component", "accountpool").
		Logger()

	// Test what levels are actually active by trying to log at each level
	fmt.Println("=== Testing Main Logger Levels ===")
	testLoggerLevels("Main Logger", logger)

	fmt.Println("\n=== Testing Account Pool Logger Levels ===")
	testLoggerLevels("Account Pool Logger", accountPoolLogger)

	// Parse chain ID
	chainID, success := new(big.Int).SetString(chainIDStr, 10)
	if !success {
		log.Fatalf("Invalid CHAIN_ID format: %s", chainIDStr)
	}

	// Parse update mode
	var updateMode accountpool.UpdateMode
	switch strings.ToLower(updateModeStr) {
	case "automatic":
		updateMode = accountpool.UpdateModeAutomatic
	case "manual":
		updateMode = accountpool.UpdateModeManual
	case "timer":
		updateMode = accountpool.UpdateModeTimer
	default:
		updateMode = accountpool.UpdateModeManual
	}

	// Parse request timeout
	requestTimeout, err := time.ParseDuration(requestTimeoutStr)
	if err != nil {
		logger.Warn().Err(err).Msg("Invalid REQUEST_TIMEOUT format")
		requestTimeout = 30 * time.Second
	}

	// Create account pool
	pool := accountpool.NewAccountPool()

	// Check if we should use custom eth_getAccountsData (for local node)
	useCustomRPCFunction := getEnvBoolOrDefault("USE_CUSTOM_RPC_FUNCTION", false)

	config := &accountpool.Config{
		RPCUrl:               rpcUrl,
		ChainID:              chainID,
		UpdateMode:           updateMode,
		MaxRetries:           maxRetries,
		RequestTimeout:       requestTimeout,
		UsedCycleTimeout:     usedCycleTimeout,
		PendingCycleTimeout:  pendingCycleTimeout,
		UseCustomRPCFunction: useCustomRPCFunction,
		Logger:               &accountPoolLogger,
	}

	if useCustomRPCFunction {
		logger.Info().Msg("Using custom eth_getAccountsData method (1 call for all accounts)")
	} else {
		logger.Info().Msg("Using standard RPC methods (600 calls for 200 accounts)")
	}

	ctx := context.Background()
	if err := pool.Initialize(ctx, config); err != nil {
		log.Fatalf("Failed to initialize pool: %v", err)
	}
	defer pool.Close()

	logger.Info().
		Str("update_mode", updateMode.String()).
		Msg("Pool initialized")

	// Register callback to see updates
	pool.RegisterUpdateCallback(func(acc *accountpool.Account) {
		accountPoolLogger.Debug().
			Str("address", acc.Address.Hex()).
			Str("balance", formatEther(acc.Balance)).
			Uint64("nonce_confirmed", acc.Nonce.Confirmed).
			Uint64("nonce_pending", acc.Nonce.Pending).
			Int("used_counter", acc.UsedCounter).
			Int("pending_counter", acc.PendingCounter).
			Msg("📊 Update Account")
	})

	// Get accounts from environment variables
	privateKeysStr := os.Getenv("PRIVATE_KEYS")

	if len(privateKeysStr) == 0 {
		log.Fatalf("PRIVATE_KEYS environment variable is not set")
	}

	privateKeys := strings.Split(privateKeysStr, ",")

	// Trim whitespace from all keys and addresses
	for i := range privateKeys {
		privateKeys[i] = strings.TrimSpace(privateKeys[i])
	}

	logger.Info().Msg("Adding " + strconv.Itoa(len(privateKeys)) + " accounts from environment variables...")

	if err := pool.AddAccounts(privateKeys); err != nil {
		logger.Error().Msg("Some accounts failed validation: " + err.Error())
	}

	// Start monitoring in separate goroutine
	if err := pool.StartMonitoring(ctx); err != nil {
		logger.Fatal().Err(err).Msg("Failed to start monitoring")
	}
	defer pool.StopMonitoring()

	// Set up graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	// For manual mode, we need to trigger updates manually
	if updateMode == accountpool.UpdateModeManual {
		logger.Info().Msg("Running in manual mode - listening for new blocks...")
		logger.Info().Msg("Press Ctrl+C to exit and see GetAccounts demonstration")

		// listen new header with new ethereum RPC client
		client, err := ethclient.Dial(rpcUrl)
		if err != nil {
			logger.Fatal().Err(err).Msg("Failed to dial Ethereum RPC client")
		}
		defer client.Close()

		headerChan := make(chan *types.Header)
		sub, err := client.SubscribeNewHead(ctx, headerChan)
		if err != nil {
			logger.Fatal().Err(err).Msg("Failed to subscribe to new headers")
		}
		defer sub.Unsubscribe()

		// listen new header and trigger manual updates
		for {
			select {
			case header := <-headerChan:
				logger.Info().
					Uint64("block_number", header.Number.Uint64()).
					Msg("New header - triggering update")

				if err := pool.TriggerUpdate(); err != nil {
					logger.Error().Err(err).Msg("Error triggering update")
				}

			case <-sigChan:
				logger.Info().Msg("Received shutdown signal, demonstrating GetAccounts...")
				demonstrateGetAccounts(pool, logger)
				return
			}
		}
	} else {
		// For automatic or timer mode, just wait a bit then demonstrate GetAccounts
		logger.Info().Msg("Running in automatic/timer mode - waiting for updates...")
		time.Sleep(3 * time.Second)
		demonstrateGetAccounts(pool, logger)

		// Wait for shutdown signal
		<-sigChan
		logger.Info().Msg("Received shutdown signal, exiting...")
	}
}

// demonstrateGetAccounts shows proper v0.1.0 usage - ONE BY ONE calls only
func demonstrateGetAccounts(pool *accountpool.AccountManager, logger zerolog.Logger) {
	logger.Info().Msg("=== Demonstrating GetAccounts v0.1.0 - Sequential Usage ===")

	// CORRECT: Call GetAccounts one by one, never concurrently
	criteria := accountpool.SelectionCriteria{
		Count:       2,                                              // Request 2 accounts
		Identifiers: []string{"demo_tx_1", "arbitrage_opportunity"}, // Deterministic selection
		MinBalance:  big.NewInt(1000000000000000),                   // 0.001 ETH minimum
	}

	// First call
	accounts1, err := pool.GetAccounts(criteria)
	if err != nil {
		logger.Error().Err(err).Msg("Failed to get accounts (first call)")
		return
	}
	logger.Info().Int("count", len(accounts1)).Msg("✅ First GetAccounts call successful")

	// Wait a bit, then make second call (still sequential)
	time.Sleep(1 * time.Second)

	criteria2 := accountpool.SelectionCriteria{
		Count:       1,
		Identifiers: []string{"demo_tx_2", "different_opportunity"},
		MinBalance:  big.NewInt(1000000000000000),
	}

	// Second call - still sequential, not concurrent
	accounts2, err := pool.GetAccounts(criteria2)
	if err != nil {
		logger.Error().Err(err).Msg("Failed to get accounts (second call)")
		return
	}
	logger.Info().Int("count", len(accounts2)).Msg("✅ Second GetAccounts call successful")

	// Release accounts back to Available state
	var addresses1, addresses2 []common.Address
	for _, acc := range accounts1 {
		addresses1 = append(addresses1, acc.Address)
	}
	for _, acc := range accounts2 {
		addresses2 = append(addresses2, acc.Address)
	}

	pool.ReleaseAccounts(addresses1)
	pool.ReleaseAccounts(addresses2)
	logger.Info().Msg("✅ Released all accounts back to Available state")

	logger.Info().Msg("=== v0.1.0 Demo Complete - Remember: ONE BY ONE calls only! ===")
}

func formatEther(wei *big.Int) string {
	ether := new(big.Float).Quo(new(big.Float).SetInt(wei), big.NewFloat(1e18))
	return ether.Text('f', 4)
}

// Helper functions for environment variables
func getEnvOrDefault(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func getEnvIntOrDefault(key string, defaultValue int) int {
	if value := os.Getenv(key); value != "" {
		if intValue, err := strconv.Atoi(value); err == nil {
			return intValue
		}
	}
	return defaultValue
}

func getEnvBoolOrDefault(key string, defaultValue bool) bool {
	if value := os.Getenv(key); value != "" {
		if boolValue, err := strconv.ParseBool(value); err == nil {
			return boolValue
		}
	}
	return defaultValue
}

// testLoggerLevels tests what log levels are actually active for a logger
func testLoggerLevels(name string, logger zerolog.Logger) {
	fmt.Printf("Testing %s:\n", name)

	// Test each level to see which ones actually output
	levels := []struct {
		level zerolog.Level
		name  string
	}{
		{zerolog.TraceLevel, "TRACE"},
		{zerolog.DebugLevel, "DEBUG"},
		{zerolog.InfoLevel, "INFO"},
		{zerolog.WarnLevel, "WARN"},
		{zerolog.ErrorLevel, "ERROR"},
	}

	for _, l := range levels {
		// Create a test message at this level
		event := logger.WithLevel(l.level)
		if event.Enabled() {
			fmt.Printf("  ✅ %s level is ENABLED\n", l.name)
		} else {
			fmt.Printf("  ❌ %s level is DISABLED\n", l.name)
		}
	}

	// Determine the effective minimum level
	effectiveLevel := "UNKNOWN"
	for _, l := range levels {
		if logger.WithLevel(l.level).Enabled() {
			effectiveLevel = l.name
			break
		}
	}
	fmt.Printf("  🎯 Effective minimum level: %s\n", effectiveLevel)
}
