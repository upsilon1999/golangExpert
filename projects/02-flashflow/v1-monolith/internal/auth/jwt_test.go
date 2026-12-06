package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"example.com/flashflow-v1/internal/domain"
)

const testSecret = "flashflow-test-secret-must-be-at-least-32-bytes!"

func TestBcryptPasswordHashAndVerify(t *testing.T) {
	hash1, err := HashPassword("Architect#2026")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	hash2, err := HashPassword("Architect#2026")
	if err != nil {
		t.Fatalf("HashPassword second call failed: %v", err)
	}
	if hash1 == hash2 {
		t.Fatalf("expected different salted hashes for identical password")
	}
	if !VerifyPassword(hash1, "Architect#2026") {
		t.Fatalf("expected valid password to verify")
	}
	if VerifyPassword(hash1, "WrongPassword#2026") {
		t.Fatalf("expected wrong password to fail verification")
	}

	// 验证过短密码与超过 bcrypt 72 字节截断上限的密码均被显式拒绝
	if _, err := HashPassword("short"); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for short password, got %v", err)
	}
	if _, err := HashPassword(strings.Repeat("a", 73)); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for >72 byte password, got %v", err)
	}
}

func TestJWTIssueVerifyRotateAndLogout(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryTokenStore()
	mgr, err := NewManager(testSecret, 15*time.Minute, 24*time.Hour, store)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	pair, err := mgr.IssuePair(ctx, 42, domain.RoleUser)
	if err != nil {
		t.Fatalf("IssuePair failed: %v", err)
	}

	// 1. 正常 Access Token 验签通过
	claims, err := mgr.VerifyAccess(ctx, pair.AccessToken)
	if err != nil {
		t.Fatalf("VerifyAccess failed: %v", err)
	}
	if claims.UserID != 42 || claims.Role != domain.RoleUser {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	// 2. 禁止拿 Refresh Token 调业务接口
	if _, err := mgr.VerifyAccess(ctx, pair.RefreshToken); !errors.Is(err, domain.ErrTokenInvalid) {
		t.Fatalf("expected ErrTokenInvalid when using refresh token as access token, got %v", err)
	}

	// 3. 拦截经典 alg:none 绕过攻击
	algNoneHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	forgedPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"uid":1,"role":"admin","typ":"access","iss":"flashflow-v1","exp":4102444800}`))
	algNoneToken := algNoneHeader + "." + forgedPayload + "."
	if _, err := mgr.VerifyAccess(ctx, algNoneToken); !errors.Is(err, domain.ErrTokenInvalid) {
		t.Fatalf("expected alg:none token to be rejected, got %v", err)
	}

	// 4. Refresh Token 一次性轮转：首次成功，二次重放立刻报 ErrRefreshReused
	pair2, _, err := mgr.RotateRefresh(ctx, pair.RefreshToken)
	if err != nil {
		t.Fatalf("first RotateRefresh failed: %v", err)
	}
	if pair2.AccessToken == pair.AccessToken || pair2.RefreshToken == pair.RefreshToken {
		t.Fatalf("expected rotated tokens to be freshly generated")
	}
	if _, _, err := mgr.RotateRefresh(ctx, pair.RefreshToken); !errors.Is(err, domain.ErrRefreshReused) {
		t.Fatalf("expected ErrRefreshReused on replay of consumed refresh token, got %v", err)
	}

	// 5. 主动登出后，原 Access Token 即使未过期也立刻被黑名单拦截
	claims2, err := mgr.VerifyAccess(ctx, pair2.AccessToken)
	if err != nil {
		t.Fatalf("VerifyAccess pair2 failed: %v", err)
	}
	if err := mgr.Logout(ctx, claims2, pair2.RefreshToken); err != nil {
		t.Fatalf("Logout failed: %v", err)
	}
	if _, err := mgr.VerifyAccess(ctx, pair2.AccessToken); !errors.Is(err, domain.ErrTokenRevoked) {
		t.Fatalf("expected ErrTokenRevoked after logout, got %v", err)
	}
	if _, _, err := mgr.RotateRefresh(ctx, pair2.RefreshToken); !errors.Is(err, domain.ErrRefreshReused) {
		t.Fatalf("expected refresh token to be invalidated on logout, got %v", err)
	}
}
