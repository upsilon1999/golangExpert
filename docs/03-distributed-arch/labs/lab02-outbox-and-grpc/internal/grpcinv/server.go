package grpcinv

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golangExpert/lab02-outbox-and-grpc/gen/inventoryv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// InventoryServer 实现 inventoryv1.InventoryServiceServer 契约。
// 必须嵌入 UnimplementedInventoryServiceServer，确保未来 .proto 新增 RPC 时老代码仍可平滑编译。
type InventoryServer struct {
	inventoryv1.UnimplementedInventoryServiceServer

	mu            sync.Mutex
	stock         map[string]int32
	processedKeys map[string]*inventoryv1.ReserveStockResponse
	watchers      map[string][]chan *inventoryv1.StockEvent

	// 观测指标：统计因为上游 Context 超时/取消而被服务端及时中止的请求数
	abortedOnCancel atomic.Int64
	lastRequestID   atomic.Value
	panicOnSku      string
}

func NewInventoryServer(initialStock map[string]int32) *InventoryServer {
	stockCopy := make(map[string]int32, len(initialStock))
	for k, v := range initialStock {
		stockCopy[k] = v
	}
	return &InventoryServer{
		stock:         stockCopy,
		processedKeys: make(map[string]*inventoryv1.ReserveStockResponse),
		watchers:      make(map[string][]chan *inventoryv1.StockEvent),
	}
}

// SetPanicOnSKU 仅用于测试 Recovery 拦截器：收到指定 SKU 时主动触发 panic。
func (s *InventoryServer) SetPanicOnSKU(sku string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.panicOnSku = sku
}

func (s *InventoryServer) AbortedOnCancelCount() int64 {
	return s.abortedOnCancel.Load()
}

func (s *InventoryServer) LastRequestID() string {
	v, _ := s.lastRequestID.Load().(string)
	return v
}

// ReserveStock 一元 RPC：扣减/核销库存，支持幂等与 Context Deadline 级联取消。
func (s *InventoryServer) ReserveStock(ctx context.Context, req *inventoryv1.ReserveStockRequest) (*inventoryv1.ReserveStockResponse, error) {
	if reqID := RequestIDFromIncomingContext(ctx); reqID != "" {
		s.lastRequestID.Store(reqID)
	}

	if req.GetSkuId() == "" || req.GetOrderId() == "" || req.GetQuantity() <= 0 {
		return nil, status.Error(codes.InvalidArgument, "order_id, sku_id and positive quantity are required")
	}

	s.mu.Lock()
	panicSku := s.panicOnSku
	s.mu.Unlock()
	if panicSku != "" && req.GetSkuId() == panicSku {
		panic("simulated unexpected nil dereference in inventory handler")
	}

	// 模拟下游慢查询或锁等待：
	// 生产级 Go gRPC 服务端必须始终监听 ctx.Done()！
	// 一旦上游超时或用户断开连接，gRPC 会通过 HTTP/2 RST_STREAM 立刻触发这里的 ctx.Done()，
	// 服务端第一时间放弃耗时操作并释放连接/锁资源，阻止雪崩扩散。
	if delayMs := req.GetSimulateDelayMs(); delayMs > 0 {
		timer := time.NewTimer(time.Duration(delayMs) * time.Millisecond)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			s.abortedOnCancel.Add(1)
			return nil, status.FromContextError(ctx.Err()).Err()
		case <-timer.C:
		}
	}

	// 在修改核心状态前再检查一次 ctx，防止恰好在临界点超时后仍误扣库存
	if err := ctx.Err(); err != nil {
		s.abortedOnCancel.Add(1)
		return nil, status.FromContextError(err).Err()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if key := req.GetIdempotencyKey(); key != "" {
		if prev, exists := s.processedKeys[key]; exists {
			return &inventoryv1.ReserveStockResponse{
				Status:         inventoryv1.DeductStatus_DEDUCT_STATUS_DUPLICATE_REQUEST,
				RemainingStock: prev.GetRemainingStock(),
				Message:        fmt.Sprintf("duplicate idempotency_key=%s, already reserved", key),
			}, nil
		}
	}

	current, exists := s.stock[req.GetSkuId()]
	if !exists {
		return nil, status.Errorf(codes.NotFound, "sku %q not found", req.GetSkuId())
	}
	if current < req.GetQuantity() {
		return &inventoryv1.ReserveStockResponse{
			Status:         inventoryv1.DeductStatus_DEDUCT_STATUS_INSUFFICIENT_STOCK,
			RemainingStock: current,
			Message:        fmt.Sprintf("insufficient stock: have %d, want %d", current, req.GetQuantity()),
		}, nil
	}

	remaining := current - req.GetQuantity()
	s.stock[req.GetSkuId()] = remaining

	resp := &inventoryv1.ReserveStockResponse{
		Status:         inventoryv1.DeductStatus_DEDUCT_STATUS_SUCCEEDED,
		RemainingStock: remaining,
		Message:        fmt.Sprintf("reserved %d for order %s", req.GetQuantity(), req.GetOrderId()),
	}
	if key := req.GetIdempotencyKey(); key != "" {
		s.processedKeys[key] = resp
	}

	// 非阻塞广播给所有正在 WatchStock 的服务端流订阅者
	event := &inventoryv1.StockEvent{
		SkuId:           req.GetSkuId(),
		RemainingStock:  remaining,
		Reason:          fmt.Sprintf("order:%s reserved -%d", req.GetOrderId(), req.GetQuantity()),
		TimestampUnixMs: time.Now().UnixMilli(),
	}
	for _, ch := range s.watchers[req.GetSkuId()] {
		select {
		case ch <- event:
		default: // 慢客户端丢弃旧快照，防止单个慢消费者拖死核心扣库存锁
		}
	}

	return resp, nil
}

// WatchStock 服务端流式 RPC：客户端发起 1 次订阅，服务端先推当前快照，再持续推送后续库存变更。
func (s *InventoryServer) WatchStock(req *inventoryv1.WatchStockRequest, stream grpc.ServerStreamingServer[inventoryv1.StockEvent]) error {
	skuID := req.GetSkuId()
	if skuID == "" {
		return status.Error(codes.InvalidArgument, "sku_id is required")
	}

	ch := make(chan *inventoryv1.StockEvent, 16)

	s.mu.Lock()
	current, exists := s.stock[skuID]
	if !exists {
		s.mu.Unlock()
		return status.Errorf(codes.NotFound, "sku %q not found", skuID)
	}
	s.watchers[skuID] = append(s.watchers[skuID], ch)
	s.mu.Unlock()

	defer s.removeWatcher(skuID, ch)

	// 1. 先发送初始库存快照
	if err := stream.Send(&inventoryv1.StockEvent{
		SkuId:           skuID,
		RemainingStock:  current,
		Reason:          "initial_snapshot",
		TimestampUnixMs: time.Now().UnixMilli(),
	}); err != nil {
		return err
	}

	// 2. 持续监听新变动或客户端取消断开
	ctx := stream.Context()
	for {
		select {
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		case evt := <-ch:
			if err := stream.Send(evt); err != nil {
				return err
			}
		}
	}
}

func (s *InventoryServer) removeWatcher(skuID string, target chan *inventoryv1.StockEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.watchers[skuID]
	for i, ch := range list {
		if ch == target {
			s.watchers[skuID] = append(list[:i], list[i+1:]...)
			break
		}
	}
}
