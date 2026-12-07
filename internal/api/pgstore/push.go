package pgstore

import (
	"context"
	"crypto/sha256"

	"github.com/jackc/pgx/v5"

	"github.com/zikriyonium/TGS/internal/api"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

const maxTokensPerSubject = 20

// Register implements api.PushTokens. A token that belonged to another user is
// removed from that user first, so notifications never reach a previous
// owner of the phone.
func (s *Store) Register(ctx context.Context, subject, token, platform string) (api.PushRegistration, error) {
	sum := sha256.Sum256([]byte(token))
	hash := sum[:]

	var reg api.PushRegistration
	err := postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`DELETE FROM push_tokens WHERE token_sha256 = $1 AND subject <> $2`, hash, subject); err != nil {
			return err
		}

		var others int64
		if err := tx.QueryRow(ctx,
			`SELECT count(*) FROM push_tokens WHERE subject = $1 AND token_sha256 <> $2`, subject, hash).Scan(&others); err != nil {
			return err
		}
		if others >= maxTokensPerSubject {
			return apperr.New(apperr.KindInvalid, "push_token_limit_reached", "too many push tokens are registered for this user")
		}

		return tx.QueryRow(ctx, `
			INSERT INTO push_tokens (subject, platform, token, token_sha256)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (subject, token_sha256) DO UPDATE SET platform = EXCLUDED.platform
			RETURNING id::text, created_at`,
			subject, platform, token, hash).Scan(&reg.ID, &reg.CreatedAt)
	})
	if err != nil {
		return api.PushRegistration{}, err
	}
	reg.CreatedAt = reg.CreatedAt.UTC()
	return reg, nil
}

// Delete implements api.PushTokens.
func (s *Store) Delete(ctx context.Context, subject, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM push_tokens WHERE id = $1::text::uuid AND subject = $2`, id, subject)
	if err != nil {
		return postgres.MapError(err)
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(apperr.KindNotFound, "push_token_not_found", "push token not found")
	}
	return nil
}
