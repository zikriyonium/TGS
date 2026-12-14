package access_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/access"
	"github.com/zikriyonium/TGS/internal/identity/keycloakadmin"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
)

var bg = context.Background()

func realKeycloak(t *testing.T) *keycloakadmin.Client {
	t.Helper()
	base := os.Getenv("TGS_TEST_KEYCLOAK_URL")
	if base == "" {
		t.Skip("TGS_TEST_KEYCLOAK_URL is not set; skipping the tests against a real Keycloak")
	}
	c, err := keycloakadmin.New(keycloakadmin.Config{
		BaseURL:           strings.TrimRight(base, "/"),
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

func TestKeycloakFindByEmail(t *testing.T) {
	c := realKeycloak(t)

	u, err := c.FindByEmail(bg, "farmer@example.org")
	if err != nil || u.Subject == "" || u.Email != "farmer@example.org" || !u.Enabled || !u.EmailVerified {
		t.Fatalf("FindByEmail() of the test farmer = %+v, %v", u, err)
	}
	if upper, err := c.FindByEmail(bg, "FARMER@example.org"); err != nil || upper.Subject != u.Subject {
		t.Fatalf("the search must not depend on case: %+v, %v", upper, err)
	}
	if _, err := c.FindByEmail(bg, "nobody-here@example.org"); apperr.CodeOf(err) != "idp_user_not_found" {
		t.Fatalf("an unknown address: %v", err)
	}
}

func TestKeycloakGrantFarmerEndToEnd(t *testing.T) {
	c := realKeycloak(t)
	station, err := stations.ParseStationID("018f0000-0000-7000-8000-00000000000a")
	if err != nil {
		t.Fatal(err)
	}
	svc, err := access.NewService(access.Config{Store: access.NewMemoryStore(station), Directory: c})
	if err != nil {
		t.Fatal(err)
	}

	g, err := svc.GrantFarmer(bg, "station-admin", station, "farmer@example.org")
	if err != nil || !g.Created {
		t.Fatalf("GrantFarmer() = %+v, %v (code %q)", g, err, apperr.CodeOf(err))
	}
	list, err := svc.ListFarmers(bg, station, "", 10)
	if err != nil || len(list) != 1 || list[0].Email != "farmer@example.org" {
		t.Fatalf("ListFarmers() = %+v, %v; the address must be read from Keycloak", list, err)
	}
	if _, err := svc.GrantFarmer(bg, "station-admin", station, "nobody-here@example.org"); apperr.CodeOf(err) != "farmer_not_found" {
		t.Fatalf("an unknown address: %v", err)
	}

	// An account that was just created is disabled and unverified.
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	email := "access-" + hex.EncodeToString(raw) + "@example.org"
	subject, err := c.CreateUser(bg, email, "a-very-long-password-1")
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}
	t.Cleanup(func() { _ = c.DeleteUser(context.Background(), subject) })

	if _, err := svc.GrantFarmer(bg, "station-admin", station, email); apperr.CodeOf(err) != "farmer_not_found" {
		t.Fatalf("a disabled account must look like a missing one: %v", err)
	}
	if err := c.SetEnabled(bg, subject, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GrantFarmer(bg, "station-admin", station, email); apperr.CodeOf(err) != "farmer_email_not_verified" {
		t.Fatalf("an unverified address must be refused: %v", err)
	}
}
