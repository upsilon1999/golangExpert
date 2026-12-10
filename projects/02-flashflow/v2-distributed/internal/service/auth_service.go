package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"example.com/flashflow-v2/internal/auth"
	"example.com/flashflow-v2/internal/db/sqlc"
	"example.com/flashflow-v2/internal/domain"
	"example.com/flashflow-v2/internal/repository/pg"
)

type AuthResult struct {
	User   domain.User    `json:"user"`
	Tokens auth.TokenPair `json:"tokens"`
}

type AuthService struct {
	store  TxRunner
	tokens *auth.Manager
}

func NewAuthService(store TxRunner, tokens *auth.Manager) *AuthService {
	return &AuthService{store: store, tokens: tokens}
}

func (s *AuthService) Register(ctx context.Context, email, username, password string) (AuthResult, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	username = strings.TrimSpace(username)
	if !strings.Contains(email, "@") || len(username) < 2 || len(username) > 64 {
		return AuthResult{}, fmt.Errorf("%w: invalid email or username", domain.ErrInvalidInput)
	}

	hashed, err := auth.HashPassword(password)
	if err != nil {
		return AuthResult{}, err
	}

	row, err := s.store.Queries().CreateUser(ctx, sqlc.CreateUserParams{
		Email:        email,
		Username:     username,
		PasswordHash: hashed,
		Role:         domain.RoleUser,
	})
	if err != nil {
		if pg.IsUniqueViolation(err) {
			return AuthResult{}, domain.ErrEmailAlreadyExists
		}
		return AuthResult{}, pg.TranslateError(err)
	}

	pair, err := s.tokens.IssuePair(ctx, row.ID, row.Role)
	if err != nil {
		return AuthResult{}, err
	}
	return AuthResult{User: mapUser(row), Tokens: pair}, nil
}

func (s *AuthService) Login(ctx context.Context, email, password string) (AuthResult, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || password == "" {
		return AuthResult{}, domain.ErrInvalidCredentials
	}

	row, err := s.store.Queries().GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AuthResult{}, domain.ErrInvalidCredentials
		}
		return AuthResult{}, pg.TranslateError(err)
	}

	if !auth.VerifyPassword(row.PasswordHash, password) {
		return AuthResult{}, domain.ErrInvalidCredentials
	}

	pair, err := s.tokens.IssuePair(ctx, row.ID, row.Role)
	if err != nil {
		return AuthResult{}, err
	}
	return AuthResult{User: mapUser(row), Tokens: pair}, nil
}

func (s *AuthService) Refresh(ctx context.Context, rawRefreshToken string) (auth.TokenPair, error) {
	pair, _, err := s.tokens.RotateRefresh(ctx, rawRefreshToken)
	if err != nil {
		return auth.TokenPair{}, err
	}
	return pair, nil
}

func (s *AuthService) Logout(ctx context.Context, claims *auth.Claims, rawRefreshToken string) error {
	return s.tokens.Logout(ctx, claims, rawRefreshToken)
}

func (s *AuthService) GetProfile(ctx context.Context, userID int64) (domain.User, error) {
	row, err := s.store.Queries().GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.User{}, domain.ErrUnauthorized
		}
		return domain.User{}, pg.TranslateError(err)
	}
	return mapUser(row), nil
}

func mapUser(r sqlc.User) domain.User {
	return domain.User{
		ID:           r.ID,
		Email:        r.Email,
		Username:     r.Username,
		PasswordHash: r.PasswordHash,
		Role:         r.Role,
		CreatedAt:    r.CreatedAt,
		UpdatedAt:    r.UpdatedAt,
	}
}
