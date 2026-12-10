package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"example.com/flashflow-v2/internal/domain"
)

const (
	TokenTypeAccess  = "access"
	TokenTypeRefresh = "refresh"
)

type Claims struct {
	UserID    int64  `json:"uid"`
	Role      string `json:"role"`
	TokenType string `json:"typ"`
	jwt.RegisteredClaims
}

type TokenPair struct {
	AccessToken      string    `json:"access_token"`
	RefreshToken     string    `json:"refresh_token"`
	TokenType        string    `json:"token_type"`
	ExpiresInSeconds int64     `json:"expires_in_seconds"`
	AccessExpiresAt  time.Time `json:"access_expires_at"`
}

type TokenStore interface {
	SaveRefreshToken(ctx context.Context, jti string, userID int64, ttl time.Duration) error
	ConsumeRefreshToken(ctx context.Context, jti string) (int64, bool, error)
	BlacklistAccessToken(ctx context.Context, jti string, ttl time.Duration) error
	IsAccessBlacklisted(ctx context.Context, jti string) (bool, error)
}

type Manager struct {
	secret     []byte
	issuer     string
	accessTTL  time.Duration
	refreshTTL time.Duration
	store      TokenStore
	now        func() time.Time
}

func NewManager(secret string, accessTTL, refreshTTL time.Duration, store TokenStore) (*Manager, error) {
	if len(secret) < 32 {
		return nil, fmt.Errorf("jwt secret must be at least 32 bytes")
	}
	if store == nil {
		return nil, fmt.Errorf("token store cannot be nil")
	}
	return &Manager{
		secret:     []byte(secret),
		issuer:     "flashflow-v2",
		accessTTL:  accessTTL,
		refreshTTL: refreshTTL,
		store:      store,
		now:        time.Now,
	}, nil
}

func (m *Manager) IssuePair(ctx context.Context, userID int64, role string) (TokenPair, error) {
	now := m.now()
	accessExp := now.Add(m.accessTTL)
	refreshExp := now.Add(m.refreshTTL)

	accessJTI := uuid.NewString()
	refreshJTI := uuid.NewString()

	accessToken, err := m.signToken(Claims{
		UserID:    userID,
		Role:      role,
		TokenType: TokenTypeAccess,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        accessJTI,
			Subject:   fmt.Sprintf("%d", userID),
			Issuer:    m.issuer,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(accessExp),
		},
	})
	if err != nil {
		return TokenPair{}, err
	}

	refreshToken, err := m.signToken(Claims{
		UserID:    userID,
		Role:      role,
		TokenType: TokenTypeRefresh,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        refreshJTI,
			Subject:   fmt.Sprintf("%d", userID),
			Issuer:    m.issuer,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(refreshExp),
		},
	})
	if err != nil {
		return TokenPair{}, err
	}

	if err := m.store.SaveRefreshToken(ctx, refreshJTI, userID, m.refreshTTL); err != nil {
		return TokenPair{}, fmt.Errorf("save refresh token whitelist: %w", err)
	}

	return TokenPair{
		AccessToken:      accessToken,
		RefreshToken:     refreshToken,
		TokenType:        "Bearer",
		ExpiresInSeconds: int64(m.accessTTL.Seconds()),
		AccessExpiresAt:  accessExp,
	}, nil
}

func (m *Manager) VerifyAccess(ctx context.Context, rawToken string) (*Claims, error) {
	claims, err := m.parseAndValidate(rawToken)
	if err != nil {
		return nil, err
	}
	if claims.TokenType != TokenTypeAccess {
		return nil, fmt.Errorf("%w: token type mismatch", domain.ErrTokenInvalid)
	}
	if claims.ID == "" {
		return nil, fmt.Errorf("%w: missing jti", domain.ErrTokenInvalid)
	}

	blacklisted, err := m.store.IsAccessBlacklisted(ctx, claims.ID)
	if err != nil {
		return nil, fmt.Errorf("check access token blacklist: %w", err)
	}
	if blacklisted {
		return nil, domain.ErrTokenRevoked
	}
	return claims, nil
}

func (m *Manager) RotateRefresh(ctx context.Context, rawRefreshToken string) (TokenPair, *Claims, error) {
	claims, err := m.parseAndValidate(rawRefreshToken)
	if err != nil {
		return TokenPair{}, nil, err
	}
	if claims.TokenType != TokenTypeRefresh {
		return TokenPair{}, nil, fmt.Errorf("%w: refresh token required", domain.ErrTokenInvalid)
	}
	if claims.ID == "" {
		return TokenPair{}, nil, fmt.Errorf("%w: missing jti", domain.ErrTokenInvalid)
	}

	storedUID, ok, err := m.store.ConsumeRefreshToken(ctx, claims.ID)
	if err != nil {
		return TokenPair{}, nil, fmt.Errorf("consume refresh token: %w", err)
	}
	if !ok || storedUID != claims.UserID {
		return TokenPair{}, nil, domain.ErrRefreshReused
	}

	pair, err := m.IssuePair(ctx, claims.UserID, claims.Role)
	if err != nil {
		return TokenPair{}, nil, err
	}
	return pair, claims, nil
}

func (m *Manager) Logout(ctx context.Context, accessClaims *Claims, rawRefreshToken string) error {
	if accessClaims != nil && accessClaims.ID != "" && accessClaims.ExpiresAt != nil {
		remaining := accessClaims.ExpiresAt.Time.Sub(m.now())
		if remaining > 0 {
			if err := m.store.BlacklistAccessToken(ctx, accessClaims.ID, remaining); err != nil {
				return fmt.Errorf("blacklist access token: %w", err)
			}
		}
	}

	if rawRefreshToken != "" {
		refreshClaims, err := m.parseAndValidate(rawRefreshToken)
		if err == nil && refreshClaims.TokenType == TokenTypeRefresh && refreshClaims.ID != "" {
			_, _, _ = m.store.ConsumeRefreshToken(ctx, refreshClaims.ID)
		}
	}
	return nil
}

func (m *Manager) signToken(claims Claims) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(m.secret)
	if err != nil {
		return "", fmt.Errorf("sign jwt: %w", err)
	}
	return signed, nil
}

func (m *Manager) parseAndValidate(rawToken string) (*Claims, error) {
	claims := &Claims{}
	parsed, err := jwt.ParseWithClaims(
		rawToken,
		claims,
		func(t *jwt.Token) (any, error) {
			return m.secret, nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
		jwt.WithIssuer(m.issuer),
		jwt.WithTimeFunc(m.now),
	)
	if err != nil || !parsed.Valid {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return nil, fmt.Errorf("%w: expired", domain.ErrTokenInvalid)
		}
		return nil, domain.ErrTokenInvalid
	}
	return claims, nil
}
