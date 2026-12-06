package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

var (
	ErrDuplicateOrder = errors.New("duplicate idempotency key: order already exists")
	ErrInjectedDBFail = errors.New("injected database failure: transaction rolled back")
)

// Store 抽象业务表与 outbox_events 本地消息表的持久化操作。
// 在 FlashFlow V2 生产环境中由 PostgreSQL + pgx/v5 事务实现；
// 本实验提供 MemoryStore 在内存中 100% 忠实还原事务原子性与 FOR UPDATE SKIP LOCKED 行为。
type Store interface {
	CreateOrderWithOutbox(ctx context.Context, order Order, topic string) (OutboxEvent, error)
	ClaimPendingBatch(ctx context.Context, workerID string, limit int, lease time.Duration) ([]OutboxEvent, error)
	MarkSent(ctx context.Context, eventID int64) error
	MarkFailed(ctx context.Context, eventID int64, errMsg string, maxRetries int, nextRetry time.Time) error
}

type claimLease struct {
	workerID  string
	expiresAt time.Time
}

// MemoryStore 线程安全地模拟 PostgreSQL 事务 + FOR UPDATE SKIP LOCKED。
type MemoryStore struct {
	mu           sync.Mutex
	nextEventID  int64
	orders       map[string]Order        // orderID -> Order
	idemIndex    map[string]string       // idempotencyKey -> orderID（模拟唯一索引）
	events       map[int64]*OutboxEvent  // eventID -> OutboxEvent
	activeClaims map[int64]claimLease    // 模拟数据库行锁 FOR UPDATE SKIP LOCKED
	failNextDB   bool                    // 故障注入开关：模拟写库中途报错触发 ROLLBACK
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		orders:       make(map[string]Order),
		idemIndex:    make(map[string]string),
		events:       make(map[int64]*OutboxEvent),
		activeClaims: make(map[int64]claimLease),
	}
}

// SetFailNextDB 注入一次数据库事务失败，用于验证“订单与 Outbox 同生共死，绝不留幽灵事件”。
func (s *MemoryStore) SetFailNextDB(fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failNextDB = fail
}

// CreateOrderWithOutbox 在同一个本地 ACID 事务中同时写入 orders 与 outbox_events。
// 对应生产 PostgreSQL SQL：
//   BEGIN;
//   INSERT INTO orders (...) VALUES (...);
//   INSERT INTO outbox_events (aggregate_id, topic, payload, status) VALUES (...);
//   COMMIT;
func (s *MemoryStore) CreateOrderWithOutbox(_ context.Context, order Order, topic string) (OutboxEvent, error) {
	payload, err := json.Marshal(order)
	if err != nil {
		return OutboxEvent{}, fmt.Errorf("marshal order payload: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if order.IdempotencyKey != "" {
		if _, exists := s.idemIndex[order.IdempotencyKey]; exists {
			return OutboxEvent{}, ErrDuplicateOrder
		}
	}

	// 模拟事务提交前数据库故障（如磁盘满/约束冲突/主库切主）：
	// orders 和 outbox_events 两者全部回滚，绝不会出现“写了一半”的状态。
	if s.failNextDB {
		s.failNextDB = false
		return OutboxEvent{}, ErrInjectedDBFail
	}

	now := time.Now()
	if order.CreatedAt.IsZero() {
		order.CreatedAt = now
	}

	s.nextEventID++
	evt := &OutboxEvent{
		ID:          s.nextEventID,
		AggregateID: order.OrderID,
		Topic:       topic,
		Payload:     payload,
		Status:      StatusPending,
		NextRetryAt: now,
		CreatedAt:   now,
	}

	s.orders[order.OrderID] = order
	if order.IdempotencyKey != "" {
		s.idemIndex[order.IdempotencyKey] = order.OrderID
	}
	s.events[evt.ID] = evt

	return cloneEvent(evt), nil
}

// ClaimPendingBatch 模拟 PostgreSQL 生产级轮询 SQL：
//   SELECT * FROM outbox_events
//   WHERE status = 'PENDING' AND next_retry_at <= NOW()
//   ORDER BY id ASC
//   LIMIT $1
//   FOR UPDATE SKIP LOCKED;
//
// 多个 Outbox Relay 实例并发调用时，已被其他实例锁定的行会被直接跳过（SKIP LOCKED），
// 既不会互相阻塞等待，也不会在同一租约期内把同一条事件重复投递给 MQ。
func (s *MemoryStore) ClaimPendingBatch(_ context.Context, workerID string, limit int, lease time.Duration) ([]OutboxEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	ids := make([]int64, 0, len(s.events))
	for id := range s.events {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	batch := make([]OutboxEvent, 0, limit)
	for _, id := range ids {
		if len(batch) >= limit {
			break
		}
		evt := s.events[id]
		if evt.Status != StatusPending {
			continue
		}
		if now.Before(evt.NextRetryAt) {
			continue
		}
		if claim, locked := s.activeClaims[id]; locked && now.Before(claim.expiresAt) {
			// SKIP LOCKED：该行正被其他 Relay Worker 持有处理，直接跳过！
			continue
		}
		s.activeClaims[id] = claimLease{
			workerID:  workerID,
			expiresAt: now.Add(lease),
		}
		batch = append(batch, cloneEvent(evt))
	}
	return batch, nil
}

func (s *MemoryStore) MarkSent(_ context.Context, eventID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	evt, ok := s.events[eventID]
	if !ok {
		return fmt.Errorf("outbox event %d not found", eventID)
	}
	now := time.Now()
	evt.Status = StatusSent
	evt.SentAt = &now
	delete(s.activeClaims, eventID)
	return nil
}

func (s *MemoryStore) MarkFailed(_ context.Context, eventID int64, errMsg string, maxRetries int, nextRetry time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	evt, ok := s.events[eventID]
	if !ok {
		return fmt.Errorf("outbox event %d not found", eventID)
	}
	evt.RetryCount++
	evt.LastError = errMsg
	if evt.RetryCount >= maxRetries {
		evt.Status = StatusDead
	} else {
		evt.NextRetryAt = nextRetry
	}
	delete(s.activeClaims, eventID)
	return nil
}

// Snapshot 返回当前所有订单与 Outbox 事件快照（供测试与 Demo 观测状态）。
func (s *MemoryStore) Snapshot() (orders []Order, events []OutboxEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()

	orders = make([]Order, 0, len(s.orders))
	for _, o := range s.orders {
		orders = append(orders, o)
	}
	events = make([]OutboxEvent, 0, len(s.events))
	for _, e := range s.events {
		events = append(events, cloneEvent(e))
	}
	sort.Slice(events, func(i, j int) bool { return events[i].ID < events[j].ID })
	return orders, events
}

func cloneEvent(e *OutboxEvent) OutboxEvent {
	cp := *e
	cp.Payload = append([]byte(nil), e.Payload...)
	if e.SentAt != nil {
		t := *e.SentAt
		cp.SentAt = &t
	}
	return cp
}
