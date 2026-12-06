package service_test

import (
	"context"
	"errors"
	"testing"

	"example.com/lab01b-gin-clean-arch/internal/domain"
	"example.com/lab01b-gin-clean-arch/internal/service"
)

// fakeProductRepo 是一个极简测试替身（Fake）：
// 不起 Gin、不连 PostgreSQL、不碰网络，5 毫秒跑完核心业务规则测试！
type fakeProductRepo struct {
	byID  map[string]domain.Product
	bySKU map[string]domain.Product
}

func newFakeProductRepo() *fakeProductRepo {
	return &fakeProductRepo{
		byID:  make(map[string]domain.Product),
		bySKU: make(map[string]domain.Product),
	}
}

func (f *fakeProductRepo) Create(_ context.Context, p domain.Product) (domain.Product, error) {
	p.ID = "fake-1"
	f.byID[p.ID] = p
	f.bySKU[p.SKU] = p
	return p, nil
}

func (f *fakeProductRepo) GetByID(_ context.Context, id string) (domain.Product, error) {
	p, ok := f.byID[id]
	if !ok {
		return domain.Product{}, domain.NewNotFoundError("PRODUCT_NOT_FOUND", "product not found")
	}
	return p, nil
}

func (f *fakeProductRepo) GetBySKU(_ context.Context, sku string) (domain.Product, error) {
	p, ok := f.bySKU[sku]
	if !ok {
		return domain.Product{}, domain.ErrNotFound
	}
	return p, nil
}

func (f *fakeProductRepo) List(_ context.Context) ([]domain.Product, error) {
	out := make([]domain.Product, 0, len(f.byID))
	for _, p := range f.byID {
		out = append(out, p)
	}
	return out, nil
}

func TestProductService_CreateAndDuplicateSKU(t *testing.T) {
	repo := newFakeProductRepo()
	svc := service.NewProductService(repo)

	created, err := svc.CreateProduct(context.Background(), service.CreateProductInput{
		SKU:       " kb-001 ", // 测试自动去空格并转大写
		Name:      "客制化机械键盘",
		PriceCent: 59900,
		Stock:     20,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if created.SKU != "KB-001" {
		t.Fatalf("expected normalized SKU KB-001, got %q", created.SKU)
	}

	// 再次用相同 SKU（不同大小写）创建，必须被业务规则拦截并返回 domain.ErrConflict
	_, err = svc.CreateProduct(context.Background(), service.CreateProductInput{
		SKU:       "KB-001",
		Name:      "重复商品",
		PriceCent: 1000,
		Stock:     1,
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected domain.ErrConflict, got %v", err)
	}
}

func TestProductService_RejectsInvalidInput(t *testing.T) {
	svc := service.NewProductService(newFakeProductRepo())

	_, err := svc.CreateProduct(context.Background(), service.CreateProductInput{
		SKU:       "MOUSE-1",
		Name:      "鼠标",
		PriceCent: 0, // 非法价格
		Stock:     10,
	})
	if !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("expected domain.ErrInvalidInput, got %v", err)
	}
}
