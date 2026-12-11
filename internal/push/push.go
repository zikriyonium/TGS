// Package push defines how a notification is sent to a phone, independent of
// the provider that carries it.
package push

import (
	"context"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// CodeTokenInvalid is the error code for a token the provider will never
// accept again (the app was uninstalled, the token expired). Remove it.
const CodeTokenInvalid = "push_token_invalid"

// CodeRejected is the error code for a message the provider refused for good.
// Sending it again will not help, and the token is fine.
const CodeRejected = "push_rejected"

// Message is a notification for one device.
type Message struct {
	Token string
	Title string
	Body  string
	Data  map[string]string

	// TTL is how long the provider may keep trying to deliver the message
	// while the phone is off. Zero leaves it to the provider.
	TTL time.Duration
}

// Sender sends a message. Errors are apperr errors: CodeTokenInvalid and
// CodeRejected are permanent, everything else (provider down, quota, bad
// credentials) may succeed later.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// TokenInvalid is the error for a token that can no longer be used.
func TokenInvalid() error {
	return apperr.New(apperr.KindNotFound, CodeTokenInvalid, "the push token is no longer valid")
}

// Rejected is the error for a message that was refused for good.
func Rejected(reason string) error {
	return apperr.New(apperr.KindInvalid, CodeRejected, reason)
}

// IsTokenInvalid reports whether err says the token is no longer valid.
func IsTokenInvalid(err error) bool {
	return err != nil && apperr.CodeOf(err) == CodeTokenInvalid
}

// Retryable reports whether sending the same message later may succeed.
func Retryable(err error) bool {
	if err == nil {
		return false
	}
	code := apperr.CodeOf(err)
	return code != CodeTokenInvalid && code != CodeRejected
}
