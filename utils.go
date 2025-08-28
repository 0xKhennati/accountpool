package accountpool

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"fmt"
	"math/big"
	"sort"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// ValidatePrivateKeyAddress validates that a private key matches the given address
func ValidatePrivateKeyAddress(privateKeyHex, address string) (*ecdsa.PrivateKey, common.Address, error) {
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
	providedAddress := common.HexToAddress(address)

	// Compare addresses
	if derivedAddress != providedAddress {
		return nil, common.Address{}, NewAccountPoolError(ErrTypeAddressMismatch,
			fmt.Sprintf("address mismatch: provided %s, derived %s", providedAddress.Hex(), derivedAddress.Hex()), nil)
	}

	return privateKey, derivedAddress, nil
}

// GenerateConsistentIndex generates a consistent index from multiple identifiers
func GenerateConsistentIndex(identifiers []string, maxIndex int) int {
	if len(identifiers) == 0 || maxIndex <= 0 {
		return 0
	}

	// Combine all identifiers into a single string
	combined := strings.Join(identifiers, "|")

	// Generate hash
	hash := sha256.Sum256([]byte(combined))

	// Convert hash to big.Int
	hashInt := new(big.Int).SetBytes(hash[:])

	// Get index by modulo
	maxIndexBig := big.NewInt(int64(maxIndex))
	index := new(big.Int).Mod(hashInt, maxIndexBig)

	return int(index.Int64())
}

// SelectAccountsByIdentifiers selects accounts using consistent hashing based on identifiers
func SelectAccountsByIdentifiers(accounts []*Account, identifiers []string, count int) []*Account {
	if len(accounts) == 0 || count <= 0 {
		return nil
	}

	if len(accounts) <= count {
		return accounts
	}

	// Sort accounts by address for consistent ordering
	sortedAccounts := make([]*Account, len(accounts))
	copy(sortedAccounts, accounts)
	sort.Slice(sortedAccounts, func(i, j int) bool {
		return strings.ToLower(sortedAccounts[i].Address.Hex()) < strings.ToLower(sortedAccounts[j].Address.Hex())
	})

	if len(identifiers) == 0 {
		return sortedAccounts[:count]
	}

	selected := make([]*Account, 0, count)
	used := make(map[common.Address]bool)

	// Generate multiple indices using different combinations of identifiers
	for i := 0; i < count && len(selected) < count; i++ {
		// Create identifier combination for this selection
		currentIdentifiers := append(identifiers, fmt.Sprintf("_selection_%d", i))
		index := GenerateConsistentIndex(currentIdentifiers, len(sortedAccounts))

		// Find next available account starting from the generated index
		for j := 0; j < len(sortedAccounts); j++ {
			actualIndex := (index + j) % len(sortedAccounts)
			account := sortedAccounts[actualIndex]

			if !used[account.Address] {
				selected = append(selected, account)
				used[account.Address] = true
				break
			}
		}
	}

	return selected
}

// CompareGasPrice compares two gas prices and returns true if gasPrice1 <= gasPrice2
func CompareGasPrice(gasPrice1, gasPrice2 *GasPrice) bool {
	if gasPrice1 == nil || gasPrice2 == nil {
		return true
	}

	// Compare legacy gas prices
	if gasPrice1.Legacy != nil && gasPrice2.Legacy != nil {
		return gasPrice1.Legacy.Cmp(gasPrice2.Legacy) <= 0
	}

	// Compare EIP1559 gas prices
	if gasPrice1.MaxFee != nil && gasPrice2.MaxFee != nil {
		if gasPrice1.MaxFee.Cmp(gasPrice2.MaxFee) > 0 {
			return false
		}

		if gasPrice1.MaxPriorityFee != nil && gasPrice2.MaxPriorityFee != nil {
			return gasPrice1.MaxPriorityFee.Cmp(gasPrice2.MaxPriorityFee) <= 0
		}
	}

	return true
}

// IsGasPriceCompatible checks if a new transaction with newGasPrice can be sent
// when the account already has a pending transaction with existingGasPrice
func IsGasPriceCompatible(existingGasPrice, newGasPrice *GasPrice, sameNonce bool) bool {
	if existingGasPrice == nil {
		return true
	}

	if newGasPrice == nil {
		return false
	}

	// If same nonce, new gas price must be higher to replace
	if sameNonce {
		return !CompareGasPrice(newGasPrice, existingGasPrice) &&
			!isGasPriceEqual(newGasPrice, existingGasPrice)
	}

	// If different nonce, check if new tx can be included in same block
	// This happens when new gas price <= existing gas price
	return CompareGasPrice(newGasPrice, existingGasPrice)
}

// isGasPriceEqual checks if two gas prices are equal
func isGasPriceEqual(gasPrice1, gasPrice2 *GasPrice) bool {
	if gasPrice1 == nil && gasPrice2 == nil {
		return true
	}
	if gasPrice1 == nil || gasPrice2 == nil {
		return false
	}

	// Compare legacy
	if gasPrice1.Legacy != nil && gasPrice2.Legacy != nil {
		return gasPrice1.Legacy.Cmp(gasPrice2.Legacy) == 0
	}

	// Compare EIP1559
	if gasPrice1.MaxFee != nil && gasPrice2.MaxFee != nil {
		maxFeeEqual := gasPrice1.MaxFee.Cmp(gasPrice2.MaxFee) == 0

		if gasPrice1.MaxPriorityFee != nil && gasPrice2.MaxPriorityFee != nil {
			priorityFeeEqual := gasPrice1.MaxPriorityFee.Cmp(gasPrice2.MaxPriorityFee) == 0
			return maxFeeEqual && priorityFeeEqual
		}

		return maxFeeEqual
	}

	return false
}

// NormalizeAddress ensures the address has the correct format using common.Address
func NormalizeAddress(address string) common.Address {
	return common.HexToAddress(address)
}

// CopyGasPrice creates a deep copy of a GasPrice struct
func CopyGasPrice(gasPrice *GasPrice) *GasPrice {
	if gasPrice == nil {
		return nil
	}

	copy := &GasPrice{}

	if gasPrice.Legacy != nil {
		copy.Legacy = new(big.Int).Set(gasPrice.Legacy)
	}
	if gasPrice.MaxFee != nil {
		copy.MaxFee = new(big.Int).Set(gasPrice.MaxFee)
	}
	if gasPrice.MaxPriorityFee != nil {
		copy.MaxPriorityFee = new(big.Int).Set(gasPrice.MaxPriorityFee)
	}

	return copy
}

// FilterAccountsByState filters accounts by their current state
func FilterAccountsByState(accounts map[common.Address]*Account, states []AccountState) []*Account {
	if len(states) == 0 {
		// Return all accounts if no state filter
		result := make([]*Account, 0, len(accounts))
		for _, account := range accounts {
			result = append(result, account)
		}
		return result
	}

	stateMap := make(map[AccountState]bool)
	for _, state := range states {
		stateMap[state] = true
	}

	result := make([]*Account, 0)
	for _, account := range accounts {
		account.mu.RLock()
		if stateMap[account.State] {
			result = append(result, account)
		}
		account.mu.RUnlock()
	}

	return result
}

// FilterAccountsByBalance filters accounts by minimum balance
func FilterAccountsByBalance(accounts []*Account, minBalance *big.Int) []*Account {
	if minBalance == nil {
		return accounts
	}

	result := make([]*Account, 0)
	for _, account := range accounts {
		account.mu.RLock()
		if account.Balance.Cmp(minBalance) >= 0 {
			result = append(result, account)
		}
		account.mu.RUnlock()
	}

	return result
}

// FilterAccountsByGasPrice filters accounts that can accept the given gas price
func FilterAccountsByGasPrice(accounts []*Account, maxGasPrice *GasPrice) []*Account {
	if maxGasPrice == nil {
		return accounts
	}

	result := make([]*Account, 0)
	for _, account := range accounts {
		account.mu.RLock()
		compatible := IsGasPriceCompatible(account.LastGas, maxGasPrice, false)
		account.mu.RUnlock()

		if compatible {
			result = append(result, account)
		}
	}

	return result
}
