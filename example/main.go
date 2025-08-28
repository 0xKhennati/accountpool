package main

import (
	"context"
	"fmt"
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
)

func main() {
	// Load environment variables from .env file
	if err := godotenv.Load(); err != nil {
		log.Printf("Warning: Could not load .env file: %v", err)
	}

	// Get configuration from environment variables
	rpcUrl := getEnvOrDefault("RPC_URL", "ws://localhost:8548")
	updateModeStr := getEnvOrDefault("UPDATE_MODE", "manual")
	maxRetries := getEnvIntOrDefault("MAX_RETRIES", 3)
	requestTimeoutStr := getEnvOrDefault("REQUEST_TIMEOUT", "30s")
	usedCycleTimeout := getEnvIntOrDefault("USED_CYCLE_TIMEOUT", 2)
	pendingCycleTimeout := getEnvIntOrDefault("PENDING_CYCLE_TIMEOUT", 10)
	autoReplaceStuckTx := getEnvBoolOrDefault("AUTO_REPLACE_STUCK_TX", false)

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
		log.Printf("Warning: Invalid REQUEST_TIMEOUT format, using default 30s: %v", err)
		requestTimeout = 30 * time.Second
	}

	// Create account pool
	pool := accountpool.NewAccountPool()

	config := &accountpool.Config{
		RPCUrl:              rpcUrl,
		UpdateMode:          updateMode,
		MaxRetries:          maxRetries,
		RequestTimeout:      requestTimeout,
		UsedCycleTimeout:    usedCycleTimeout,
		PendingCycleTimeout: pendingCycleTimeout,
		AutoReplaceStuckTx:  autoReplaceStuckTx,
		Logger:              nil, // use default logger
	}

	ctx := context.Background()
	if err := pool.Initialize(ctx, config); err != nil {
		log.Fatalf("Failed to initialize pool: %v", err)
	}
	defer pool.Close()

	fmt.Printf("✓ Pool initialized in %s mode\n", updateMode.String())

	// Register callback to see updates
	updateCount := 0
	pool.RegisterUpdateCallback(func(update *accountpool.AccountUpdate) {
		updateCount++
		fmt.Printf("📊 Update #%d - Account %s: Balance=%s ETH, Nonce=%d→%d\n",
			updateCount,
			update.Address.Hex()[:10]+"...",
			formatEther(update.Balance),
			update.Nonce,
			update.PendingNonce)
	})

	// Get accounts from environment variables
	privateKeysStr := os.Getenv("PRIVATE_KEYS")
	addressesStr := os.Getenv("ADDRESSES")

	if privateKeysStr == "" || addressesStr == "" {
		log.Fatalf("PRIVATE_KEYS and ADDRESSES environment variables are required")
	}

	privateKeys := strings.Split(privateKeysStr, ",")
	addresses := strings.Split(addressesStr, ",")

	// Trim whitespace from all keys and addresses
	for i := range privateKeys {
		privateKeys[i] = strings.TrimSpace(privateKeys[i])
	}
	for i := range addresses {
		addresses[i] = strings.TrimSpace(addresses[i])
	}

	if len(privateKeys) != len(addresses) {
		log.Fatalf("Number of private keys (%d) must match number of addresses (%d)", len(privateKeys), len(addresses))
	}

	fmt.Printf("📝 Adding %d accounts from environment variables...\n", len(privateKeys))
	if err := pool.AddAccounts(privateKeys, addresses); err != nil {
		fmt.Printf("📝 Note: Some accounts failed validation: %v\n", err)
	}

	// Start monitoring in separate goroutine
	if err := pool.StartMonitoring(ctx); err != nil {
		log.Fatalf("Failed to start monitoring: %v", err)
	}
	defer pool.StopMonitoring()

	fmt.Printf("📡 Started %s monitoring mode - waiting for update signals\n", updateMode.String())

	// For manual mode, we need to trigger updates manually
	if updateMode == accountpool.UpdateModeManual {
		// listen new header with new ethereum RPC client
		client, err := ethclient.Dial(rpcUrl)
		if err != nil {
			log.Fatalf("Failed to dial Ethereum RPC client: %v", err)
		}
		defer client.Close()

		headerChan := make(chan *types.Header)
		sub, err := client.SubscribeNewHead(ctx, headerChan)
		if err != nil {
			log.Fatalf("Failed to subscribe to new headers: %v", err)
		}
		defer sub.Unsubscribe()

		// listen new header and trigger manual updates
		for {
			header := <-headerChan
			fmt.Printf("🔔 New header: Block %s - triggering update\n", header.Number.String())
			if err := pool.TriggerUpdate(); err != nil {
				log.Printf("Error triggering update: %v", err)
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
