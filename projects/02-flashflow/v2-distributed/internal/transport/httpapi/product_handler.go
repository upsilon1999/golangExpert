package httpapi

import (
	"context"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"example.com/flashflow-v2/internal/domain"
	"example.com/flashflow-v2/internal/service"
)

type ProductUseCase interface {
	GetByID(ctx context.Context, productID int64) (domain.ProductWithStock, error)
	ListCursor(ctx context.Context, cursorID int64, limit int32) (service.ProductPage, error)
	Create(ctx context.Context, in service.CreateProductInput) (domain.ProductWithStock, error)
	ResetStock(ctx context.Context, productID int64, stock int32, clearOrders bool) (domain.ProductWithStock, error)
	GetV2Stats(ctx context.Context, productID int64) (domain.ProductV2Stats, error)
}

type ProductHandler struct {
	uc ProductUseCase
}

func NewProductHandler(uc ProductUseCase) *ProductHandler {
	return &ProductHandler{uc: uc}
}

func (h *ProductHandler) List(c *gin.Context) {
	cursor, _ := strconv.ParseInt(c.DefaultQuery("cursor", "0"), 10, 64)
	limit64, _ := strconv.ParseInt(c.DefaultQuery("limit", "20"), 10, 32)
	page, err := h.uc.ListCursor(c.Request.Context(), cursor, int32(limit64))
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, page)
}

func (h *ProductHandler) GetByID(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		respondError(c, http.StatusBadRequest, "INVALID_INPUT", "product id must be a positive integer")
		return
	}
	item, err := h.uc.GetByID(c.Request.Context(), id)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, item)
}

func (h *ProductHandler) Create(c *gin.Context) {
	var req struct {
		SKU          string `json:"sku" binding:"required,min=3,max=64"`
		Name         string `json:"name" binding:"required,min=2,max=255"`
		Description  string `json:"description"`
		PriceCents   int64  `json:"price_cents" binding:"required,gt=0"`
		InitialStock int32  `json:"initial_stock" binding:"gte=0"`
		IsFlashSale  bool   `json:"is_flash_sale"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error())
		return
	}
	item, err := h.uc.Create(c.Request.Context(), service.CreateProductInput{
		SKU:          req.SKU,
		Name:         req.Name,
		Description:  req.Description,
		PriceCents:   req.PriceCents,
		InitialStock: req.InitialStock,
		IsFlashSale:  req.IsFlashSale,
	})
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondCreated(c, item)
}

func (h *ProductHandler) ResetStock(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		respondError(c, http.StatusBadRequest, "INVALID_INPUT", "invalid product id")
		return
	}
	var req struct {
		Stock       int32 `json:"stock" binding:"gte=0"`
		ClearOrders bool  `json:"clear_orders"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error())
		return
	}
	item, err := h.uc.ResetStock(c.Request.Context(), id, req.Stock, req.ClearOrders)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, item)
}

func (h *ProductHandler) Stats(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		respondError(c, http.StatusBadRequest, "INVALID_INPUT", "invalid product id")
		return
	}
	stats, err := h.uc.GetV2Stats(c.Request.Context(), id)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, stats)
}
