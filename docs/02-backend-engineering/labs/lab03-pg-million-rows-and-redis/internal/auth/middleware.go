package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// 使用未导出的自定义类型作为 context.WithValue 的 Key，彻底杜绝跨包 Key 碰撞（Stage 1 并发红线）。
type claimsContextKey struct{}

// ClaimsFromContext 从请求 Context 中安全提取当前已认证用户身份。
func ClaimsFromContext(ctx context.Context) (Claims, bool) {
	c, ok := ctx.Value(claimsContextKey{}).(Claims)
	return c, ok
}

// AuthMiddleware 认证中间件（Authentication：你是谁？）：
// 提取 Authorization: Bearer <token>，验签并检查吊销黑名单；失败返回 401 Unauthorized。
func AuthMiddleware(mgr *TokenManager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			if !strings.HasPrefix(authHeader, "Bearer ") {
				writeJSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "missing or malformed bearer token")
				return
			}
			rawToken := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
			claims, err := mgr.VerifyAccessToken(r.Context(), rawToken)
			if err != nil {
				// 安全红线：对外不暴露过细的底层签名/密钥错误细节，只返回统一认证失败提示。
				writeJSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "invalid, expired, or revoked access token")
				return
			}
			ctx := context.WithValue(r.Context(), claimsContextKey{}, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireRoles 授权中间件（Authorization / RBAC：你能干什么？）：
// 仅放行角色在 allowedRoles 白名单内的请求；角色不匹配返回 403 Forbidden（注意区别于 401）。
func RequireRoles(allowedRoles ...string) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(allowedRoles))
	for _, r := range allowedRoles {
		allowed[r] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims, ok := ClaimsFromContext(r.Context())
			if !ok {
				writeJSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
				return
			}
			if _, pass := allowed[claims.Role]; !pass {
				writeJSONError(w, http.StatusForbidden, "FORBIDDEN", "insufficient role permissions")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func writeJSONError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"code":    code,
		"message": msg,
	})
}
