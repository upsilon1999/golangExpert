package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"example.com/lab01b-gin-clean-arch/internal/domain"
	"example.com/lab01b-gin-clean-arch/internal/service"
)

// ProductUseCase 同样遵循“由消费方（Handler 层）定义小接口”原则：
// Transport 层只依赖抽象业务用例，完全解耦具体的 *service.ProductService 实现。
type ProductUseCase interface {
	CreateProduct(ctx context.Context, in service.CreateProductInput) (domain.Product, error)
	GetProduct(ctx context.Context, id string) (domain.Product, error)
	ListProducts(ctx context.Context) ([]domain.Product, error)
}

// ProductHandler 是一个“极薄的 HTTP 适配层”：
// 职责仅限三件事：1) 绑定并校验 HTTP 入参 DTO；2) 调用 UseCase；3) 组装响应 DTO 或把错误交给 ErrorMapperMiddleware。
type ProductHandler struct {
	uc ProductUseCase
}

func NewProductHandler(uc ProductUseCase) *ProductHandler {
	return &ProductHandler{uc: uc}
}

// createProductRequest 是 Transport 层专属的入参 DTO：
// Gin/validator 的 binding Tag 只允许出现在这里，绝不污染 domain.Product！
type createProductRequest struct {
	SKU       string `json:"sku" binding:"required,min=3,max=32"`
	Name      string `json:"name" binding:"required,min=1,max=100"`
	PriceCent int64  `json:"price_cent" binding:"required,gt=0"`
	Stock     int32  `json:"stock" binding:"gte=0"`
}

// productResponse 是 Transport 层专属的出参 DTO。
type productResponse struct {
	ID        string    `json:"id"`
	SKU       string    `json:"sku"`
	Name      string    `json:"name"`
	PriceCent int64     `json:"price_cent"`
	Stock     int32     `json:"stock"`
	CreatedAt time.Time `json:"created_at"`
}

func toProductResponse(p domain.Product) productResponse {
	return productResponse{
		ID:        p.ID,
		SKU:       p.SKU,
		Name:      p.Name,
		PriceCent: p.PriceCent,
		Stock:     p.Stock,
		CreatedAt: p.CreatedAt,
	}
}

func (h *ProductHandler) Create(c *gin.Context) {
	var req createProductRequest
	// 生产铁律：使用 ShouldBindJSON 而不是 BindJSON！
	// BindJSON 校验失败时会自动写入 400 纯文本并 Abort，破坏我们的统一 JSON 信封规范！
	if err := c.ShouldBindJSON(&req); err != nil {
		_ = c.Error(err)
		return
	}

	// 注意：向下游传递请求级 Context 时使用 c.Request.Context()，绝不把 *gin.Context 传进 Service 层！
	created, err := h.uc.CreateProduct(c.Request.Context(), service.CreateProductInput{
		SKU:       req.SKU,
		Name:      req.Name,
		PriceCent: req.PriceCent,
		Stock:     req.Stock,
	})
	if err != nil {
		_ = c.Error(err)
		return
	}

	WriteOK(c, http.StatusCreated, toProductResponse(created))
}

func (h *ProductHandler) GetByID(c *gin.Context) {
	id := c.Param("id")
	product, err := h.uc.GetProduct(c.Request.Context(), id)
	if err != nil {
		_ = c.Error(err)
		return
	}
	WriteOK(c, http.StatusOK, toProductResponse(product))
}

func (h *ProductHandler) List(c *gin.Context) {
	products, err := h.uc.ListProducts(c.Request.Context())
	if err != nil {
		_ = c.Error(err)
		return
	}
	resp := make([]productResponse, 0, len(products))
	for _, p := range products {
		resp = append(resp, toProductResponse(p))
	}
	WriteOK(c, http.StatusOK, resp)
}
