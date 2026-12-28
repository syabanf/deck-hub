package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wit/wit-backend/internal/domain"
)

// GetBySSOSubject finds the account linked to a W System employee.
func (r *UserRepository) GetBySSOSubject(ctx context.Context, subject string) (*domain.User, error) {
	q := `SELECT ` + userColumns + ` FROM users WHERE sso_subject = $1`
	u, err := scanUser(r.pool.QueryRow(ctx, q, subject))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: sso user", domain.ErrNotFound)
		}
		return nil, fmt.Errorf("query user by sso subject: %w", err)
	}
	return u, nil
}

// LinkSSO attaches a W System subject to an account that has none, and marks
// its address verified. An account that was never verified also loses its
// password: whoever registered it never proved the address was theirs.
func (r *UserRepository) LinkSSO(ctx context.Context, id uuid.UUID, subject string, at time.Time) error {
	const q = `
		UPDATE users
		SET sso_subject = $2,
		    password_hash = CASE WHEN email_verified_at IS NULL THEN '' ELSE password_hash END,
		    email_verified_at = COALESCE(email_verified_at, $3),
		    updated_at = $3
		WHERE id = $1 AND sso_subject IS NULL`
	tag, err := r.pool.Exec(ctx, q, id, subject, at)
	if err != nil {
		return fmt.Errorf("link sso: %w", mapWriteErr(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: account is already linked", domain.ErrConflict)
	}
	return nil
}
