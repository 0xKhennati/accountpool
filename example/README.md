# AccountPool Example

This example demonstrates how to use the AccountPool package with environment variables for configuration.

## Setup

1. **Copy the environment file**:
   ```bash
   cp ../.env.example ../.env
   ```

2. **Edit the `.env` file** with your actual configuration:
   - Replace `YOUR_API_KEY` with your RPC provider API key
   - Replace the private keys and addresses with your actual accounts
   - Adjust other settings as needed

3. **Run the example**:
   ```bash
   go run main.go
   ```

## Environment Variables

| Variable | Description | Default | Example |
|----------|-------------|---------|---------|
| `RPC_URL` | Ethereum RPC endpoint | `ws://localhost:8548` | `wss://polygon-mainnet.g.alchemy.com/v2/KEY` |
| `CHAIN_ID` | Blockchain chain ID for EIP-155 | `1` | `137` (Polygon), `56` (BSC), `42161` (Arbitrum) |
| `PRIVATE_KEYS` | Comma-separated private keys | Required | `0xabc...,0xdef...` |
| `ADDRESSES` | Comma-separated addresses | Required | `0x123...,0x456...` |
| `UPDATE_MODE` | Update trigger mode | `manual` | `automatic`, `manual`, `timer` |
| `MAX_RETRIES` | Maximum RPC retries | `3` | `5` |
| `REQUEST_TIMEOUT` | RPC request timeout | `30s` | `1m`, `45s` |
| `USED_CYCLE_TIMEOUT` | Used state timeout cycles | `2` | `3` |
| `PENDING_CYCLE_TIMEOUT` | Pending timeout cycles | `10` | `15` |
| `AUTO_REPLACE_STUCK_TX` | Auto-replace stuck transactions | `false` | `true`, `false` |

## Update Modes

- **`automatic`**: Uses WebSocket subscription to listen for new blocks
- **`manual`**: Waits for external signals (this example triggers on new blocks)  
- **`timer`**: Updates at fixed intervals

## Security Note

⚠️ **Never commit your `.env` file with real private keys to version control!**

The `.env` file is already added to `.gitignore` for safety.
