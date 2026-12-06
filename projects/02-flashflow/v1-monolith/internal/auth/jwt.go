package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"example.com/flashflow-v1/internal/domain"
)

const (
	TokenTypeAccess  = "access"
	TokenTypeRefresh = "refresh"
)

// Claims 定义 FlashFlow 的 JWT 载荷。
// 安全红线：JWT 的 Payload 仅做 Base64URL 编码（明文可见），绝对禁止塞入密码、手机号等敏感信息！
type Claims struct {
	UserID    int64  `json:"uid"`
	Role      string `json:"role"`
	TokenType string `json:"typ"`
	jwt.RegisteredClaims
}

// TokenPair 返回给客户端的双 Token 组合。
type TokenPair struct {
	AccessToken      string    `json:"access_token"`
	RefreshToken     string    `json:"refresh_token"`
	TokenType        string    `json:"token_type"`
	ExpiresInSeconds int64     `json:"expires_in_seconds"`
	AccessExpiresAt  time.Time `json:"access_expires_at"`
}

// TokenStore 抽象 Redis 侧的令牌状态存储，方便单元测试用内存实现无缝替换。
type TokenStore interface {
	SaveRefreshToken(ctx context.Context, jti string, userID int64, ttl time.Duration) error
	ConsumeRefreshToken(ctx context.Context, jti string) (int64, bool, error)
	BlacklistAccessToken(ctx context.Context, jti string, ttl time.Duration) error
	IsAccessBlacklisted(ctx context.Context, jti string) (bool, error)
}

// Manager 负责双 Token 签发、严格验签、一次性轮转（Rotation）与黑名单吊销。
type Manager struct {
	secret     []byte
	issuer     string
	accessTTL  time.Duration
	refreshTTL time.Duration
	store      TokenStore
	now        func() time.Time
}

// NewManager 构造 JWT 管理器，强制要求 HS256 密钥至少 32 字节（256-bit）。
func NewManager(secret string, accessTTL, refreshTTL time.Duration, store TokenStore) (*Manager, error) {
	if len(secret) < 32 {
		return nil, fmt.Errorf("jwt secret must be at least 32 bytes")
	}
	if store == nil {
		return nil, fmt.Errorf("token store cannot be nil")
	}
	return &Manager{
		secret:     []byte(secret),
		issuer:     "flashflow-v1",
		accessTTL:  accessTTL,
		refreshTTL: refreshTTL,
		store:      store,
		now:        time.Now,
	}, nil
}

// IssuePair 登录或注册成功后颁发全新的 Access + Refresh 双 Token，并将 Refresh jti 登记到白名单。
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

// VerifyAccess 校验业务接口携带的 Access Token：
// 1. 强制算法白名单 HS256（阻断 alg:none 与 RS256->HS256 算法混淆）；
// 2. 强制要求 exp 存在且未过期；
// 3. 强制 typ == "access"（防止拿 Refresh Token 调业务接口）；
// 4. 校验未进入 Redis 即时登出/封禁黑名单。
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

// RotateRefresh 执行一次性 Refresh Token 轮转：
// 校验签名与 typ=="refresh" 后，原子消费旧 jti；若旧 jti 已不存在，说明已被用过或被盗用重放！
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

// Logout 将当前 Access Token 写入 Redis 黑名单（TTL 精确设为剩余有效期），若同时传入 Refresh Token 也一并销毁。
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
		// 安全铁律：显式锁定仅允许 HS256，防止 alg:none 与非对称/对称混淆攻击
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
