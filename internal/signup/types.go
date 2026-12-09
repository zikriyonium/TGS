// Package signup implements the invite-based sign-up of station admins.
//
// A platform admin creates a one-time invite for a station. The invited person
// redeems it with an e-mail address and a password; the account is created in
// the identity provider but stays disabled. A platform admin then approves the
// request, which enables the account and grants the station_admin role for the
// station, or rejects it, which deletes the account.
//
// The backend never stores an e-mail address, a name or a password: the
// identity provider does, and requests refer to the user by the opaque
// subject.
package signup

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
)

// CodePrefix starts every invite code. It makes a leaked code recognisable.
const CodePrefix = "tgsi_"

const codeBytes = 32

var codePattern = regexp.MustCompile(`^tgsi_[A-Za-z0-9_-]{43}$`)

// Request statuses.
const StatusPending = "pending"

// StatusApproved is the status of a request that was accepted.
const StatusApproved = "approved"

// StatusRejected is the status of a request that was refused.
const StatusRejected = "rejected"

// Invite is a stored invite. The code itself is not part of it.
type Invite struct {
	ID         string
	Station    stations.StationID
	CreatedBy  string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	RedeemedAt time.Time
	RevokedAt  time.Time
}

// NewInvite is what a Store needs to create an invite.
type NewInvite struct {
	CodeHash  []byte
	Station   stations.StationID
	CreatedBy string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Request is a sign-up waiting for, or having received, a decision.
type Request struct {
	ID        string
	InviteID  string
	Subject   string
	Station   stations.StationID
	Status    string
	CreatedAt time.Time
	DecidedAt time.Time
	DecidedBy string
}

// NewRequest is what a Store needs to create a request.
type NewRequest struct {
	InviteID  string
	Subject   string
	Station   stations.StationID
	CreatedAt time.Time
}

// NewInviteCode returns a new random invite code: the prefix followed by 32
// random bytes in URL-safe base64. A nil entropy source uses crypto/rand.
func NewInviteCode(entropy io.Reader) (string, error) {
	if entropy == nil {
		entropy = rand.Reader
	}
	b := make([]byte, codeBytes)
	if _, err := io.ReadFull(entropy, b); err != nil {
		return "", apperr.Wrap(apperr.KindInternal, "invite_entropy_failed", "could not generate an invite code", err)
	}
	return CodePrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// ValidCodeFormat reports whether code has the shape of an invite code. It is
// checked before anything is looked up, so malformed guesses never reach the
// database.
func ValidCodeFormat(code string) bool {
	return codePattern.MatchString(code)
}

// HashCode returns the SHA-256 of an invite code, the only form in which it
// is stored.
func HashCode(code string) []byte {
	sum := sha256.Sum256([]byte(code))
	return sum[:]
}

// ValidateEmail checks an e-mail address and returns it in lower case.
func ValidateEmail(s string) (string, error) {
	bad := len(s) == 0 || len(s) > 254 || !utf8.ValidString(s)
	if !bad {
		for _, r := range s {
			if r < 0x20 || r == 0x7f || r == ' ' {
				bad = true
				break
			}
		}
	}
	if !bad {
		addr, err := mail.ParseAddress(s)
		at := strings.LastIndex(s, "@")
		bad = err != nil || addr.Address != s || at < 1 || !strings.Contains(s[at+1:], ".")
	}
	if bad {
		return "", apperr.New(apperr.KindInvalid, "email_invalid", "e-mail address is not valid")
	}
	return strings.ToLower(s), nil
}

// ValidatePassword checks the length rules of a password. The identity
// provider applies its own policy on top of this.
func ValidatePassword(password, email string) error {
	n := utf8.RuneCountInString(password)
	bad := !utf8.ValidString(password) || n < 12 || n > 128 ||
		strings.ContainsRune(password, 0) || strings.EqualFold(password, email)
	if bad {
		return apperr.New(apperr.KindInvalid, "password_invalid",
			"password must be 12 to 128 characters and must not be your e-mail address")
	}
	return nil
}

// InviteInvalid is the one error given for every unusable invite: unknown,
// expired, revoked or already used. Telling them apart would help someone who
// is guessing codes.
func InviteInvalid() error {
	return apperr.New(apperr.KindInvalid, "invite_invalid", "the invite is not valid or has expired")
}

// RequestNotFound is the error for an unknown sign-up request.
func RequestNotFound() error {
	return apperr.New(apperr.KindNotFound, "signup_request_not_found", "sign-up request not found")
}
