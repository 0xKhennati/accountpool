package main

import (
	"context"
	"log"
	"math/big"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/joho/godotenv"
	"github.com/khennati22/accountpool"
	"github.com/rs/zerolog"
)

func main() {

	logger := accountpool.NewLogger(accountpool.LoggerConfig{
		Level:      zerolog.InfoLevel,
		Output:     os.Stdout,
		Pretty:     true,
		TimeFormat: time.RFC3339,
		Service:    "arbitrage-bot",
	})
	// logger := zerolog.New(os.Stdout).
	// 	Level(zerolog.InfoLevel).
	// 	With().
	// 	Timestamp().
	// 	Str("service", "arbitrage-bot").
	// 	Logger()

	accountPoolLogger := logger.
		Level(zerolog.DebugLevel). // Different level!
		With().
		Str("component", "accountpool").
		Logger()
	// Load environment variables from .env file
	if err := godotenv.Load(); err != nil {
		logger.Warn().Err(err).Msg("Could not load .env file")
	}

	// Get configuration from environment variables
	rpcUrl := getEnvOrDefault("RPC_URL", "ws://localhost:8548")
	chainIDStr := getEnvOrDefault("CHAIN_ID", "1") // Default to Ethereum mainnet
	updateModeStr := getEnvOrDefault("UPDATE_MODE", "manual")
	maxRetries := getEnvIntOrDefault("MAX_RETRIES", 3)
	requestTimeoutStr := getEnvOrDefault("REQUEST_TIMEOUT", "30s")
	usedCycleTimeout := getEnvIntOrDefault("USED_CYCLE_TIMEOUT", 2)
	pendingCycleTimeout := getEnvIntOrDefault("PENDING_CYCLE_TIMEOUT", 10)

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

	config := &accountpool.Config{
		RPCUrl:              rpcUrl,
		ChainID:             chainID,
		UpdateMode:          updateMode,
		MaxRetries:          maxRetries,
		RequestTimeout:      requestTimeout,
		UsedCycleTimeout:    usedCycleTimeout,
		PendingCycleTimeout: pendingCycleTimeout,
		Logger:              &accountPoolLogger,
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

	// For manual mode, we need to trigger updates manually
	if updateMode == accountpool.UpdateModeManual {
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
			header := <-headerChan
			logger.Info().
				Uint64("block_number", header.Number.Uint64()).
				Msg("New header - triggering update")

			if err := pool.TriggerUpdate(); err != nil {
				logger.Error().Err(err).Msg("Error triggering update")
			}
		}
	} else {
		// For automatic or timer mode, just wait
		select {}
	}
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
