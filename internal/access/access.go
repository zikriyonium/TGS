// Package access lets a station admin give farmers access to a station and take
// it away again.
//
// The admin gives the e-mail address of a farmer who has registered with the
// identity provider. The backend looks the account up there and grants the
// farmer role for the station to its opaque subject. E-mail addresses are not
// stored; they are read from the identity provider when a list is shown.
package access

import (
	"context"
	"log/slog"
	"time"

	"github.com/zikriyonium/TGS/internal/identity/keycloakadmin"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/signup"
	"github.com/zikriyonium/TGS/internal/stations"
)

// MaxListLimit is the largest page of farmers: every entry costs a request to
// the identity provider.
const MaxListLimit = 200

// Access is a farmer's access to a station.
type Access struct {
	ID        string
	Subject   string
	Station   stations.StationID
	GrantedAt time.Time
}

// Store keeps the farmer assignments of stations.
//
// Errors are apperr errors: KindNotFound with code station_not_found (Grant)
// or farmer_access_not_found (Revoke), and KindInvalid for a malformed cursor
// (code cursor_invalid) or limit (code limit_invalid).
type Store interface {
	// Grant gives the subject the farmer role for the station. If the subject
	// already has it, Grant returns the existing assignment and created is
	// false.
	Grant(ctx context.Context, station stations.StationID, subject, by string, at time.Time) (a Access, created bool, err error)

	// Revoke takes an assignment of the station away. Revoking a revoked
	// assignment changes nothing.
	Revoke(ctx context.Context, station stations.StationID, id, by string, at time.Time) error

	// List returns the active farmer assignments of the station with an ID
	// greater than afterID (empty for the first page), oldest first, at most
	// limit of them (1 to MaxListLimit).
	List(ctx context.Context, station stations.StationID, afterID string, limit int) ([]Access, error)
}

// Directory is the identity provider, as far as this package needs it.
// *keycloakadmin.Client implements it.
type Directory interface {
	FindByEmail(ctx context.Context, email string) (keycloakadmin.User, error)
	Email(ctx context.Context, subject string) (string, error)
}

var _ Directory = (*keycloakadmin.Client)(nil)

// Config configures a Service.
type Config struct {
	// Store keeps the assignments. Required.
	Store Store

	// Directory looks accounts up. Required.
	Directory Directory

	// AllowUnverifiedEmail also accepts accounts whose e-mail address was not
	// verified. Without verification anybody could register somebody else's
	// address first and be given that person's access, so this is for
	// development only.
	AllowUnverifiedEmail bool

	// Clock supplies the current time. Nil uses the system clock.
	Clock clock.Clock

	// Logger receives audit and warning messages. Nil uses slog.Default().
	Logger *slog.Logger
}

// Service gives and takes away farmers' access.
type Service struct {
	cfg Config
}

// NewService creates a Service.
func NewService(cfg Config) (*Service, error) {
	if cfg.Store == nil || cfg.Directory == nil {
		return nil, apperr.New(apperr.KindInvalid, "access_config_invalid", "a store and a directory are required")
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.System{}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Service{cfg: cfg}, nil
}

// FarmerNotFound is the error when no usable farmer account has the address.
// A disabled account gets the same answer as a missing one.
func FarmerNotFound() error {
	return apperr.New(apperr.KindNotFound, "farmer_not_found",
		"no farmer account has this e-mail address; ask the farmer to register first")
}

// Grant is the result of GrantFarmer.
type Grant struct {
	Access  Access
	Email   string
	Created bool
}

func checkActor(actor string) error {
	if actor == "" || len(actor) > 255 {
		return apperr.New(apperr.KindInvalid, "actor_invalid", "the person making the change must be identified")
	}
	return nil
}

// GrantFarmer gives the farmer with the given e-mail address access to the
// station. Granting again returns the existing access.
func (s *Service) GrantFarmer(ctx context.Context, actor string, station stations.StationID, email string) (Grant, error) {
	if err := checkActor(actor); err != nil {
		return Grant{}, err
	}
	if station.IsZero() {
		return Grant{}, apperr.New(apperr.KindInvalid, "station_id_invalid", "a station is required")
	}
	email, err := signup.ValidateEmail(email)
	if err != nil {
		return Grant{}, err
	}

	user, err := s.cfg.Directory.FindByEmail(ctx, email)
	if err != nil {
		if apperr.CodeOf(err) == "idp_user_not_found" {
			return Grant{}, FarmerNotFound()
		}
		return Grant{}, err
	}
	if !user.Enabled {
		return Grant{}, FarmerNotFound()
	}
	if !user.EmailVerified && !s.cfg.AllowUnverifiedEmail {
		return Grant{}, apperr.New(apperr.KindConflict, "farmer_email_not_verified",
			"this farmer has not verified their e-mail address yet")
	}

	a, created, err := s.cfg.Store.Grant(ctx, station, user.Subject, actor, s.cfg.Clock.Now().UTC())
	if err != nil {
		return Grant{}, err
	}
	if created {
		s.cfg.Logger.InfoContext(ctx, "audit", "action", "farmer_granted", "actor", actor,
			"station", station.String(), "subject", user.Subject, "access", a.ID)
	}
	return Grant{Access: a, Email: email, Created: created}, nil
}

// RevokeFarmer takes a farmer's access to the station away.
func (s *Service) RevokeFarmer(ctx context.Context, actor string, station stations.StationID, id string) error {
	if err := checkActor(actor); err != nil {
		return err
	}
	if err := s.cfg.Store.Revoke(ctx, station, id, actor, s.cfg.Clock.Now().UTC()); err != nil {
		return err
	}
	s.cfg.Logger.InfoContext(ctx, "audit", "action", "farmer_revoked", "actor", actor,
		"station", station.String(), "access", id)
	return nil
}

// FarmerView is a farmer's access with the e-mail address, read from the
// identity provider. Email is empty when it could not be read.
type FarmerView struct {
	Access Access
	Email  string
}

// ListFarmers returns the farmers of a station, oldest first.
func (s *Service) ListFarmers(ctx context.Context, station stations.StationID, afterID string, limit int) ([]FarmerView, error) {
	rows, err := s.cfg.Store.List(ctx, station, afterID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]FarmerView, 0, len(rows))
	for _, a := range rows {
		email, err := s.cfg.Directory.Email(ctx, a.Subject)
		if err != nil {
			s.cfg.Logger.WarnContext(ctx, "could not read the e-mail address of a farmer", "access", a.ID, "code", apperr.CodeOf(err))
			email = ""
		}
		out = append(out, FarmerView{Access: a, Email: email})
	}
	return out, nil
}
