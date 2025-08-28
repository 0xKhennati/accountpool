package accountpool

import "fmt"

// AccountPoolErrorType represents different types of errors
type AccountPoolErrorType int

const (
	ErrTypeInvalidKeyPair AccountPoolErrorType = iota
	ErrTypeRPCFailure
	ErrTypeInsufficientBalance
	ErrTypeNoAvailableAccounts
	ErrTypeInvalidNonce
	ErrTypeAccountNotFound
	ErrTypeInvalidState
	ErrTypeNotInitialized
	ErrTypeAlreadyInitialized
	ErrTypeInvalidConfig
	ErrTypeAddressMismatch
	ErrTypeInvalidPrivateKey
	ErrTypeTimeout
	ErrTypeInvalidCriteria
)

// AccountPoolError represents a custom error type for the account pool
type AccountPoolError struct {
	Type    AccountPoolErrorType
	Message string
	Err     error
}

// Error implements the error interface
func (e *AccountPoolError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Err)
	}
	return e.Message
}

// Unwrap returns the underlying error
func (e *AccountPoolError) Unwrap() error {
	return e.Err
}

// NewAccountPoolError creates a new AccountPoolError
func NewAccountPoolError(errType AccountPoolErrorType, message string, err error) *AccountPoolError {
	return &AccountPoolError{
		Type:    errType,
		Message: message,
		Err:     err,
	}
}

// Predefined error variables for common errors
var (
	ErrAccountNotFound     = NewAccountPoolError(ErrTypeAccountNotFound, "account not found", nil)
	ErrInvalidPrivateKey   = NewAccountPoolError(ErrTypeInvalidPrivateKey, "invalid private key", nil)
	ErrAddressMismatch     = NewAccountPoolError(ErrTypeAddressMismatch, "address does not match private key", nil)
	ErrInvalidState        = NewAccountPoolError(ErrTypeInvalidState, "invalid account state", nil)
	ErrNotInitialized      = NewAccountPoolError(ErrTypeNotInitialized, "account pool not initialized", nil)
	ErrAlreadyInitialized  = NewAccountPoolError(ErrTypeAlreadyInitialized, "account pool already initialized", nil)
	ErrInvalidConfig       = NewAccountPoolError(ErrTypeInvalidConfig, "invalid configuration", nil)
	ErrNoAvailableAccounts = NewAccountPoolError(ErrTypeNoAvailableAccounts, "no available accounts", nil)
	ErrInsufficientBalance = NewAccountPoolError(ErrTypeInsufficientBalance, "insufficient balance", nil)
)

// IsErrorType checks if an error is of a specific type
func IsErrorType(err error, errType AccountPoolErrorType) bool {
	if apErr, ok := err.(*AccountPoolError); ok {
		return apErr.Type == errType
	}
	return false
}
