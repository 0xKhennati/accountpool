package accountpool

import (
	"context"
	// "fmt"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
)

// EthereumRPCClient implements the EthereumClient interface using go-ethereum
type EthereumRPCClient struct {
	client     *ethclient.Client // High-level Ethereum client for standard operations (balance, nonce, gas price, etc.)
	rpcClient  *rpc.Client       // Low-level RPC client for batch calls, subscriptions, and raw transaction sending
	rpcURL     string            // The RPC endpoint URL (HTTP/HTTPS/WS/WSS) used for connection
	timeout    time.Duration     // Timeout duration for individual RPC requests to prevent hanging
	maxRetries int               // Maximum number of retry attempts for failed RPC calls
}

// NewEthereumRPCClient creates a new Ethereum RPC client
func NewEthereumRPCClient(rpcURL string, timeout time.Duration, maxRetries int) (*EthereumRPCClient, error) {
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	if maxRetries == 0 {
		maxRetries = 3
	}

	var rpcClient *rpc.Client
	var err error

	// Determine connection type based on URL scheme
	if strings.HasPrefix(rpcURL, "ws://") || strings.HasPrefix(rpcURL, "wss://") {
		// WebSocket connection
		rpcClient, err = rpc.DialWebsocket(context.Background(), rpcURL, "")
	} else if strings.HasPrefix(rpcURL, "http://") || strings.HasPrefix(rpcURL, "https://") {
		// HTTP connection
		rpcClient, err = rpc.DialHTTP(rpcURL)
	} else {
		// Default to HTTP if no scheme specified
		rpcClient, err = rpc.DialHTTP(rpcURL)
	}

	if err != nil {
		return nil, NewAccountPoolError(ErrTypeRPCFailure, "failed to connect to RPC", err)
	}

	client := ethclient.NewClient(rpcClient)

	return &EthereumRPCClient{
		client:     client,
		rpcClient:  rpcClient,
		rpcURL:     rpcURL,
		timeout:    timeout,
		maxRetries: maxRetries,
	}, nil
}

// GetBalance retrieves the balance of an account
func (c *EthereumRPCClient) GetBalance(ctx context.Context, address common.Address) (*big.Int, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	balance, err := c.client.BalanceAt(ctx, address, nil)
	if err != nil {
		return nil, NewAccountPoolError(ErrTypeRPCFailure, "failed to get balance", err)
	}

	return balance, nil
}

// GetNonce retrieves the confirmed nonce of an account
func (c *EthereumRPCClient) GetNonce(ctx context.Context, address common.Address) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	nonce, err := c.client.NonceAt(ctx, address, nil)
	if err != nil {
		return 0, NewAccountPoolError(ErrTypeRPCFailure, "failed to get nonce", err)
	}

	return nonce, nil
}

// GetPendingNonce retrieves the pending nonce of an account
func (c *EthereumRPCClient) GetPendingNonce(ctx context.Context, address common.Address) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	nonce, err := c.client.PendingNonceAt(ctx, address)
	if err != nil {
		return 0, NewAccountPoolError(ErrTypeRPCFailure, "failed to get pending nonce", err)
	}

	return nonce, nil
}

// GetBlockNumber retrieves the latest block number
func (c *EthereumRPCClient) GetBlockNumber(ctx context.Context) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	header, err := c.client.HeaderByNumber(ctx, nil)
	if err != nil {
		return 0, NewAccountPoolError(ErrTypeRPCFailure, "failed to get block number", err)
	}

	return header.Number.Uint64(), nil
}

// GetGasPrice retrieves the current gas price
func (c *EthereumRPCClient) GetGasPrice(ctx context.Context) (*big.Int, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	gasPrice, err := c.client.SuggestGasPrice(ctx)
	if err != nil {
		return nil, NewAccountPoolError(ErrTypeRPCFailure, "failed to get gas price", err)
	}

	return gasPrice, nil
}

// SendRawTransaction sends a signed transaction to the network
func (c *EthereumRPCClient) SendRawTransaction(ctx context.Context, signedTx []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	// Convert signed transaction bytes to hex string
	raw := hexutil.Encode(signedTx)
	// Send raw transaction using RPC call
	var txHash string
	err := c.rpcClient.CallContext(ctx, &txHash, "eth_sendRawTransaction", raw)
	if err != nil {
		return "", NewAccountPoolError(ErrTypeRPCFailure, "failed to send raw transaction", err)
	}

	return txHash, nil
}

// Close closes the RPC client connection
func (c *EthereumRPCClient) Close() error {
	c.client.Close()
	c.rpcClient.Close()
	return nil
}

// BatchGetAccountInfo retrieves balance, nonce, and pending nonce for multiple addresses in a single batch call
func (c *EthereumRPCClient) BatchGetAccountInfo(ctx context.Context, addresses []common.Address) ([]*AccountUpdate, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	updates := make([]*AccountUpdate, 0, len(addresses))

	// Create batch requests
	batch := make([]rpc.BatchElem, 0, len(addresses)*3)

	for _, addr := range addresses {
		// Balance request
		var balance string
		batch = append(batch, rpc.BatchElem{
			Method: "eth_getBalance",
			Args:   []interface{}{addr, "latest"},
			Result: &balance,
		})

		// Nonce request
		var nonce string
		batch = append(batch, rpc.BatchElem{
			Method: "eth_getTransactionCount",
			Args:   []interface{}{addr, "latest"},
			Result: &nonce,
		})

		// Pending nonce request
		var pendingNonce string
		batch = append(batch, rpc.BatchElem{
			Method: "eth_getTransactionCount",
			Args:   []interface{}{addr, "pending"},
			Result: &pendingNonce,
		})
	}

	// Execute batch request
	err := c.rpcClient.BatchCallContext(ctx, batch)
	if err != nil {
		return nil, NewAccountPoolError(ErrTypeRPCFailure, "batch call failed", err)
	}

	// Process results
	for i, addr := range addresses {
		baseIndex := i * 3

		// Parse balance
		balanceHex := batch[baseIndex].Result.(*string)
		balance := new(big.Int)
		if *balanceHex != "" {
			balance.SetString((*balanceHex)[2:], 16) // Remove "0x" prefix
		}

		// Parse nonce
		nonceHex := batch[baseIndex+1].Result.(*string)
		nonce := new(big.Int)
		if *nonceHex != "" {
			nonce.SetString((*nonceHex)[2:], 16) // Remove "0x" prefix
		}

		// Parse pending nonce
		pendingNonceHex := batch[baseIndex+2].Result.(*string)
		pendingNonce := new(big.Int)
		if *pendingNonceHex != "" {
			pendingNonce.SetString((*pendingNonceHex)[2:], 16) // Remove "0x" prefix
		}

		updates = append(updates, &AccountUpdate{
			Address:      addr,
			Balance:      balance,
			Nonce:        nonce.Uint64(),
			PendingNonce: pendingNonce.Uint64(),
		})
	}

	return updates, nil
}

// SubscribeNewHead subscribes to new block headers
func (c *EthereumRPCClient) SubscribeNewHead(ctx context.Context) (ethereum.Subscription, <-chan interface{}, error) {
	headers := make(chan interface{})

	sub, err := c.rpcClient.EthSubscribe(ctx, headers, "newHeads")
	if err != nil {
		return nil, nil, NewAccountPoolError(ErrTypeRPCFailure, "failed to subscribe to new heads", err)
	}

	return sub, headers, nil
}

// GetAccountsData fetches all account data in one batch RPC call using custom eth_getAccountsData method
// This is much more efficient than making individual calls for nonce, pending nonce, and balance
func (c *EthereumRPCClient) GetAccountsData(ctx context.Context, addresses []common.Address) ([]*AccountData, error) {
	if len(addresses) == 0 {
		return []*AccountData{}, nil
	}

	// Call the custom eth_getAccountsData RPC method
	var result []*AccountData
	err := c.rpcClient.CallContext(ctx, &result, "eth_getAccountsData", addresses)
	if err != nil {
		return nil, NewAccountPoolError(ErrTypeRPCFailure, "failed to get accounts data", err)
	}

	// Debug: Log the response size and first few accounts
	// if len(result) > 0 {
	// 	// fmt.Printf("DEBUG: eth_getAccountsData returned %d accounts\n", len(result))
	// 	if len(result) <= 3 {
	// 		for i, acc := range result {
	// 			fmt.Printf("  Account %d: %s, nonce: %v, pending: %v, balance: %v\n",
	// 				i, acc.Account.Hex(), acc.Nonce, acc.PendingNonce, acc.Balance)
	// 		}
	// 	} else {
	// 		fmt.Printf("  First account: %s, nonce: %v, pending: %v, balance: %v\n",
	// 			result[0].Account.Hex(), result[0].Nonce, result[0].PendingNonce, result[0].Balance)
	// 		fmt.Printf("  ... and %d more accounts\n", len(result)-1)
	// 	}
	// }

	return result, nil
}
