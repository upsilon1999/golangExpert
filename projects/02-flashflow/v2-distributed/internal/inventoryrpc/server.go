package inventoryrpc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"example.com/flashflow-v2/gen/inventoryv1"
	"example.com/flashflow-v2/internal/db/sqlc"
	"example.com/flashflow-v2/internal/telemetry"
)

// TxRunner 抽象事务执行能力，便于 inventory-rpc 零数据库单元测试。
type TxRunner interface {
	Queries() sqlc.Querier
	InTx(ctx context.Context, fn func(q sqlc.Querier) error) error
}

// Server 实现 inventory.v1.InventoryService gRPC 服务端。
// 职责：作为 PostgreSQL inventory 表的唯一权威写入口，提供严格幂等的最终库存核销与补偿释放。
type Server struct {
	inventoryv1.UnimplementedInventoryServiceServer
	store  TxRunner
	logger *slog.Logger
}

func NewServer(store TxRunner, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{store: store, logger: logger}
}

// DeductStock 幂等核销 PostgreSQL 最终库存：
//  1. 先校验必填参数与可选延迟模拟（严格监听 ctx.Done() 支持 gRPC Deadline 级联取消）；
//  2. 在同一本地事务内：先插 inventory_deductions(idempotency_key) 防重流水 -> 若冲突直接返回 DUPLICATE；
//  3. 再执行条件更新 UPDATE inventory SET available_stock = available_stock - qty WHERE available_stock >= qty；
//  4. 若库存不足回滚事务并返回 INSUFFICIENT_STOCK（绝对零超卖）。
func (s *Server) DeductStock(ctx context.Context, req *inventoryv1.DeductStockRequest) (*inventoryv1.DeductStockResponse, error) {
	if req.GetProductId() <= 0 || req.GetQuantity() <= 0 || req.GetIdempotencyKey() == "" || req.GetOrderNo() == "" {
		return nil, status.Error(codes.InvalidArgument, "order_no, product_id, quantity(>0), idempotency_key are required")
	}

	// 支持压测对比实验：模拟慢下游耗时（例如 30ms），同时严格响应 Context 超时取消
	if delayMs := req.GetSimulateDelayMs(); delayMs > 0 {
		if delayMs > 5000 {
			delayMs = 5000
		}
		timer := time.NewTimer(time.Duration(delayMs) * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, status.FromContextError(ctx.Err()).Err()
		case <-timer.C:
		}
	}

	ctx, span := telemetry.Tracer("flashflow-inventory-rpc").Start(ctx, "pg.tx.deduct_inventory")
	span.SetAttributes(
		attribute.Int64("product.id", req.GetProductId()),
		attribute.Int("quantity", int(req.GetQuantity())),
		attribute.String("order.no", req.GetOrderNo()),
	)
	defer span.End()

	var resp *inventoryv1.DeductStockResponse
	errInsufficient := errors.New("insufficient_stock")
	errNotFound := errors.New("product_not_found")

	err := s.store.InTx(ctx, func(q sqlc.Querier) error {
		inserted, err := q.InsertInventoryDeduction(ctx, sqlc.InsertInventoryDeductionParams{
			IdempotencyKey: req.GetIdempotencyKey(),
			OrderNo:        req.GetOrderNo(),
			ProductID:      req.GetProductId(),
			Quantity:       req.GetQuantity(),
		})
		if err != nil {
			return fmt.Errorf("insert inventory deduction: %w", err)
		}

		// 幂等命中：相同 idempotency_key 之前已经成功核销过，绝不重复扣减！
		if inserted == 0 {
			snap, snapErr := q.GetInventorySnapshot(ctx, req.GetProductId())
			if snapErr != nil {
				if errors.Is(snapErr, pgx.ErrNoRows) {
					return errNotFound
				}
				return snapErr
			}
			resp = &inventoryv1.DeductStockResponse{
				Status:         inventoryv1.DeductStatus_DEDUCT_STATUS_DUPLICATE_REQUEST,
				RemainingStock: snap.AvailableStock,
				Message:        "duplicate deduction ignored idempotently",
			}
			return nil
		}

		inv, err := q.DeductInventoryStock(ctx, sqlc.DeductInventoryStockParams{
			ProductID: req.GetProductId(),
			Quantity:  req.GetQuantity(),
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				// 区分“商品不存在”与“库存不足”
				_, snapErr := q.GetInventorySnapshot(ctx, req.GetProductId())
				if errors.Is(snapErr, pgx.ErrNoRows) {
					return errNotFound
				}
				return errInsufficient
			}
			return fmt.Errorf("deduct inventory stock: %w", err)
		}

		resp = &inventoryv1.DeductStockResponse{
			Status:         inventoryv1.DeductStatus_DEDUCT_STATUS_SUCCEEDED,
			RemainingStock: inv.AvailableStock,
			Message:        "stock deducted",
		}
		return nil
	})

	if errors.Is(err, errNotFound) {
		return &inventoryv1.DeductStockResponse{
			Status:  inventoryv1.DeductStatus_DEDUCT_STATUS_PRODUCT_NOT_FOUND,
			Message: "product inventory not found",
		}, nil
	}
	if errors.Is(err, errInsufficient) {
		snap, _ := s.store.Queries().GetInventorySnapshot(ctx, req.GetProductId())
		return &inventoryv1.DeductStockResponse{
			Status:         inventoryv1.DeductStatus_DEDUCT_STATUS_INSUFFICIENT_STOCK,
			RemainingStock: snap.AvailableStock,
			Message:        "insufficient available stock in postgres",
		}, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		return nil, status.Errorf(codes.Internal, "deduct stock failed: %v", err)
	}
	return resp, nil
}

// ReleaseStock 幂等回补已核销库存（Saga 补偿路径）。
func (s *Server) ReleaseStock(ctx context.Context, req *inventoryv1.ReleaseStockRequest) (*inventoryv1.ReleaseStockResponse, error) {
	if req.GetProductId() <= 0 || req.GetQuantity() <= 0 || req.GetIdempotencyKey() == "" {
		return nil, status.Error(codes.InvalidArgument, "product_id, quantity(>0), idempotency_key are required")
	}

	var resp *inventoryv1.ReleaseStockResponse
	err := s.store.InTx(ctx, func(q sqlc.Querier) error {
		affected, err := q.MarkInventoryDeductionReleased(ctx, req.GetIdempotencyKey())
		if err != nil {
			return err
		}
		if affected == 0 {
			snap, _ := q.GetInventorySnapshot(ctx, req.GetProductId())
			resp = &inventoryv1.ReleaseStockResponse{
				Released:       false,
				RemainingStock: snap.AvailableStock,
				Message:        "no active deduction found to release",
			}
			return nil
		}
		inv, err := q.ReleaseInventoryStock(ctx, sqlc.ReleaseInventoryStockParams{
			ProductID: req.GetProductId(),
			Quantity:  req.GetQuantity(),
		})
		if err != nil {
			return err
		}
		resp = &inventoryv1.ReleaseStockResponse{
			Released:       true,
			RemainingStock: inv.AvailableStock,
			Message:        "stock released",
		}
		return nil
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "release stock failed: %v", err)
	}
	return resp, nil
}

// GetStock 查询单商品权威库存快照。
func (s *Server) GetStock(ctx context.Context, req *inventoryv1.GetStockRequest) (*inventoryv1.GetStockResponse, error) {
	if req.GetProductId() <= 0 {
		return nil, status.Error(codes.InvalidArgument, "product_id must be positive")
	}
	inv, err := s.store.Queries().GetInventorySnapshot(ctx, req.GetProductId())
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "product inventory not found")
		}
		return nil, status.Errorf(codes.Internal, "get stock failed: %v", err)
	}
	return &inventoryv1.GetStockResponse{
		ProductId:      inv.ProductID,
		TotalStock:     inv.TotalStock,
		AvailableStock: inv.AvailableStock,
		ReservedStock:  inv.ReservedStock,
		Version:        inv.Version,
	}, nil
}
