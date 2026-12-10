package httpapi

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"example.com/flashflow-v2/internal/auth"
	"example.com/flashflow-v2/internal/domain"
	"example.com/flashflow-v2/internal/service"
)

type AuthUseCase interface {
	Register(ctx context.Context, email, username, password string) (service.AuthResult, error)
	Login(ctx context.Context, email, password string) (service.AuthResult, error)
	Refresh(ctx context.Context, rawRefreshToken string) (auth.TokenPair, error)
	Logout(ctx context.Context, claims *auth.Claims, rawRefreshToken string) error
	GetProfile(ctx context.Context, userID int64) (domain.User, error)
}

type AuthHandler struct {
	uc AuthUseCase
}

func NewAuthHandler(uc AuthUseCase) *AuthHandler {
	return &AuthHandler{uc: uc}
}

func (h *AuthHandler) Register(c *gin.Context) {
	var req struct {
		Email    string `json:"email" binding:"required,email"`
		Username string `json:"username" binding:"required,min=2,max=64"`
		Password string `json:"password" binding:"required,min=8,max=72"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error())
		return
	}
	res, err := h.uc.Register(c.Request.Context(), req.Email, req.Username, req.Password)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondCreated(c, res)
}

func (h *AuthHandler) Login(c *gin.Context) {
	var req struct {
		Email    string `json:"email" binding:"required,email"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error())
		return
	}
	res, err := h.uc.Login(c.Request.Context(), req.Email, req.Password)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, res)
}

func (h *AuthHandler) Refresh(c *gin.Context) {
	var req struct {
		RefreshToken string `json:"refresh_token" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error())
		return
	}
	pair, err := h.uc.Refresh(c.Request.Context(), req.RefreshToken)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, gin.H{"tokens": pair})
}

func (h *AuthHandler) Logout(c *gin.Context) {
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = c.ShouldBindJSON(&req)
	if err := h.uc.Logout(c.Request.Context(), getAuthClaims(c), req.RefreshToken); err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, gin.H{"logged_out": true})
}

func (h *AuthHandler) Me(c *gin.Context) {
	claims := getAuthClaims(c)
	user, err := h.uc.GetProfile(c.Request.Context(), claims.UserID)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, user)
}
