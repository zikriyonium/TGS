package signup

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/stations"
)

const minInviteTTL = time.Hour

const maxInviteTTL = 14 * 24 * time.Hour

// DefaultInviteTTL is how long an invite is valid when no time is given.
const DefaultInviteTTL = 7 * 24 * time.Hour

const maxPending = 50

// Store keeps invites and requests.
//
// Errors are apperr errors. ClaimInvite returns InviteInvalid for every
// invite that cannot be used. Approve and Reject are idempotent for a request
// that already has that decision and return KindConflict (code
// request_already_rejected or request_already_approved) for the opposite one.
// Approve also grants the station_admin role for the request's station, in the
// same transaction.
type Store interface {
	CreateInvite(ctx context.Context, n NewInvite) (Invite, error)

	// ClaimInvite marks the invite with the given code hash as redeemed if it
	// is still usable at now.
	ClaimInvite(ctx context.Context, codeHash []byte, now time.Time) (Invite, error)

	// ReleaseInvite undoes a claim whose request was never created.
	ReleaseInvite(ctx context.Context, id string) error

	CreateRequest(ctx context.Context, n NewRequest) (Request, error)

	ListPending(ctx context.Context, limit int) ([]Request, error)

	Approve(ctx context.Context, id, by string, now time.Time) (Request, error)

	Reject(ctx context.Context, id, by string, now time.Time) (Request, error)
}

// IdentityAdmin manages accounts in the identity provider (Keycloak).
//
// CreateUser creates a disabled account and returns its subject. Errors use
// the codes idp_user_exists (the e-mail address is taken), idp_rejected (the
// provider refused the details), idp_user_not_found and idp_unavailable.
// DeleteUser succeeds when the account does not exist.
type IdentityAdmin interface {
	CreateUser(ctx context.Context, email, password string) (subject string, err error)
	SetEnabled(ctx context.Context, subject string, enabled bool) error
	DeleteUser(ctx context.Context, subject string) error
	Email(ctx context.Context, subject string) (string, error)
}

// Deps are the collaborators of a Service.
type Deps struct {
	// Store keeps invites and requests. Required.
	Store Store

	// Identity manages accounts in the identity provider. Required.
	Identity IdentityAdmin

	// Clock supplies the current time. Nil uses the system clock.
	Clock clock.Clock

	// Entropy is the source of randomness for invite codes. Nil uses
	// crypto/rand.
	Entropy io.Reader

	// Logger receives audit and warning messages. Nil uses slog.Default().
	Logger *slog.Logger
}

// Service runs the sign-up workflow.
type Service struct {
	d Deps
}

// NewService creates a Service.
func NewService(d Deps) (*Service, error) {
	if d.Store == nil || d.Identity == nil {
		return nil, apperr.New(apperr.KindInvalid, "signup_config_invalid", "a store and an identity provider are required")
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{d: d}, nil
}

// CreateInvite creates an invite for a station and returns the code. The code
// is returned only here and cannot be recovered later. A zero ttl selects
// DefaultInviteTTL; the allowed range is 1 hour to 14 days.
func (s *Service) CreateInvite(ctx context.Context, createdBy string, station stations.StationID, ttl time.Duration) (string, Invite, error) {
	if createdBy == "" || len(createdBy) > 255 {
		return "", Invite{}, apperr.New(apperr.KindInvalid, "invite_invalid_creator", "the creator of an invite must be identified")
	}
	if station.IsZero() {
		return "", Invite{}, apperr.New(apperr.KindInvalid, "station_id_invalid", "an invite needs a station")
	}
	if ttl == 0 {
		ttl = DefaultInviteTTL
	}
	if ttl < minInviteTTL || ttl > maxInviteTTL {
		return "", Invite{}, apperr.New(apperr.KindInvalid, "invite_ttl_invalid", "an invite must be valid for 1 hour to 14 days")
	}

	code, err := NewInviteCode(s.d.Entropy)
	if err != nil {
		return "", Invite{}, err
	}
	now := s.d.Clock.Now().UTC()
	invite, err := s.d.Store.CreateInvite(ctx, NewInvite{
		CodeHash: HashCode(code), Station: station, CreatedBy: createdBy, CreatedAt: now, ExpiresAt: now.Add(ttl),
	})
	if err != nil {
		return "", Invite{}, err
	}
	s.d.Logger.InfoContext(ctx, "audit", "action", "invite_created", "actor", createdBy, "invite", invite.ID, "station", station.String())
	return code, invite, nil
}

// Redeem turns an invite into a pending sign-up request.
//
// The invite is claimed first; if creating the account or the request fails,
// the work is undone (the account is deleted and the invite released), so the
// person can try again with the same code.
func (s *Service) Redeem(ctx context.Context, code, email, password string) (Request, error) {
	if !ValidCodeFormat(code) {
		return Request{}, InviteInvalid()
	}
	email, err := ValidateEmail(email)
	if err != nil {
		return Request{}, err
	}
	if err := ValidatePassword(password, email); err != nil {
		return Request{}, err
	}

	now := s.d.Clock.Now().UTC()
	invite, err := s.d.Store.ClaimInvite(ctx, HashCode(code), now)
	if err != nil {
		return Request{}, err
	}

	subject, err := s.d.Identity.CreateUser(ctx, email, password)
	if err != nil {
		s.releaseInvite(ctx, invite.ID)
		return Request{}, mapIdentityError(err)
	}

	request, err := s.d.Store.CreateRequest(ctx, NewRequest{
		InviteID: invite.ID, Subject: subject, Station: invite.Station, CreatedAt: now,
	})
	if err != nil {
		bg, cancel := background(ctx)
		defer cancel()
		if delErr := s.d.Identity.DeleteUser(bg, subject); delErr != nil {
			s.d.Logger.ErrorContext(ctx, "could not delete an account after a failed sign-up", "subject", subject, "code", apperr.CodeOf(delErr))
		}
		s.releaseInvite(ctx, invite.ID)
		return Request{}, err
	}

	s.d.Logger.InfoContext(ctx, "audit", "action", "signup_requested", "request", request.ID, "subject", subject, "station", invite.Station.String())
	return request, nil
}

// PendingRequest is a request together with the e-mail address of the
// applicant, read from the identity provider.
type PendingRequest struct {
	Request Request
	Email   string
}

// ListPending returns the requests waiting for a decision, oldest first, at
// most 50. An e-mail address that cannot be read is left empty.
func (s *Service) ListPending(ctx context.Context) ([]PendingRequest, error) {
	requests, err := s.d.Store.ListPending(ctx, maxPending)
	if err != nil {
		return nil, err
	}
	out := make([]PendingRequest, 0, len(requests))
	for _, r := range requests {
		email, err := s.d.Identity.Email(ctx, r.Subject)
		if err != nil {
			s.d.Logger.WarnContext(ctx, "could not read the e-mail address of a pending sign-up", "request", r.ID, "code", apperr.CodeOf(err))
			email = ""
		}
		out = append(out, PendingRequest{Request: r, Email: email})
	}
	return out, nil
}

// Approve grants the role and enables the account. If the account cannot be
// enabled the error says so and the request stays approved: approving again
// repeats only the enabling.
func (s *Service) Approve(ctx context.Context, id, by string) (Request, error) {
	request, err := s.d.Store.Approve(ctx, id, by, s.d.Clock.Now().UTC())
	if err != nil {
		return Request{}, err
	}
	if err := s.d.Identity.SetEnabled(ctx, request.Subject, true); err != nil {
		if apperr.CodeOf(err) == "idp_user_not_found" {
			return request, apperr.Wrap(apperr.KindNotFound, "signup_account_missing", "the account of this request no longer exists", err)
		}
		return request, apperr.Wrap(apperr.KindUnavailable, "identity_provider_unavailable", "the account could not be enabled, try again", err)
	}
	s.d.Logger.InfoContext(ctx, "audit", "action", "signup_approved", "actor", by, "request", request.ID, "subject", request.Subject, "station", request.Station.String())
	return request, nil
}

// Reject refuses a request and deletes the account. If the account cannot be
// deleted it stays disabled and the problem is logged.
func (s *Service) Reject(ctx context.Context, id, by string) (Request, error) {
	request, err := s.d.Store.Reject(ctx, id, by, s.d.Clock.Now().UTC())
	if err != nil {
		return Request{}, err
	}
	bg, cancel := background(ctx)
	defer cancel()
	if err := s.d.Identity.DeleteUser(bg, request.Subject); err != nil {
		s.d.Logger.ErrorContext(ctx, "could not delete the account of a rejected sign-up", "request", request.ID, "code", apperr.CodeOf(err))
	}
	s.d.Logger.InfoContext(ctx, "audit", "action", "signup_rejected", "actor", by, "request", request.ID)
	return request, nil
}

func (s *Service) releaseInvite(ctx context.Context, id string) {
	bg, cancel := background(ctx)
	defer cancel()
	if err := s.d.Store.ReleaseInvite(bg, id); err != nil {
		s.d.Logger.ErrorContext(ctx, "could not release an invite", "invite", id, "code", apperr.CodeOf(err))
	}
}

// background returns a context that survives the cancellation of ctx, for
// cleanup that must finish even if the caller went away.
func background(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

func mapIdentityError(err error) error {
	switch apperr.CodeOf(err) {
	case "idp_user_exists":
		return apperr.New(apperr.KindConflict, "email_unavailable", "this e-mail address cannot be used")
	case "idp_rejected":
		return apperr.New(apperr.KindInvalid, "signup_rejected", "the sign-up details were rejected, check the e-mail address and the password")
	default:
		return err
	}
}
