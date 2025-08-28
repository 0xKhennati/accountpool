package main

import (
	"context"
	"fmt"
	"log"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/khennati22/accountpool"
)

func main() {
	rpcUrl := "ws://localhost:8548"
	// Quick automatic mode demonstration
	pool := accountpool.NewAccountPool()

	// Update mode
	var updateMode = accountpool.UpdateModeManual

	config := &accountpool.Config{
		RPCUrl:         rpcUrl, // Replace with your WebSocket URL
		UpdateMode:     updateMode,
		MaxRetries:     3,
		RequestTimeout: 30 * time.Second,
		Logger:         nil, // use default logger
	}

	ctx := context.Background()
	if err := pool.Initialize(ctx, config); err != nil {
		log.Fatalf("Failed to initialize pool: %v", err)
	}
	defer pool.Close()

	fmt.Println("✓ Pool initialized in automatic mode")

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

	// Add demo accounts (these will fail validation but that's ok for demo)
	privateKeys := []string{
		"0xaa5ba890f895b0ef85bdb5645d4565005f926fadf359c5a61e106e401554d1c1",
		"0x1ec051de01db56c36986f043278814b2f2ff3d9c0b9b8472ae7c4176b7b8f5af",
		"0x951dd95a2d588d93527d4ebd982d74763b537bb36a96759dcedfedb3af754292",
		"0x9861776070d9a4e7ab9979a526eb73c4ff7b509bf0d5db1ce9d6e5c65f5f38a3",
	}
	addresses := []string{
		"0x9fC27474D53f8765e3196B40165D92Ec8f8c2731",
		"0x9Af728C75e9D5e972b7f5EE7698A7eE9D15eC752",
		"0x9d6503E65D4C3F39000345A4f85Ec703E17779E7",
		"0x98DB2DC80F72EF0CE8f82C720b463D11d1abE6f4",
	}

	if err := pool.AddAccounts(privateKeys, addresses); err != nil {
		fmt.Printf("📝 Note: Demo accounts failed validation (expected): %v\n", err)
	}

	// Start monitoring in separate goroutine
	if err := pool.StartMonitoring(ctx); err != nil {
		log.Fatalf("Failed to start monitoring: %v", err)
	}
	defer pool.StopMonitoring()

	// listen new header with new ethereum RPC client
	client, err := ethclient.Dial(rpcUrl)
	if err != nil {
		log.Fatalf("Failed to dial Ethereum RPC client: %v", err)
	}
	headerChan := make(chan *types.Header)
	sub, err := client.SubscribeNewHead(ctx, headerChan)
	if err != nil {
		log.Fatalf("Failed to subscribe to new headers: %v", err)
	}
	defer sub.Unsubscribe()

	// listen new header
	for {
		header := <-headerChan
		fmt.Printf("New header: %+v\n", header)
		pool.TriggerUpdate()
	}
}

func formatEther(wei *big.Int) string {
	ether := new(big.Float).Quo(new(big.Float).SetInt(wei), big.NewFloat(1e18))
	return ether.Text('f', 4)
}
