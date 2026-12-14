package keycloakadmin

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// User is an account of the identity provider, as far as access management
// needs it.
type User struct {
	Subject       string
	Email         string
	Enabled       bool
	EmailVerified bool
}

func containsControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// FindByEmail returns the account with the given e-mail address. It returns
// KindNotFound with code idp_user_not_found when there is none.
func (c *Client) FindByEmail(ctx context.Context, email string) (User, error) {
	if email == "" || len(email) > 254 || containsControl(email) {
		return User{}, apperr.New(apperr.KindInvalid, "idp_rejected", "the e-mail address is not valid")
	}

	u := c.adminUsers()
	q := u.Query()
	q.Set("email", email)
	q.Set("exact", "true")
	u.RawQuery = q.Encode()

	status, _, data, err := c.call(ctx, http.MethodGet, u, nil)
	if err != nil {
		return User{}, err
	}
	if status != http.StatusOK {
		return User{}, statusError(status)
	}

	var users []struct {
		ID            string `json:"id"`
		Email         string `json:"email"`
		Enabled       bool   `json:"enabled"`
		EmailVerified bool   `json:"emailVerified"`
	}
	if err := json.Unmarshal(data, &users); err != nil {
		return User{}, apperr.New(apperr.KindInternal, "idp_unexpected_response", "the identity provider returned an unusable answer")
	}

	switch len(users) {
	case 0:
		return User{}, apperr.New(apperr.KindNotFound, "idp_user_not_found", "account not found")
	case 1:
		if !uuidPattern.MatchString(users[0].ID) {
			return User{}, apperr.New(apperr.KindInternal, "idp_unexpected_response", "the identity provider returned an unusable account")
		}
		return User{Subject: users[0].ID, Email: users[0].Email, Enabled: users[0].Enabled, EmailVerified: users[0].EmailVerified}, nil
	default:
		return User{}, apperr.New(apperr.KindInternal, "idp_unexpected_response", "several accounts have this e-mail address")
	}
}
