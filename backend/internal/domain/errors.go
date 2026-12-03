package domain

import "errors"

var (
	ErrNotFound               = errors.New("record not found")
	ErrCartNotFound           = errors.New("cart not found")
	ErrCartEmpty              = errors.New("cart is empty")
	ErrCartAbandoned          = errors.New("cart has been abandoned")
	ErrCartCheckedOut         = errors.New("cart already checked out")
	ErrProductNotFound        = errors.New("product not found")
	ErrProductInactive        = errors.New("product is inactive")
	ErrOrderNotFound          = errors.New("order not found")
	ErrOrderExpired           = errors.New("order payment session expired")
	ErrOrderAlreadyPaid       = errors.New("order is already paid")
	ErrInvalidOrderState      = errors.New("invalid order state for operation")
	ErrInvalidAmount          = errors.New("transaction amount does not match order total")
	ErrInvalidSignature       = errors.New("invalid webhook HMAC signature")
	ErrDuplicateCallback      = errors.New("duplicate payment transaction callback")
	ErrIdempotencyKeyConflict = errors.New("idempotency key already used for a different cart")
	ErrInvalidIdempotencyKey  = errors.New("invalid idempotency key")
)
