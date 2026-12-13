package domain

import (
	"errors"
	"fmt"
)

var (
	// ErrNotFound indicates a requested entity does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict indicates a uniqueness or state conflict.
	ErrConflict = errors.New("conflict")
	// ErrInvalidInput indicates a validation or malformed input error.
	ErrInvalidInput = errors.New("invalid input")
	// ErrUnauthorized indicates missing or invalid credentials.
	ErrUnauthorized = errors.New("unauthorized")
	// ErrForbidden indicates insufficient permissions for an operation.
	ErrForbidden = errors.New("forbidden")
	// ErrUnsupportedProtocol indicates an unrecognized contract protocol.
	ErrUnsupportedProtocol = errors.New("unsupported protocol")
)

// AppError wraps a sentinel error with a machine-readable code and message.
type AppError struct {
	Err     error
	Code    string
	Message string
}

func (e *AppError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return e.Err.Error()
}

func (e *AppError) Unwrap() error {
	return e.Err
}

// NotFound constructs a typed not-found error.
func NotFound(entity, id string) error {
	return &AppError{
		Err:     ErrNotFound,
		Code:    "NOT_FOUND",
		Message: fmt.Sprintf("%s %q not found", entity, id),
	}
}

// Conflict constructs a typed conflict error.
func Conflict(code, msg string) error {
	return &AppError{
		Err:     ErrConflict,
		Code:    code,
		Message: msg,
	}
}

// InvalidInput constructs a typed validation error.
func InvalidInput(msg string) error {
	return &AppError{
		Err:     ErrInvalidInput,
		Code:    "INVALID_INPUT",
		Message: msg,
	}
}
