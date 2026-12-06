package service

import (
	"context"
	"strings"
	"time"

	"example.com/lab01b-gin-clean-arch/internal/domain"
)

// ProductRepository 是典型的“由消费方（Service 层）定义的小接口”！
// 注意依赖反转（DIP）方向：
// - Service 层只声明自己需要的存储能力接口，完全不关心底层是内存 Map、PostgreSQL(sqlc) 还是 MySQL；
// - Repository 层负责去实现这个接口（Go 隐式接口，甚至不需要显式写 implements）。
type ProductRepository interface {
	Create(ctx context.Context, p domain.Product) (domain.Product, error)
	GetByID(ctx context.Context, id string) (domain.Product, error)
	GetBySKU(ctx context.Context, sku string) (domain.Product, error)
	List(ctx context.Context) ([]domain.Product, error)
}

// CreateProductInput 是服务层入参（纯业务语义，不掺杂任何 HTTP/Gin 概念）。
type CreateProductInput struct {
	SKU       string
	Name      string
	PriceCent int64
	Stock     int32
}

// ProductService 承载商品领域的核心业务规则与用例编排。
type ProductService struct {
	repo ProductRepository
	now  func() time.Time // 注入时钟函数，方便单测精准控制时间
}

// NewProductService 使用显式构造函数进行手动依赖注入（Manual DI）。
// 相比 NestJS 的 @Injectable() 反射容器，编译期就能保证依赖完整且零隐藏魔法。
func NewProductService(repo ProductRepository) *ProductService {
	return &ProductService{
		repo: repo,
		now:  func() time.Time { return time.Now().UTC() },
	}
}

func (s *ProductService) CreateProduct(ctx context.Context, in CreateProductInput) (domain.Product, error) {
	sku := strings.ToUpper(strings.TrimSpace(in.SKU))
	name := strings.TrimSpace(in.Name)

	// 领域不变量校验（即使未来被 gRPC/CLI 而不是 HTTP 调用，业务防线依然牢固！）
	if sku == "" || name == "" {
		return domain.Product{}, domain.NewInvalidInputError("INVALID_PRODUCT", "sku and name must not be empty")
	}
	if in.PriceCent <= 0 {
		return domain.Product{}, domain.NewInvalidInputError("INVALID_PRICE", "price_cent must be greater than 0")
	}
	if in.Stock < 0 {
		return domain.Product{}, domain.NewInvalidInputError("INVALID_STOCK", "stock must not be negative")
	}

	// 业务规则：SKU 全局唯一
	if _, err := s.repo.GetBySKU(ctx, sku); err == nil {
		return domain.Product{}, domain.NewConflictError("DUPLICATE_SKU", "product with this sku already exists")
	}

	p := domain.Product{
		SKU:       sku,
		Name:      name,
		PriceCent: in.PriceCent,
		Stock:     in.Stock,
		CreatedAt: s.now(),
	}
	return s.repo.Create(ctx, p)
}

func (s *ProductService) GetProduct(ctx context.Context, id string) (domain.Product, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return domain.Product{}, domain.NewInvalidInputError("INVALID_ID", "product id is required")
	}
	return s.repo.GetByID(ctx, id)
}

func (s *ProductService) ListProducts(ctx context.Context) ([]domain.Product, error) {
	return s.repo.List(ctx)
}
