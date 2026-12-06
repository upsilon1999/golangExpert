package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"example.com/lab03-pg-million-rows-and-redis/internal/cache"
)

func TestBcryptPasswordHashAndVerify(t *testing.T) {
	t.Parallel()

	// 测试中用 cost=4 提速，生产默认使用 bcrypt.DefaultCost (10)
	hash1, err := HashPassword("S3cur3!GoPass", 4)
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	hash2, err := HashPassword("S3cur3!GoPass", 4)
	if err != nil {
		t.Fatalf("HashPassword 2 failed: %v", err)
	}
	if hash1 == hash2 {
		t.Fatal("expected different bcrypt hashes due to random salt")
	}
	if !VerifyPassword(hash1, "S3cur3!GoPass") {
		t.Fatal("expected VerifyPassword to succeed")
	}
	if VerifyPassword(hash1, "WrongPassword") {
		t.Fatal("expected VerifyPassword to fail on wrong password")
	}
	if _, err := HashPassword("short", 4); err == nil {
		t.Fatal("expected error for short password")
	}
}

func TestJWTDualTokenSecurityAndRevocation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	kv := cache.NewMemoryKVStore()
	secret := []byte("0123456789abcdef0123456789abcdef-super-secret")

	mgr, err := NewTokenManager(secret, kv, "test:auth")
	if err != nil {
		t.Fatalf("NewTokenManager failed: %v", err)
	}
	mgr.WithTTLs(15*time.Minute, 7*24*time.Hour).WithClock(func() time.Time { return now })

	// 1. 正常签发与验签
	pair, err := mgr.IssueTokenPair(ctx, "user-42", "admin")
	if err != nil {
		t.Fatalf("IssueTokenPair failed: %v", err)
	}
	claims, err := mgr.VerifyAccessToken(ctx, pair.AccessToken)
	if err != nil || claims.Sub != "user-42" || claims.Role != "admin" {
		t.Fatalf("VerifyAccessToken failed: claims=%+v err=%v", claims, err)
	}

	// 2. 拦截拿 Refresh Token 冒充 Access Token 调接口
	if _, err := mgr.VerifyAccessToken(ctx, pair.RefreshToken); !errors.Is(err, ErrWrongTokenType) {
		t.Fatalf("expected ErrWrongTokenType when using refresh token as access token, got %v", err)
	}

	// 3. 拦截经典 alg:none 绕过攻击！
	noneHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	parts := strings.Split(pair.AccessToken, ".")
	forgedNoneToken := noneHeader + "." + parts[1] + "."
	if _, err := mgr.VerifyAccessToken(ctx, forgedNoneToken); !errors.Is(err, ErrUnsupportedAlg) {
		t.Fatalf("expected ErrUnsupportedAlg for alg:none attack, got %v", err)
	}

	// 4. 拦截篡改 Payload（将普通 user 改为 admin）
	tamperedPayload, _ := json.Marshal(Claims{
		Sub:  "user-42",
		Role: "superadmin",
		Typ:  TokenTypeAccess,
		JTI:  claims.JTI,
		IAT:  claims.IAT,
		EXP:  claims.EXP,
	})
	tamperedToken := parts[0] + "." + base64.RawURLEncoding.EncodeToString(tamperedPayload) + "." + parts[2]
	if _, err := mgr.VerifyAccessToken(ctx, tamperedToken); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature on tampered payload, got %v", err)
	}

	// 5. Refresh Token 轮转 + 重放盗用检测
	pair2, err := mgr.RotateRefreshToken(ctx, pair.RefreshToken)
	if err != nil || pair2.AccessToken == "" || pair2.RefreshJTI == pair.RefreshJTI {
		t.Fatalf("RotateRefreshToken failed: pair2=%+v err=%v", pair2, err)
	}
	if _, err := mgr.RotateRefreshToken(ctx, pair.RefreshToken); !errors.Is(err, ErrRefreshReused) {
		t.Fatalf("expected ErrRefreshReused on replay of old refresh token, got %v", err)
	}

	// 6. 主动吊销 Access Token（登出/封号立刻生效，不等 15 分钟过期）
	if err := mgr.RevokeAccessToken(ctx, pair2.AccessToken); err != nil {
		t.Fatalf("RevokeAccessToken failed: %v", err)
	}
	if _, err := mgr.VerifyAccessToken(ctx, pair2.AccessToken); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("expected ErrTokenRevoked after revocation, got %v", err)
	}

	// 7. 时钟推进至 16 分钟后验证过期拦截
	now = now.Add(16 * time.Minute)
	if _, err := mgr.VerifyAccessToken(ctx, pair.AccessToken); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("expected ErrTokenExpired after 16m, got %v", err)
	}
}

func TestRBACMiddleware(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	kv := cache.NewMemoryKVStore()
	mgr, err := NewTokenManager([]byte("0123456789abcdef0123456789abcdef-rbac-key"), kv, "test:rbac")
	if err != nil {
		t.Fatalf("NewTokenManager failed: %v", err)
	}

	userPair, _ := mgr.IssueTokenPair(ctx, "u-100", "user")
	adminPair, _ := mgr.IssueTokenPair(ctx, "u-1", "admin")

	adminHandler := AuthMiddleware(mgr)(RequireRoles("admin")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := ClaimsFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("welcome " + c.Sub))
	})))

	tests := []struct {
		name       string
		authHeader string
		wantStatus int
	}{
		{"missing header -> 401", "", http.StatusUnauthorized},
		{"garbage token -> 401", "Bearer bad.token.here", http.StatusUnauthorized},
		{"normal user accessing admin api -> 403", "Bearer " + userPair.AccessToken, http.StatusForbidden},
		{"admin accessing admin api -> 200", "Bearer " + adminPair.AccessToken, http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/users/99", nil)
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}
			rec := httptest.NewRecorder()
			adminHandler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("got HTTP %d, want %d (body=%s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
		})
	}
}
