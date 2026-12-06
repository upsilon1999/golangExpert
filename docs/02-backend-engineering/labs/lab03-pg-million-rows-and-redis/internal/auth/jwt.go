package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"example.com/lab03-pg-million-rows-and-redis/internal/cache"
)

var (
	ErrInvalidToken      = errors.New("invalid token")
	ErrUnsupportedAlg    = errors.New("unsupported jwt signing algorithm")
	ErrInvalidSignature  = errors.New("invalid jwt signature")
	ErrTokenExpired      = errors.New("token expired")
	ErrWrongTokenType    = errors.New("wrong token type")
	ErrTokenRevoked      = errors.New("token revoked")
	ErrRefreshReused     = errors.New("refresh token reused or already rotated")
	ErrSigningKeyTooWeak = errors.New("signing key must be at least 32 bytes")
)

const (
	TokenTypeAccess  = "access"
	TokenTypeRefresh = "refresh"
)

// Header 对应 JWT 第一段（Base64URL 编码的明文 JSON，绝不是加密！）。
type Header struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

// Claims 对应 JWT 第二段 Payload（明文可见，严禁放密码/手机号/银行卡号等敏感信息！）。
type Claims struct {
	Sub  string `json:"sub"`  // Subject：用户唯一 ID
	Role string `json:"role"` // 角色（用于 RBAC 权限校验，如 "user" / "admin"）
	Typ  string `json:"typ"`  // 严格区分 "access" 与 "refresh"，防拿 Refresh Token 直接调业务接口
	JTI  string `json:"jti"`  // JWT ID：全局唯一令牌编号，支撑主动吊销与轮转重放检测
	IAT  int64  `json:"iat"`  // Issued At（Unix 秒）
	EXP  int64  `json:"exp"`  // Expiration Time（Unix 秒）
}

// TokenPair 表示登录后颁发的一对“短命 Access + 长命 Refresh”双令牌。
type TokenPair struct {
	AccessToken  string
	RefreshToken string
	AccessJTI    string
	RefreshJTI   string
}

// TokenManager 负责双 Token 签发、验签、Refresh 轮转与 Redis 黑名单吊销。
type TokenManager struct {
	secret     []byte
	kv         cache.KVStore
	keyPrefix  string
	accessTTL  time.Duration
	refreshTTL time.Duration
	now        func() time.Time
}

// NewTokenManager 创建 JWT 令牌管理器。
// 强制校验密钥长度 >= 32 字节（256-bit），防止弱密钥被离线字典秒破。
func NewTokenManager(secret []byte, kv cache.KVStore, keyPrefix string) (*TokenManager, error) {
	if len(secret) < 32 {
		return nil, ErrSigningKeyTooWeak
	}
	if keyPrefix == "" {
		keyPrefix = "lab03:auth"
	}
	secretCopy := make([]byte, len(secret))
	copy(secretCopy, secret)
	return &TokenManager{
		secret:     secretCopy,
		kv:         kv,
		keyPrefix:  keyPrefix,
		accessTTL:  15 * time.Minute,
		refreshTTL: 7 * 24 * time.Hour,
		now:        time.Now,
	}, nil
}

// WithTTLs 允许在测试或业务中自定义 Access / Refresh 有效期。
func (m *TokenManager) WithTTLs(accessTTL, refreshTTL time.Duration) *TokenManager {
	m.accessTTL = accessTTL
	m.refreshTTL = refreshTTL
	return m
}

// WithClock 注入可控时钟，便于测试过期边界（拒绝 time.Sleep 赌时序）。
func (m *TokenManager) WithClock(fn func() time.Time) *TokenManager {
	m.now = fn
	return m
}

func (m *TokenManager) blacklistKey(jti string) string {
	return fmt.Sprintf("%s:blacklist:%s", m.keyPrefix, jti)
}

func (m *TokenManager) refreshKey(jti string) string {
	return fmt.Sprintf("%s:refresh:%s", m.keyPrefix, jti)
}

// IssueTokenPair 签发 Access + Refresh 双 Token，并把 Refresh JTI 登记到 Redis 白名单。
func (m *TokenManager) IssueTokenPair(ctx context.Context, userID, role string) (TokenPair, error) {
	now := m.now().UTC()
	accessJTI, err := newRandomJTI()
	if err != nil {
		return TokenPair{}, err
	}
	refreshJTI, err := newRandomJTI()
	if err != nil {
		return TokenPair{}, err
	}

	accessToken, err := m.sign(Claims{
		Sub:  userID,
		Role: role,
		Typ:  TokenTypeAccess,
		JTI:  accessJTI,
		IAT:  now.Unix(),
		EXP:  now.Add(m.accessTTL).Unix(),
	})
	if err != nil {
		return TokenPair{}, err
	}

	refreshToken, err := m.sign(Claims{
		Sub:  userID,
		Role: role,
		Typ:  TokenTypeRefresh,
		JTI:  refreshJTI,
		IAT:  now.Unix(),
		EXP:  now.Add(m.refreshTTL).Unix(),
	})
	if err != nil {
		return TokenPair{}, err
	}

	// 将合法 Refresh Token 的 JTI 写入 Redis 白名单，支持“一次性轮转”和“踢人下线”。
	if err := m.kv.Set(ctx, m.refreshKey(refreshJTI), userID, m.refreshTTL); err != nil {
		return TokenPair{}, fmt.Errorf("store refresh token state: %w", err)
	}

	return TokenPair{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		AccessJTI:    accessJTI,
		RefreshJTI:   refreshJTI,
	}, nil
}

// VerifyAccessToken 校验 Access Token：
//  1. 严格检查 Header.alg == "HS256"（拦截著名的 alg:none 绕过攻击）；
//  2. 使用 hmac.Equal 常量时间比对签名（防时序侧信道攻击）；
//  3. 检查 typ == "access" 与未过期；
//  4. 检查 Redis 吊销黑名单（支持改密/登出/封号后立即失效）。
func (m *TokenManager) VerifyAccessToken(ctx context.Context, token string) (Claims, error) {
	claims, err := m.parseAndVerify(token, TokenTypeAccess)
	if err != nil {
		return Claims{}, err
	}
	// 查询 Redis 黑名单：命中即拒绝！
	if _, err := m.kv.Get(ctx, m.blacklistKey(claims.JTI)); err == nil {
		return Claims{}, ErrTokenRevoked
	} else if !errors.Is(err, cache.ErrCacheMiss) {
		return Claims{}, fmt.Errorf("check token blacklist: %w", err)
	}
	return claims, nil
}

// RevokeAccessToken 主动吊销一个尚未过期的 Access Token（用于用户登出或封禁账号）。
// 关键优化：黑名单 Key 的 TTL 只设为“令牌剩余有效期”，过期后自动释放 Redis 内存！
func (m *TokenManager) RevokeAccessToken(ctx context.Context, token string) error {
	claims, err := m.parseAndVerify(token, TokenTypeAccess)
	if err != nil {
		return err
	}
	remaining := time.Until(time.Unix(claims.EXP, 0))
	if m.now != nil {
		remaining = time.Unix(claims.EXP, 0).Sub(m.now())
	}
	if remaining <= 0 {
		return nil
	}
	return m.kv.Set(ctx, m.blacklistKey(claims.JTI), "1", remaining)
}

// RotateRefreshToken 使用 Refresh Token 换发新的一对双 Token，并立即销毁旧 Refresh Token（Rotation）。
// 如果黑客盗用了一个已经被用户刷新过的旧 Refresh Token，白名单查不到会直接触发 ErrRefreshReused 告警！
func (m *TokenManager) RotateRefreshToken(ctx context.Context, refreshToken string) (TokenPair, error) {
	claims, err := m.parseAndVerify(refreshToken, TokenTypeRefresh)
	if err != nil {
		return TokenPair{}, err
	}
	storedUser, err := m.kv.Get(ctx, m.refreshKey(claims.JTI))
	if errors.Is(err, cache.ErrCacheMiss) {
		return TokenPair{}, ErrRefreshReused
	}
	if err != nil {
		return TokenPair{}, fmt.Errorf("check refresh whitelist: %w", err)
	}
	if storedUser != claims.Sub {
		return TokenPair{}, ErrInvalidToken
	}

	// 删除旧 Refresh JTI（消费掉一次性凭证）
	if err := m.kv.Del(ctx, m.refreshKey(claims.JTI)); err != nil {
		return TokenPair{}, fmt.Errorf("delete old refresh jti: %w", err)
	}

	return m.IssueTokenPair(ctx, claims.Sub, claims.Role)
}

func (m *TokenManager) sign(claims Claims) (string, error) {
	headerJSON, err := json.Marshal(Header{Alg: "HS256", Typ: "JWT"})
	if err != nil {
		return "", err
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	encHeader := base64.RawURLEncoding.EncodeToString(headerJSON)
	encPayload := base64.RawURLEncoding.EncodeToString(claimsJSON)
	signingInput := encHeader + "." + encPayload

	sig := m.computeHMAC(signingInput)
	encSig := base64.RawURLEncoding.EncodeToString(sig)
	return signingInput + "." + encSig, nil
}

func (m *TokenManager) parseAndVerify(token string, expectedTyp string) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, ErrInvalidToken
	}

	// Step 1: 解析 Header 并强制算法白名单（严禁信任 Token 自己声称的 alg: none！）
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Claims{}, ErrInvalidToken
	}
	var hdr Header
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return Claims{}, ErrInvalidToken
	}
	if hdr.Alg != "HS256" {
		return Claims{}, fmt.Errorf("%w: got %q", ErrUnsupportedAlg, hdr.Alg)
	}

	// Step 2: 常量时间验证签名
	gotSig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Claims{}, ErrInvalidSignature
	}
	expectedSig := m.computeHMAC(parts[0] + "." + parts[1])
	if !hmac.Equal(gotSig, expectedSig) {
		return Claims{}, ErrInvalidSignature
	}

	// Step 3: 解析 Payload 并校验类型与有效期
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Claims{}, ErrInvalidToken
	}
	var claims Claims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return Claims{}, ErrInvalidToken
	}
	if claims.Typ != expectedTyp {
		return Claims{}, fmt.Errorf("%w: expected %q, got %q", ErrWrongTokenType, expectedTyp, claims.Typ)
	}
	if claims.Sub == "" || claims.JTI == "" {
		return Claims{}, ErrInvalidToken
	}
	if m.now().UTC().Unix() >= claims.EXP {
		return Claims{}, ErrTokenExpired
	}
	return claims, nil
}

func (m *TokenManager) computeHMAC(signingInput string) []byte {
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(signingInput))
	return mac.Sum(nil)
}

func newRandomJTI() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate jti: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
