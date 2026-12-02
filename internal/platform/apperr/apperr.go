// Package apperr provides typed, classified application errors.
//
// Every error carries a Kind (used for retry and transport decisions), a
// stable machine-readable code, and a message that is safe to show to
// callers. The underlying cause is kept for logs and is never exposed
// through Message.
package apperr

import (
	"context"
	"errors"
	"fmt"
)

// Kind classifies an error. The zero value is KindInternal so that an
// unclassified error is always treated as an internal failure.
type Kind uint8

const (
	KindInternal Kind = iota
	KindInvalid
	KindNotFound
	KindConflict
	KindUnauthenticated
	KindPermissionDenied
	KindRateLimited
	KindUnavailable
	KindTimeout
	KindCanceled
)

// String returns a stable lowercase name for the kind.
func (k Kind) String() string {
	switch k {
	case KindInvalid:
		return "invalid"
	case KindNotFound:
		return "not_found"
	case KindConflict:
		return "conflict"
	case KindUnauthenticated:
		return "unauthenticated"
	case KindPermissionDenied:
		return "permission_denied"
	case KindRateLimited:
		return "rate_limited"
	case KindUnavailable:
		return "unavailable"
	case KindTimeout:
		return "timeout"
	case KindCanceled:
		return "canceled"
	default:
		return "internal"
	}
}

// Retryable reports whether an operation that failed with this kind may
// succeed if retried later with backoff.
func (k Kind) Retryable() bool {
	switch k {
	case KindUnavailable, KindTimeout, KindRateLimited:
		return true
	default:
		return false
	}
}

// Error is a classified application error.
type Error struct {
	kind  Kind
	code  string
	msg   string
	cause error
}

// New creates an Error without an underlying cause.
func New(kind Kind, code, msg string) *Error {
	return &Error{kind: kind, code: code, msg: msg}
}

// Wrap creates an Error that wraps an underlying cause.
func Wrap(kind Kind, code, msg string, cause error) *Error {
	return &Error{kind: kind, code: code, msg: msg, cause: cause}
}

// Error implements the error interface. The result includes the cause and
// is intended for logs, not for API responses.
func (e *Error) Error() string {
	if e.cause == nil {
		return fmt.Sprintf("%s: %s", e.code, e.msg)
	}
	return fmt.Sprintf("%s: %s: %v", e.code, e.msg, e.cause)
}

// Unwrap returns the underlying cause so errors.Is and errors.As work.
func (e *Error) Unwrap() error { return e.cause }

// Kind returns the classification of the error.
func (e *Error) Kind() Kind { return e.kind }

// Code returns the stable machine-readable code.
func (e *Error) Code() string { return e.code }

// Message returns the caller-safe message.
func (e *Error) Message() string { return e.msg }

// KindOf returns the Kind of err. It finds the first *Error in the chain.
// Standard context errors are mapped to KindTimeout and KindCanceled.
// Anything else, including nil, is KindInternal.
func KindOf(err error) Kind {
	var ae *Error
	if errors.As(err, &ae) {
		return ae.kind
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return KindTimeout
	case errors.Is(err, context.Canceled):
		return KindCanceled
	default:
		return KindInternal
	}
}

// CodeOf returns the stable code of err, or "internal" when err is not a
// classified application error.
func CodeOf(err error) string {
	var ae *Error
	if errors.As(err, &ae) {
		return ae.code
	}
	return "internal"
}

// MessageOf returns a message that is safe to expose to callers. Errors
// that are not classified application errors never leak their text.
func MessageOf(err error) string {
	var ae *Error
	if errors.As(err, &ae) {
		return ae.msg
	}
	return "internal error"
}

// IsRetryable reports whether err is worth retrying with backoff.
func IsRetryable(err error) bool {
	return KindOf(err).Retryable()
}
