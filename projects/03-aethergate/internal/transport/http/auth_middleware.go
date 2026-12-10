package httptransport

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golangExpert/aethergate/internal/domain"
)

const ctxKeyAuthIdentity = "aethergate.auth_identity"

// APIKeyAuth 校验客户端携带的 API Key（Bearer 或 X-API-Key），
// 计算 SHA-256 哈希后查询仓储，绝不在日志或响应中打印明文 Secret。
func APIKeyAuth(repo domain.TenantRepository) gin.HandlerFunc {
	return func(c *gin.Context) {
		rawKey := extractBearerOrHeader(c.Request, "X-API-Key")
		if rawKey == "" {
			abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing API key (use Authorization: Bearer <key>)")
			return
		}

		hash := domain.HashAPIKey(rawKey)
		identity, err := repo.AuthenticateKey(c.Request.Context(), hash)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "invalid API key")
				return
			}
			abortOpenAIError(c, http.StatusInternalServerError, "server_error", "authentication backend error")
			return
		}

		if !identity.APIKey.IsActive {
			abortOpenAIError(c, http.StatusForbidden, "permission_error", "API key has been disabled")
			return
		}
		if !identity.Tenant.IsActive {
			abortOpenAIError(c, http.StatusForbidden, "permission_error", "tenant account is disabled")
			return
		}
		if identity.APIKey.ExpiresAt != nil && time.Now().After(*identity.APIKey.ExpiresAt) {
			abortOpenAIError(c, http.StatusForbidden, "permission_error", "API key has expired")
			return
		}

		c.Set(ctxKeyAuthIdentity, identity)
		c.Next()
	}
}

// AdminKeyAuth 保护控制面管理接口（使用常量时间比较防止时序侧信道攻击）。
func AdminKeyAuth(expectedAdminKey string) gin.HandlerFunc {
	expectedBytes := []byte(expectedAdminKey)
	return func(c *gin.Context) {
		provided := extractBearerOrHeader(c.Request, "X-Admin-Key")
		if provided == "" || subtle.ConstantTimeCompare([]byte(provided), expectedBytes) != 1 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": gin.H{
					"message": "invalid or missing admin key (pass X-Admin-Key header)",
					"type":    "admin_authentication_error",
				},
			})
			return
		}
		c.Next()
	}
}

func mustAuthIdentity(c *gin.Context) (domain.AuthIdentity, bool) {
	v, ok := c.Get(ctxKeyAuthIdentity)
	if !ok {
		return domain.AuthIdentity{}, false
	}
	id, ok := v.(domain.AuthIdentity)
	return id, ok
}

func extractBearerOrHeader(r *http.Request, altHeader string) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if altHeader != "" {
		if v := strings.TrimSpace(r.Header.Get(altHeader)); v != "" {
			return v
		}
	}
	return ""
}

func abortOpenAIError(c *gin.Context, status int, errType, msg string) {
	c.AbortWithStatusJSON(status, gin.H{
		"error": gin.H{
			"message": msg,
			"type":    errType,
			"code":    status,
		},
	})
}
