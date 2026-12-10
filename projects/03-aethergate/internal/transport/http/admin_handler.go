package httptransport

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/gateway"
)

type AdminHandler struct {
	tenantRepo domain.TenantRepository
	usageRepo  domain.UsageRepository
	router     *gateway.WeightedRouter
}

func NewAdminHandler(tenantRepo domain.TenantRepository, usageRepo domain.UsageRepository, router *gateway.WeightedRouter) *AdminHandler {
	return &AdminHandler{
		tenantRepo: tenantRepo,
		usageRepo:  usageRepo,
		router:     router,
	}
}

func (h *AdminHandler) ListTenants(c *gin.Context) {
	tenants, err := h.tenantRepo.ListTenants(c.Request.Context())
	if err != nil {
		writeDomainErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": tenants, "count": len(tenants)})
}

type createTenantReq struct {
	ID       string `json:"id" binding:"required"`
	Name     string `json:"name" binding:"required"`
	RPMLimit int    `json:"rpm_limit"`
	TPMLimit int    `json:"tpm_limit"`
	IsActive *bool  `json:"is_active"`
}

func (h *AdminHandler) CreateTenant(c *gin.Context) {
	var req createTenantReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if req.RPMLimit <= 0 {
		req.RPMLimit = 60
	}
	if req.TPMLimit <= 0 {
		req.TPMLimit = 100000
	}
	active := true
	if req.IsActive != nil {
		active = *req.IsActive
	}
	created, err := h.tenantRepo.CreateTenant(c.Request.Context(), domain.Tenant{
		ID:       strings.TrimSpace(req.ID),
		Name:     strings.TrimSpace(req.Name),
		RPMLimit: req.RPMLimit,
		TPMLimit: req.TPMLimit,
		IsActive: active,
	})
	if err != nil {
		writeDomainErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": created})
}

func (h *AdminHandler) UpdateTenantQuota(c *gin.Context) {
	tenantID := c.Param("id")
	var patch domain.TenantQuotaPatch
	if err := c.ShouldBindJSON(&patch); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	updated, err := h.tenantRepo.UpdateTenantQuota(c.Request.Context(), tenantID, patch)
	if err != nil {
		writeDomainErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": updated})
}

type createAPIKeyReq struct {
	TenantID string `json:"tenant_id" binding:"required"`
	Name     string `json:"name" binding:"required"`
}

func (h *AdminHandler) CreateAPIKey(c *gin.Context) {
	var req createAPIKeyReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	rawKey, prefix, hash, err := domain.GenerateAPIKey()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate key"})
		return
	}
	created, err := h.tenantRepo.CreateAPIKey(c.Request.Context(), domain.APIKey{
		TenantID:  strings.TrimSpace(req.TenantID),
		Name:      strings.TrimSpace(req.Name),
		KeyPrefix: prefix,
		KeyHash:   hash,
		IsActive:  true,
	})
	if err != nil {
		writeDomainErr(c, err)
		return
	}
	// 安全规范：明文 api_key 仅在创建响应中展示这一次，服务端数据库永不保存明文！
	c.JSON(http.StatusCreated, gin.H{
		"data":    created,
		"api_key": rawKey,
		"warning": "Save this API key now. It will never be shown again.",
	})
}

func (h *AdminHandler) ListAPIKeys(c *gin.Context) {
	tenantID := strings.TrimSpace(c.Query("tenant_id"))
	keys, err := h.tenantRepo.ListAPIKeys(c.Request.Context(), tenantID)
	if err != nil {
		writeDomainErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": keys, "count": len(keys)})
}

type setKeyStatusReq struct {
	IsActive *bool `json:"is_active" binding:"required"`
}

func (h *AdminHandler) SetAPIKeyStatus(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid key id"})
		return
	}
	var req setKeyStatusReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	updated, err := h.tenantRepo.SetAPIKeyActive(c.Request.Context(), id, *req.IsActive)
	if err != nil {
		writeDomainErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": updated})
}

func (h *AdminHandler) ListProviders(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"data": h.router.Statuses()})
}

func (h *AdminHandler) ResetProviderCooldowns(c *gin.Context) {
	h.router.ResetCooldowns()
	c.JSON(http.StatusOK, gin.H{"status": "cooldowns_reset", "data": h.router.Statuses()})
}

func (h *AdminHandler) ListUsage(c *gin.Context) {
	tenantID := strings.TrimSpace(c.Query("tenant_id"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
	recs, err := h.usageRepo.ListUsage(c.Request.Context(), tenantID, limit)
	if err != nil {
		writeDomainErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": recs, "count": len(recs)})
}

func (h *AdminHandler) UsageSummary(c *gin.Context) {
	tenantID := strings.TrimSpace(c.Query("tenant_id"))
	sum, err := h.usageRepo.SummarizeUsage(c.Request.Context(), tenantID)
	if err != nil {
		writeDomainErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": sum})
}

func writeDomainErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
	case errors.Is(err, domain.ErrConflict):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
	case errors.Is(err, domain.ErrInvalidArgument):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
	}
}
