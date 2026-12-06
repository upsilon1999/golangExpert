package httpapi

import (
	"context"
	"strconv"

	"github.com/gin-gonic/gin"

	"example.com/flashflow-v1/internal/domain"
	"example.com/flashflow-v1/internal/service"
)

// ProductUseCase 由 HTTP Handler 定义的最小商品用例接口。
type ProductUseCase interface {
	GetByID(ctx context.Context, productID int64) (domain.ProductWithStock, error)
	ListCursor(ctx context.Context, cursorID int64, limit int32) (service.ProductPage, error)
	Create(ctx context.Context, in service.CreateProductInput) (domain.ProductWithStock, error)
	ResetStock(ctx context.Context, productID int64, stock int32, clearOrders bool) (domain.ProductWithStock, error)
	GetOrderStats(ctx context.Context, productID int64) (domain.ProductOrderStats, error)
}

type ProductHandler struct {
	svc ProductUseCase
}

func NewProductHandler(svc ProductUseCase) *ProductHandler {
	return &ProductHandler{svc: svc}
}

func (h *ProductHandler) List(c *gin.Context) {
	cursor, err := parseOptionalInt64(c.Query("cursor"), 0)
	if err != nil {
		handleDomainError(c, domain.ErrInvalidInput)
		return
	}
	limit, err := parseOptionalInt64(c.Query("limit"), 20)
	if err != nil {
		handleDomainError(c, domain.ErrInvalidInput)
		return
	}
	page, err := h.svc.ListCursor(c.Request.Context(), cursor, int32(limit))
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, page)
}

func (h *ProductHandler) GetByID(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		handleDomainError(c, domain.ErrInvalidInput)
		return
	}
	item, err := h.svc.GetByID(c.Request.Context(), id)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, item)
}

type createProductRequest struct {
	SKU          string `json:"sku" binding:"required,min=3,max=64"`
	Name         string `json:"name" binding:"required,min=2,max=255"`
	Description  string `json:"description"`
	PriceCents   int64  `json:"price_cents" binding:"required,gt=0"`
	InitialStock int32  `json:"initial_stock" binding:"gte=0"`
	IsFlashSale  *bool  `json:"is_flash_sale"`
}

func (h *ProductHandler) Create(c *gin.Context) {
	var req createProductRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		handleDomainError(c, domain.ErrInvalidInput)
		return
	}
	isFlashSale := true
	if req.IsFlashSale != nil {
		isFlashSale = *req.IsFlashSale
	}
	item, err := h.svc.Create(c.Request.Context(), service.CreateProductInput{
		SKU:          req.SKU,
		Name:         req.Name,
		Description:  req.Description,
		PriceCents:   req.PriceCents,
		InitialStock: req.InitialStock,
		IsFlashSale:  isFlashSale,
	})
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondCreated(c, item)
}

type resetStockRequest struct {
	Stock       int32 `json:"stock" binding:"gte=0"`
	ClearOrders bool  `json:"clear_orders"`
}

func (h *ProductHandler) ResetStock(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		handleDomainError(c, domain.ErrInvalidInput)
		return
	}
	var req resetStockRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		handleDomainError(c, domain.ErrInvalidInput)
		return
	}
	item, err := h.svc.ResetStock(c.Request.Context(), id, req.Stock, req.ClearOrders)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, item)
}

func (h *ProductHandler) Stats(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		handleDomainError(c, domain.ErrInvalidInput)
		return
	}
	stats, err := h.svc.GetOrderStats(c.Request.Context(), id)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, stats)
}

func parseOptionalInt64(raw string, fallback int64) (int64, error) {
	if raw == "" {
		return fallback, nil
	}
	return strconv.ParseInt(raw, 10, 64)
}
