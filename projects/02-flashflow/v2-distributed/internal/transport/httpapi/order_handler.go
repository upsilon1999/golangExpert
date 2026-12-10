package httpapi

import (
	"context"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"example.com/flashflow-v2/internal/domain"
	"example.com/flashflow-v2/internal/service"
)

type OrderUseCase interface {
	PlaceSeckill(ctx context.Context, in service.PlaceSeckillInput) (service.PlaceSeckillResult, error)
	GetByID(ctx context.Context, userID int64, role string, orderID int64) (domain.Order, error)
	ListMyOrders(ctx context.Context, userID, cursorID int64, limit int32) (service.OrderPage, error)
}

type OrderHandler struct {
	uc OrderUseCase
}

func NewOrderHandler(uc OrderUseCase) *OrderHandler {
	return &OrderHandler{uc: uc}
}

func (h *OrderHandler) PlaceSeckill(c *gin.Context) {
	var req struct {
		ProductID int64 `json:"product_id" binding:"required,gt=0"`
		Quantity  int32 `json:"quantity" binding:"required,gte=1,lte=10"`
		WorkMs    int32 `json:"work_ms" binding:"gte=0,lte=3000"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error())
		return
	}
	claims := getAuthClaims(c)
	res, err := h.uc.PlaceSeckill(c.Request.Context(), service.PlaceSeckillInput{
		UserID:         claims.UserID,
		ProductID:      req.ProductID,
		Quantity:       req.Quantity,
		IdempotencyKey: c.GetHeader("X-Idempotency-Key"),
		WorkMs:         req.WorkMs,
	})
	if err != nil {
		handleDomainError(c, err)
		return
	}
	if res.Idempotent {
		respondOK(c, res)
		return
	}
	respondAccepted(c, res)
}

func (h *OrderHandler) ListMyOrders(c *gin.Context) {
	claims := getAuthClaims(c)
	cursor, _ := strconv.ParseInt(c.DefaultQuery("cursor", "0"), 10, 64)
	limit64, _ := strconv.ParseInt(c.DefaultQuery("limit", "20"), 10, 32)
	page, err := h.uc.ListMyOrders(c.Request.Context(), claims.UserID, cursor, int32(limit64))
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, page)
}

func (h *OrderHandler) GetByID(c *gin.Context) {
	claims := getAuthClaims(c)
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		respondError(c, http.StatusBadRequest, "INVALID_INPUT", "invalid order id")
		return
	}
	order, err := h.uc.GetByID(c.Request.Context(), claims.UserID, claims.Role, id)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, order)
}
