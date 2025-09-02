package accountpool

import (
	"crypto/ecdsa"
	// "math/big"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// validatePrivateKeyAddress generate he private key and common.Address from the private key hex string
func validatePrivateKeyAddress(privateKeyHex string) (*ecdsa.PrivateKey, common.Address, error) {
	// Remove "0x" prefix if present
	privateKeyHex = strings.TrimPrefix(privateKeyHex, "0x")
	privateKeyHex = strings.TrimPrefix(privateKeyHex, "0X")

	// Parse private key
	privateKey, err := crypto.HexToECDSA(privateKeyHex)
	if err != nil {
		return nil, common.Address{}, NewAccountPoolError(ErrTypeInvalidPrivateKey, "invalid private key format", err)
	}

	// Derive address from private key
	publicKey := privateKey.Public()
	publicKeyECDSA, ok := publicKey.(*ecdsa.PublicKey)
	if !ok {
		return nil, common.Address{}, NewAccountPoolError(ErrTypeInvalidPrivateKey, "error casting public key to ECDSA", nil)
	}

	derivedAddress := crypto.PubkeyToAddress(*publicKeyECDSA)

	return privateKey, derivedAddress, nil
}

// GenerateConsistentIndex generates a consistent index from hex identifiers (tx hash, pair address).
// Optimized for maximum speed by extracting first 2 hex chars from each identifier.
// Assumes identifiers are hex strings (with or without 0x prefix).
func GenerateConsistentIndex(identifiers []string, maxIndex int) (int, error) {

	if maxIndex <= 0 {
		return 0, NewAccountPoolError(ErrTypeInvalidCriteria, "max index must be positive", nil)
	}

	if len(identifiers) == 0 {
		return 0, NewAccountPoolError(ErrTypeInvalidCriteria, "no identifiers provided", nil)
	}

	var combined uint64

	// Extract first 2 hex characters from each identifier and combine
	for _, id := range identifiers {
		if len(id) == 0 {
			continue
		}

		// Skip "0x" prefix if present
		hexStr := id
		if len(hexStr) >= 2 && hexStr[0] == '0' && (hexStr[1] == 'x' || hexStr[1] == 'X') {
			hexStr = hexStr[2:]
		}

		// Need at least 2 hex characters
		if len(hexStr) < 2 {
			continue
		}

		// Convert first 2 hex chars to number (0x00 to 0xFF = 0 to 255)
		hexValue := hexCharToNum(hexStr[0])*16 + hexCharToNum(hexStr[1])

		// Combine with previous values using bit shifting
		combined = (combined << 8) | uint64(hexValue)
	}

	return int(combined % uint64(maxIndex)), nil
}

// hexCharToNum converts a single hex character to its numeric value
// Optimized for speed - no string operations or error checking
func hexCharToNum(c byte) uint64 {
	switch {
	case c >= '0' && c <= '9':
		return uint64(c - '0')
	case c >= 'a' && c <= 'f':
		return uint64(c - 'a' + 10)
	case c >= 'A' && c <= 'F':
		return uint64(c - 'A' + 10)
	default:
		return 0 // Invalid hex char, treat as 0
	}
}

// // SelectAccountsByIdentifiers selects accounts using consistent hashing based on identifiers
// // with dynamic allocation that skips already used accounts
// // Note: This function expects accounts to already be sorted consistently
// func SelectAccountsByIdentifiers(accounts []*Account, identifiers []string, count int) []*Account {
// 	if len(accounts) == 0 || count <= 0 {
// 		return nil
// 	}

// 	if len(accounts) <= count {
// 		return accounts
// 	}

// 	// Accounts should already be sorted by the caller for efficiency
// 	// No need to sort here every time - this is a major performance optimization

// 	if len(identifiers) == 0 {
// 		return accounts[:count]
// 	}

// 	// Generate deterministic starting index from identifiers
// 	startIndex := GenerateConsistentIndex(identifiers, len(accounts))

// 	selected := make([]*Account, 0, count)
// 	used := make(map[common.Address]bool)

// 	// Dynamic allocation: start from deterministic index and skip used accounts
// 	for i := 0; len(selected) < count && i < len(accounts); i++ {
// 		actualIndex := (startIndex + i) % len(accounts)
// 		account := accounts[actualIndex]

// 		// Skip if this account is already Used or Pending by another transaction
// 		account.mu.RLock()
// 		isAvailable := (account.State == Available) ||
// 			(account.State == Pending && len(selected) == 0) // Allow pending for first selection
// 		account.mu.RUnlock()

// 		if isAvailable && !used[account.Address] {
// 			selected = append(selected, account)
// 			used[account.Address] = true
// 		}
// 	}

// 	return selected
// }

// // FilterAccountsByState filters accounts by their current state
// func FilterAccountsByState(accounts map[common.Address]*Account, states []AccountState) []*Account {
// 	if len(states) == 0 {
// 		// Return all accounts if no state filter
// 		result := make([]*Account, 0, len(accounts))
// 		for _, account := range accounts {
// 			result = append(result, account)
// 		}
// 		return result
// 	}

// 	stateMap := make(map[AccountState]bool)
// 	for _, state := range states {
// 		stateMap[state] = true
// 	}

// 	result := make([]*Account, 0)
// 	for _, account := range accounts {
// 		account.mu.RLock()
// 		if stateMap[account.State] {
// 			result = append(result, account)
// 		}
// 		account.mu.RUnlock()
// 	}

// 	return result
// }

// // FilterAccountsByBalance filters accounts by minimum balance
// func FilterAccountsByBalance(accounts []*Account, minBalance *big.Int) []*Account {
// 	if minBalance == nil {
// 		return accounts
// 	}

// 	result := make([]*Account, 0)
// 	for _, account := range accounts {
// 		account.mu.RLock()
// 		if account.Balance.Cmp(minBalance) >= 0 {
// 			result = append(result, account)
// 		}
// 		account.mu.RUnlock()
// 	}

// 	return result
// }
