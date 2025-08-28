# Used State Handling in AccountPool

## 🎯 Problem Statement

In arbitrage bot environments, accounts can get stuck in the `Used` state when transactions fail to be broadcasted to the blockchain. This happens in scenarios like:

- **"Already Sent" Errors**: Another bot broadcasts the same transaction faster
- **"Gas Price Under-Priced"**: Transaction rejected due to low gas price
- **Network Issues**: RPC failures or connectivity problems
- **Nonce Conflicts**: Multiple bots trying to use the same nonce

Without proper handling, these accounts remain in `Used` state forever, reducing the available account pool.

## 🔧 Solution: Counter-Based Release Mechanism

The AccountPool now implements a smart counter system to automatically release stuck `Used` accounts:

### How It Works

```
Account Lifecycle with Counter:

Available → Used (counter=0) → [Transaction Attempt]
                ↓
        [Success] → Pending → Available (counter=0)
                ↓
        [Failure] → Used (counter++) → [After N cycles] → Available (counter=0)
```

### State Transition Logic

1. **Account Selection**: When an account is selected via `GetAccounts()`:
   - State: `Available` → `Used`
   - Counter: Reset to `0`

2. **Successful Transaction**: When `UpdateAccountGasPrice()` is called:
   - State: `Used` → `Pending`
   - Counter: Reset to `0`

3. **Failed Transaction**: When no transaction is broadcasted:
   - State: Remains `Used`
   - Counter: Increments on each `UpdateAccountStates()` call

4. **Automatic Release**: When counter reaches threshold:
   - State: `Used` → `Available`
   - Counter: Reset to `0`
   - Gas Price: Cleared

## ⚙️ Configuration

```go
config := &accountpool.Config{
    // ... other config
    UsedCycleTimeout: 2, // Release after 2 update cycles (default)
}
```

### Recommended Values

| Update Mode | Timeout | Reasoning |
|-------------|---------|-----------|
| **Automatic** | `2` | ~24-30 seconds (2 blocks) |
| **Manual** | `2` | 2 arbitrage attempts |
| **Timer** | `3-4` | Depends on interval |

## 🔍 State Transition Examples

### Scenario 1: Successful Transaction
```
Cycle 0: Available → Used (counter=0)
         ↓ UpdateAccountGasPrice() called
Cycle 1: Used → Pending (counter=0)
         ↓ Transaction confirmed
Cycle 2: Pending → Available (counter=0)
```

### Scenario 2: "Already Sent" Error
```
Cycle 0: Available → Used (counter=0)
         ↓ Transaction fails, no UpdateAccountGasPrice()
Cycle 1: Used (counter=1) ← UpdateAccountStates() called
         ↓ Still no pending transaction
Cycle 2: Used (counter=2) ← Threshold reached!
         ↓ Automatic release
Cycle 3: Available (counter=0)
```

### Scenario 3: Gas Price Under-Priced
```
Cycle 0: Available → Used (counter=0)
         ↓ Transaction rejected by mempool
Cycle 1: Used (counter=1) ← No pending nonce increase
Cycle 2: Used (counter=2) ← Released automatically
Cycle 3: Available (counter=0) ← Ready for retry with higher gas
```

## 🚀 Implementation Details

### Counter Increment Conditions

The counter increments when **ALL** of these are true:
1. Account state is `Used`
2. `confirmed_nonce == pending_nonce` (no pending transactions)
3. `UpdateAccountStates()` is called

### Counter Reset Conditions

The counter resets to `0` when:
- Account transitions to `Available` or `Pending`
- Account is manually released via `ReleaseAccounts()`
- Account is selected again via `GetAccounts()`

### Thread Safety

- All counter operations are protected by account-level mutexes
- Concurrent access from multiple goroutines is safe
- State transitions are atomic

## 📊 Monitoring and Debugging

### Log Messages

When an account is automatically released:
```
⚠️  Account 0x742d35cc... stuck in Used state for 2 cycles, releasing to Available
```

### Programmatic Monitoring

```go
// Register callback to monitor state changes
pool.RegisterUpdateCallback(func(update *AccountUpdate) {
    // Monitor for accounts returning to Available from Used
    // This indicates automatic release occurred
})

// Check account state
state, err := pool.GetAccountState(address)
if err == nil && state == accountpool.Available {
    // Account is ready for use
}
```

## 🎯 Best Practices

### For Arbitrage Bots

1. **Set Appropriate Timeout**:
   ```go
   config.UsedCycleTimeout = 2 // Quick release for high-frequency trading
   ```

2. **Handle Errors Gracefully**:
   ```go
   accounts, err := pool.GetAccounts(criteria)
   if err != nil {
       // All accounts might be Used/Pending, wait for release
       time.Sleep(time.Second)
       continue
   }
   
   // Try to broadcast transaction
   if err := broadcastTransaction(account); err != nil {
       // Don't call UpdateAccountGasPrice on failure
       // Let the counter handle automatic release
       log.Printf("Transaction failed: %v", err)
   } else {
       // Success - update gas price to move to Pending
       pool.UpdateAccountGasPrice(account.Address, gasPrice)
   }
   ```

3. **Monitor Pool Health**:
   ```go
   allAccounts := pool.GetAllAccounts()
   usedCount := 0
   for _, account := range allAccounts {
       if account.State == accountpool.Used {
           usedCount++
       }
   }
   
   if usedCount > len(allAccounts)/2 {
       log.Warn("Many accounts stuck in Used state - check for issues")
   }
   ```

### For DeFi Applications

1. **Longer Timeout for Stability**:
   ```go
   config.UsedCycleTimeout = 3 // More conservative for DeFi
   ```

2. **Proper Error Handling**:
   ```go
   if err := sendTransaction(account); err != nil {
       // Release account immediately on known errors
       pool.ReleaseAccounts([]common.Address{account.Address})
   }
   ```

## ⚠️ Important Notes

1. **Not a Replacement for Proper Error Handling**: The counter system is a safety net, not a substitute for proper transaction error handling.

2. **Gas Price Clearing**: When accounts are auto-released, gas price information is cleared to prevent stale data.

3. **Manual Release**: You can still manually release accounts using `ReleaseAccounts()` - this immediately resets the counter.

4. **Update Frequency**: Counter increments are tied to `UpdateAccountStates()` calls, so update frequency affects release timing.

## 🔬 Testing

Run the test example:
```bash
go run cmd/examples/used_state_handling.go
```

This demonstrates:
- Account selection and Used state transition
- Counter increment on failed transactions
- Automatic release after threshold
- Normal successful transaction flow

## 📈 Benefits

1. **Prevents Account Starvation**: No more permanently stuck accounts
2. **Automatic Recovery**: Self-healing from transaction failures
3. **Configurable Timing**: Adjust timeout based on your needs
4. **Zero Manual Intervention**: Works automatically in the background
5. **High Availability**: Maintains maximum available account pool

This enhancement makes AccountPool much more robust for production arbitrage bot environments! 🚀
