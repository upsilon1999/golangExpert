package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"

	"example.com/flashflow-v1/internal/auth"
	"example.com/flashflow-v1/internal/domain"
	"example.com/flashflow-v1/internal/service"
)

// AuthUseCase 由 HTTP Handler 定义的最小认证用例接口，便于 router_test 零 DB 隔离测试。
type AuthUseCase interface {
	Register(ctx context.Context, email, username, password string) (service.AuthResult, error)
	Login(ctx context.Context, email, password string) (service.AuthResult, error)
	Refresh(ctx context.Context, rawRefreshToken string) (auth.TokenPair, error)
	Logout(ctx context.Context, claims *auth.Claims, rawRefreshToken string) error
	GetProfile(ctx context.Context, userID int64) (domain.User, error)
}

type AuthHandler struct {
	svc AuthUseCase
}

func NewAuthHandler(svc AuthUseCase) *AuthHandler {
	return &AuthHandler{svc: svc}
}

type registerRequest struct {
	Email    string `json:"email" binding:"required,email"`
	Username string `json:"username" binding:"required,min=2,max=64"`
	Password string `json:"password" binding:"required,min=8,max=72"`
}

func (h *AuthHandler) Register(c *gin.Context) {
	var req registerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		handleDomainError(c, domain.ErrInvalidInput)
		return
	}
	res, err := h.svc.Register(c.Request.Context(), req.Email, req.Username, req.Password)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondCreated(c, res)
}

type loginRequest struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required,min=1,max=72"`
}

func (h *AuthHandler) Login(c *gin.Context) {
	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		handleDomainError(c, domain.ErrInvalidInput)
		return
	}
	res, err := h.svc.Login(c.Request.Context(), req.Email, req.Password)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, res)
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token" binding:"required"`
}

func (h *AuthHandler) Refresh(c *gin.Context) {
	var req refreshRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		handleDomainError(c, domain.ErrInvalidInput)
		return
	}
	pair, err := h.svc.Refresh(c.Request.Context(), req.RefreshToken)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, pair)
}

type logoutRequest struct {
	RefreshToken string `json:"refresh_token"`
}

func (h *AuthHandler) Logout(c *gin.Context) {
	claims, ok := currentClaims(c)
	if !ok {
		handleDomainError(c, domain.ErrUnauthorized)
		return
	}
	var req logoutRequest
	// Logout 允许空请求体（仅吊销当前 Access Token）
	_ = c.ShouldBindJSON(&req)

	if err := h.svc.Logout(c.Request.Context(), claims, req.RefreshToken); err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, gin.H{"revoked": true})
}

func (h *AuthHandler) Me(c *gin.Context) {
	claims, ok := currentClaims(c)
	if !ok {
		handleDomainError(c, domain.ErrUnauthorized)
		return
	}
	user, err := h.svc.GetProfile(c.Request.Context(), claims.UserID)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, user)
}
