package identity_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/identity/keycloakadmin"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/signup"
	"github.com/zikriyonium/TGS/internal/stations"
)

var bg = context.Background()

const e2eStation = "018f0000-0000-7000-8000-00000000000a"

const e2ePassword = "a-very-long-password-1"

func keycloakURL(t *testing.T) string {
	t.Helper()
	base := os.Getenv("TGS_TEST_KEYCLOAK_URL")
	if base == "" {
		t.Skip("TGS_TEST_KEYCLOAK_URL is not set; skipping the tests against a real Keycloak")
	}
	return strings.TrimRight(base, "/")
}

// passwordGrant signs a user in with the test client and returns the HTTP
// status and the access token (empty when the sign-in failed).
func passwordGrant(t *testing.T, base, username, password string) (int, string) {
	t.Helper()
	form := url.Values{}
	form.Set("grant_type", "password")
	form.Set("client_id", "tgs-test")
	form.Set("username", username)
	form.Set("password", password)

	resp, err := http.PostForm(base+"/realms/tgs/protocol/openid-connect/token", form)
	if err != nil {
		t.Fatalf("token request failed: %v", err)
	}
	defer resp.Body.Close()

	var body struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body.AccessToken
}

func tokenClaims(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("the token has %d parts, want 3", len(parts))
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("token payload is not base64: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatalf("token payload is not JSON: %v", err)
	}
	return claims
}

// flip changes one character in the middle of a token part, so the signature
// no longer matches. (The last character of a base64 signature may carry
// unused bits and is not a reliable place to tamper.)
func flip(token string, part int) string {
	parts := strings.Split(token, ".")
	b := []byte(parts[part])
	i := len(b) / 2
	if b[i] == 'A' {
		b[i] = 'B'
	} else {
		b[i] = 'A'
	}
	parts[part] = string(b)
	return strings.Join(parts, ".")
}

type farmerResolver struct{}

func (farmerResolver) Resolve(_ context.Context, c identity.Claims) (authz.Principal, error) {
	return authz.Principal{
		ID:          c.Subject,
		Assignments: []authz.Assignment{{Role: authz.RoleFarmer, Scope: authz.Station(e2eStation)}},
	}, nil
}

// protectedHandler answers with the subject of the authenticated caller.
func protectedHandler(t *testing.T, base, issuer, audience string) http.Handler {
	t.Helper()
	keys, err := identity.NewRemoteKeySet(identity.RemoteConfig{
		URL:               base + "/realms/tgs/protocol/openid-connect/certs",
		AllowInsecureHTTP: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := identity.NewVerifier(identity.Config{Issuer: issuer, Audience: audience}, keys, nil)
	if err != nil {
		t.Fatal(err)
	}
	authenticate, err := identity.Authenticate(verifier, farmerResolver{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := identity.PrincipalFromContext(r.Context())
		if !ok {
			http.Error(w, "no principal", http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprint(w, p.ID)
	}))
}

func callWith(h http.Handler, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestKeycloakRealTokenIsVerified(t *testing.T) {
	base := keycloakURL(t)
	issuer := base + "/realms/tgs"

	status, token := passwordGrant(t, base, "farmer@example.org", "farmer-password-123")
	if status != http.StatusOK || token == "" {
		t.Fatalf("the test user could not sign in: status %d", status)
	}
	claims := tokenClaims(t, token)
	subject, _ := claims["sub"].(string)
	if subject == "" || claims["iss"] != issuer {
		t.Fatalf("unexpected token claims: sub=%q iss=%v (want issuer %s)", subject, claims["iss"], issuer)
	}

	good := protectedHandler(t, base, issuer, "tgs-api")
	if rec := callWith(good, token); rec.Code != http.StatusOK || rec.Body.String() != subject {
		t.Fatalf("a real Keycloak token must be accepted: %d %q (want subject %q)", rec.Code, rec.Body.String(), subject)
	}

	refused := map[string]string{
		"no token":            "",
		"garbage":             "not.a.token",
		"tampered signature":  flip(token, 2),
		"tampered payload":    flip(token, 1),
		"tampered header":     flip(token, 0),
		"truncated":           token[:len(token)/2],
		"signature removed":   strings.Join(strings.Split(token, ".")[:2], ".") + ".",
		"payload of a header": strings.Split(token, ".")[0] + "." + strings.Split(token, ".")[0] + "." + strings.Split(token, ".")[2],
	}
	for name, bad := range refused {
		if rec := callWith(good, bad); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, rec.Code)
		}
	}

	if rec := callWith(protectedHandler(t, base, base+"/realms/other", "tgs-api"), token); rec.Code != http.StatusUnauthorized {
		t.Errorf("a token from another issuer must be refused: %d", rec.Code)
	}
	if rec := callWith(protectedHandler(t, base, issuer, "some-other-api"), token); rec.Code != http.StatusUnauthorized {
		t.Errorf("a token for another audience must be refused: %d", rec.Code)
	}
}

func adminClient(t *testing.T, base string) *keycloakadmin.Client {
	t.Helper()
	c, err := keycloakadmin.New(keycloakadmin.Config{
		BaseURL:           base,
		Realm:             "tgs",
		ClientID:          "tgs-backend",
		ClientSecret:      "dev-backend-secret-change-me",
		AllowInsecureHTTP: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func uniqueEmail(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "e2e-" + hex.EncodeToString(b) + "@example.org"
}

func cleanup(t *testing.T, c *keycloakadmin.Client, subject string) {
	t.Helper()
	t.Cleanup(func() { _ = c.DeleteUser(context.Background(), subject) })
}

func TestKeycloakAdminClientLifecycle(t *testing.T) {
	base := keycloakURL(t)
	c := adminClient(t, base)
	email := uniqueEmail(t)

	subject, err := c.CreateUser(bg, email, e2ePassword)
	if err != nil {
		t.Fatalf("CreateUser() error = %v (code %q); is the tgs-backend service account allowed to manage users?", err, apperr.CodeOf(err))
	}
	cleanup(t, c, subject)

	if got, err := c.Email(bg, subject); err != nil || got != email {
		t.Fatalf("Email() = %q, %v; want %q", got, err, email)
	}

	if status, _ := passwordGrant(t, base, email, e2ePassword); status == http.StatusOK {
		t.Fatal("a newly created account must be disabled and unable to sign in")
	}

	if err := c.SetEnabled(bg, subject, true); err != nil {
		t.Fatalf("SetEnabled(true) error = %v", err)
	}
	status, token := passwordGrant(t, base, email, e2ePassword)
	if status != http.StatusOK {
		t.Fatalf("an enabled account must be able to sign in, status %d", status)
	}
	if got, _ := tokenClaims(t, token)["sub"].(string); got != subject {
		t.Fatalf("the token subject is %q, want %q", got, subject)
	}

	if err := c.SetEnabled(bg, subject, false); err != nil {
		t.Fatalf("SetEnabled(false) error = %v", err)
	}
	if status, _ := passwordGrant(t, base, email, e2ePassword); status == http.StatusOK {
		t.Fatal("a disabled account must not sign in")
	}

	if _, err := c.CreateUser(bg, email, e2ePassword); apperr.CodeOf(err) != "idp_user_exists" {
		t.Fatalf("creating the same e-mail address twice: %v", err)
	}
	if _, err := c.CreateUser(bg, uniqueEmail(t), "short"); apperr.CodeOf(err) != "idp_rejected" {
		t.Fatalf("a password below the realm policy must be rejected: %v", err)
	}

	if err := c.DeleteUser(bg, subject); err != nil {
		t.Fatalf("DeleteUser() error = %v", err)
	}
	if _, err := c.Email(bg, subject); apperr.CodeOf(err) != "idp_user_not_found" {
		t.Fatalf("Email() of a deleted account: %v", err)
	}
	if err := c.DeleteUser(bg, subject); err != nil {
		t.Fatalf("deleting an account twice must not fail: %v", err)
	}
}

func TestKeycloakSignUpWorkflowEndToEnd(t *testing.T) {
	base := keycloakURL(t)
	idp := adminClient(t, base)

	station, err := stations.ParseStationID(e2eStation)
	if err != nil {
		t.Fatal(err)
	}
	store := signup.NewMemoryStore(station)
	svc, err := signup.NewService(signup.Deps{Store: store, Identity: idp})
	if err != nil {
		t.Fatal(err)
	}

	code, _, err := svc.CreateInvite(bg, "platform-admin", station, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	email := uniqueEmail(t)
	req, err := svc.Redeem(bg, code, email, e2ePassword)
	if err != nil {
		t.Fatalf("Redeem() error = %v (code %q)", err, apperr.CodeOf(err))
	}
	cleanup(t, idp, req.Subject)

	if status, _ := passwordGrant(t, base, email, e2ePassword); status == http.StatusOK {
		t.Fatal("an applicant must not be able to sign in before approval")
	}
	pending, err := svc.ListPending(bg)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range pending {
		if p.Request.ID == req.ID && p.Email == email {
			found = true
		}
	}
	if !found {
		t.Fatalf("the request must be listed with the applicant's e-mail address: %+v", pending)
	}

	if _, err := svc.Approve(bg, req.ID, "platform-admin"); err != nil {
		t.Fatalf("Approve() error = %v (code %q)", err, apperr.CodeOf(err))
	}
	status, token := passwordGrant(t, base, email, e2ePassword)
	if status != http.StatusOK {
		t.Fatalf("an approved applicant must be able to sign in, status %d", status)
	}
	if got, _ := tokenClaims(t, token)["sub"].(string); got != req.Subject {
		t.Fatalf("the token subject is %q, want the request subject %q", got, req.Subject)
	}
	if admins := store.StationAdmins(station); len(admins) != 1 || admins[0] != req.Subject {
		t.Fatalf("station admins = %v", admins)
	}

	if _, err := svc.Redeem(bg, code, uniqueEmail(t), e2ePassword); apperr.CodeOf(err) != "invite_invalid" {
		t.Fatalf("a used invite must not work again: %v", err)
	}
}

func TestKeycloakRejectDeletesTheAccount(t *testing.T) {
	base := keycloakURL(t)
	idp := adminClient(t, base)

	station, err := stations.ParseStationID(e2eStation)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := signup.NewService(signup.Deps{Store: signup.NewMemoryStore(station), Identity: idp})
	if err != nil {
		t.Fatal(err)
	}

	code, _, err := svc.CreateInvite(bg, "platform-admin", station, 0)
	if err != nil {
		t.Fatal(err)
	}
	req, err := svc.Redeem(bg, code, uniqueEmail(t), e2ePassword)
	if err != nil {
		t.Fatal(err)
	}
	cleanup(t, idp, req.Subject)

	if _, err := svc.Reject(bg, req.ID, "platform-admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := idp.Email(bg, req.Subject); apperr.CodeOf(err) != "idp_user_not_found" {
		t.Fatalf("the account of a rejected request must be gone: %v", err)
	}
}
