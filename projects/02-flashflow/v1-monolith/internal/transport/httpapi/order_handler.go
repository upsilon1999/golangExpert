package httpapi

import (
	"context"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"example.com/flashflow-v1/internal/domain"
	"example.com/flashflow-v1/internal/service"
)

// OrderUseCase 由 HTTP Handler 定义的最小订单用例接口。
type OrderUseCase interface {
	PlaceSeckillOrder(ctx context.Context, in service.PlaceSeckillInput) (service.SeckillResult, error)
	GetOrderByID(ctx context.Context, requesterID int64, requesterRole string, orderID int64) (domain.Order, error)
	ListUserOrdersCursor(ctx context.Context, userID, cursorID int64, limit int32) (service.OrderPage, error)
}

type OrderHandler struct {
	svc OrderUseCase
}

func NewOrderHandler(svc OrderUseCase) *OrderHandler {
	return &OrderHandler{svc: svc}
}

type seckillOrderRequest struct {
	ProductID      int64  `json:"product_id" binding:"required,gt=0"`
	Quantity       int32  `json:"quantity" binding:"required,gte=1,lte=5"`
	IdempotencyKey string `json:"idempotency_key"`
	Mode           string `json:"mode"`
	WorkMs         int    `json:"work_ms"`
}

func (h *OrderHandler) PlaceSeckill(c *gin.Context) {
	claims, ok := currentClaims(c)
	if !ok {
		handleDomainError(c, domain.ErrUnauthorized)
		return
	}

	var req seckillOrderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		handleDomainError(c, domain.ErrInvalidInput)
		return
	}

	// 支持同时通过 Header (X-Idempotency-Key) 或 JSON Body 传入幂等键（Header 优先）
	idemKey := strings.TrimSpace(c.GetHeader("X-Idempotency-Key"))
	if idemKey == "" {
		idemKey = strings.TrimSpace(req.IdempotencyKey)
	}

	mode := domain.SeckillMode(strings.TrimSpace(req.Mode))
	if mode == "" {
		if qMode := strings.TrimSpace(c.Query("mode")); qMode != "" {
			mode = domain.SeckillMode(qMode)
		}
	}

	res, err := h.svc.PlaceSeckillOrder(c.Request.Context(), service.PlaceSeckillInput{
		UserID:          claims.UserID,
		ProductID:       req.ProductID,
		Quantity:        req.Quantity,
		IdempotencyKey:  idemKey,
		Mode:            mode,
		SimulatedWorkMs: req.WorkMs,
	})
	if err != nil {
		handleDomainError(c, err)
		return
	}

	if res.IdempotentHit {
		respondOK(c, res)
		return
	}
	respondCreated(c, res)
}

func (h *OrderHandler) ListMyOrders(c *gin.Context) {
	claims, ok := currentClaims(c)
	if !ok {
		handleDomainError(c, domain.ErrUnauthorized)
		return
	}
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
	page, err := h.svc.ListUserOrdersCursor(c.Request.Context(), claims.UserID, cursor, int32(limit))
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, page)
}

func (h *OrderHandler) GetByID(c *gin.Context) {
	claims, ok := currentClaims(c)
	if !ok {
		handleDomainError(c, domain.ErrUnauthorized)
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		handleDomainError(c, domain.ErrInvalidInput)
		return
	}
	order, err := h.svc.GetOrderByID(c.Request.Context(), claims.UserID, claims.Role, id)
	if err != nil {
		handleDomainError(c, err)
		return
	}
	respondOK(c, order)
}
