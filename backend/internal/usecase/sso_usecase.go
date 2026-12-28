package usecase

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wit/wit-backend/internal/domain"
)

// SSOUserRepository is what single sign-on needs on top of the user store.
type SSOUserRepository interface {
	domain.UserRepository
	GetBySSOSubject(ctx context.Context, subject string) (*domain.User, error)
	LinkSSO(ctx context.Context, id uuid.UUID, subject string, at time.Time) error
}

// SSOIdentity is what a verified id_token says about a person.
type SSOIdentity struct {
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
}

// SSOUsecase turns a W System identity into a local account.
type SSOUsecase struct{ repo SSOUserRepository }

// NewSSOUsecase wires an SSOUsecase.
func NewSSOUsecase(repo SSOUserRepository) *SSOUsecase { return &SSOUsecase{repo: repo} }

// SignIn returns the account for an identity: the one linked to its subject,
// else the one holding its verified email (linked from then on), else a new
// viewer. A suspended account is refused.
func (uc *SSOUsecase) SignIn(ctx context.Context, id SSOIdentity) (*domain.User, error) {
	if id.Subject == "" {
		return nil, fmt.Errorf("%w: identity has no subject", domain.ErrUnauthorized)
	}
	now := time.Now().UTC()

	u, err := uc.repo.GetBySSOSubject(ctx, id.Subject)
	if errors.Is(err, domain.ErrNotFound) {
		u, err = uc.linkOrCreate(ctx, id, now)
	}
	if err != nil {
		return nil, fmt.Errorf("sso sign-in: %w", err)
	}
	if u.Status == domain.StatusSuspended {
		return nil, fmt.Errorf("%w: account suspended", domain.ErrForbidden)
	}
	if err := uc.repo.TouchLogin(ctx, u.ID, now); err != nil {
		log.Printf("sso sign-in: %v", err)
	}
	return u, nil
}

func (uc *SSOUsecase) linkOrCreate(ctx context.Context, id SSOIdentity, now time.Time) (*domain.User, error) {
	email := strings.ToLower(strings.TrimSpace(id.Email))
	// Both paths below trust the address, so it has to be a proven one.
	if !id.EmailVerified || !emailRegexp.MatchString(email) {
		return nil, fmt.Errorf("%w: identity has no verified email", domain.ErrForbidden)
	}

	u, err := uc.repo.GetByEmail(ctx, email)
	switch {
	case err == nil:
		if u.Status == domain.StatusSuspended {
			return u, nil // refused by the caller, and left unlinked
		}
		if err := uc.repo.LinkSSO(ctx, u.ID, id.Subject, now); err != nil {
			return nil, err
		}
		return u, nil
	case !errors.Is(err, domain.ErrNotFound):
		return nil, err
	}

	name := strings.TrimSpace(id.Name)
	if name == "" {
		name = email
	}
	u = &domain.User{
		ID:     uuid.New(),
		Name:   name,
		Email:  email,
		Role:   domain.RoleViewer,
		Status: domain.StatusActive,
		// No password: an empty hash matches nothing.
		EmailVerifiedAt: &now,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := uc.repo.Create(ctx, u); err != nil {
		return nil, err
	}
	if err := uc.repo.LinkSSO(ctx, u.ID, id.Subject, now); err != nil {
		return nil, err
	}
	return u, nil
}
