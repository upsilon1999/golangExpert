package memory

import (
	"context"
	"fmt"
	"sync"
	"time"

	"example.com/lab01b-gin-clean-arch/internal/domain"
	"example.com/lab01b-gin-clean-arch/internal/service"
)

// 编译期接口合规检查（Stage 1 03a 铁律）：
// 如果将来 ProductRepository 接口签名变了而本实现漏改，编译瞬间报错！
var _ service.ProductRepository = (*ProductRepo)(nil)

// ProductRepo 是并发安全的内存仓储实现；
// 在 Stage 2B / 项目二中，我们只需新增一个 internal/repository/postgres 实现同样接口，
// Service 层与 Handler 层一行代码都不用改！
type ProductRepo struct {
	mu    sync.RWMutex
	seq   int
	byID  map[string]domain.Product
	bySKU map[string]string // sku -> id
}

func NewProductRepo() *ProductRepo {
	r := &ProductRepo{
		byID:  make(map[string]domain.Product),
		bySKU: make(map[string]string),
	}
	_, _ = r.Create(context.Background(), domain.Product{
		SKU:       "BOOK-GO-001",
		Name:      "Go 服务端架构实战",
		PriceCent: 12900,
		Stock:     50,
		CreatedAt: time.Now().UTC(),
	})
	return r
}

func (r *ProductRepo) Create(ctx context.Context, p domain.Product) (domain.Product, error) {
	if err := ctx.Err(); err != nil {
		return domain.Product{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.bySKU[p.SKU]; exists {
		return domain.Product{}, domain.NewConflictError("DUPLICATE_SKU", "product with this sku already exists")
	}

	r.seq++
	p.ID = fmt.Sprintf("prod-%d", r.seq)
	r.byID[p.ID] = p
	r.bySKU[p.SKU] = p.ID
	return p, nil
}

func (r *ProductRepo) GetByID(ctx context.Context, id string) (domain.Product, error) {
	if err := ctx.Err(); err != nil {
		return domain.Product{}, err
	}

	r.mu.RLock()
	defer r.mu.RUnlock()

	p, ok := r.byID[id]
	if !ok {
		return domain.Product{}, domain.NewNotFoundError("PRODUCT_NOT_FOUND", "product not found")
	}
	return p, nil
}

func (r *ProductRepo) GetBySKU(ctx context.Context, sku string) (domain.Product, error) {
	if err := ctx.Err(); err != nil {
		return domain.Product{}, err
	}

	r.mu.RLock()
	defer r.mu.RUnlock()

	id, ok := r.bySKU[sku]
	if !ok {
		return domain.Product{}, domain.NewNotFoundError("PRODUCT_NOT_FOUND", "product not found")
	}
	return r.byID[id], nil
}

func (r *ProductRepo) List(ctx context.Context) ([]domain.Product, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	r.mu.RLock()
	defer r.mu.RUnlock()

	res := make([]domain.Product, 0, len(r.byID))
	for _, p := range r.byID {
		res = append(res, p)
	}
	return res, nil
}
