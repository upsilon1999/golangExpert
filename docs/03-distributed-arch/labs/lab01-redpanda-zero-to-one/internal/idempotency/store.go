package idempotency

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Store 定义消费者幂等去重存储契约。
//
// 生产环境演进对照：
//   - 在项目二 FlashFlow V2 中，该接口由 PostgreSQL 的 consumed_events(event_id PRIMARY KEY) 实现，
//     并与订单落库处于同一个 ACID 数据库事务中（最强的原子一致保证）。
//   - 在本实验（lab01）中，为了让学员仅启动 Redpanda（--profile mq）就能在多个终端进程间
//     真实体验跨进程共享去重，提供了基于操作系统原子排他文件的 FileStore，以及用于单测的 MemoryStore。
type Store interface {
	// TryClaim 原子尝试占领某个 eventID 的处理权。
	// 返回 claimed=true 表示这是首次遇到该事件，允许继续执行业务；
	// 返回 claimed=false 表示该事件已被成功处理（或正在被处理），调用方应直接跳过并提交 Offset。
	TryClaim(ctx context.Context, eventID string) (claimed bool, err error)

	// Release 在非数据库同事务场景下，如果后续业务逻辑最终失败且未完成，
	// 必须释放刚才的占领标记，否则消息重投时会被误判为“已消费”而漏单。
	Release(ctx context.Context, eventID string) error
}

// MemoryStore 是单进程并发安全的内存去重实现（仅适用于单元测试或演示“重启即丢状态”的反例）。
type MemoryStore struct {
	mu   sync.Mutex
	seen map[string]struct{}
}

// NewMemoryStore 创建一个内存幂等去重存储。
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		seen: make(map[string]struct{}),
	}
}

func (m *MemoryStore) TryClaim(_ context.Context, eventID string) (bool, error) {
	if eventID == "" {
		return false, errors.New("empty eventID")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.seen[eventID]; exists {
		return false, nil
	}
	m.seen[eventID] = struct{}{}
	return true, nil
}

func (m *MemoryStore) Release(_ context.Context, eventID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.seen, eventID)
	return nil
}

// FileStore 利用操作系统内核级原子文件创建标志（O_CREATE | O_EXCL）实现跨进程共享去重。
// 当两个不同的 consumer 进程同时抢占同一个 eventID 时，操作系统内核保证只有一个进程能创建成功，
// 另一个进程会收到 os.ErrExist——这在语义上等价于 PostgreSQL 的 PRIMARY KEY 唯一约束插入！
type FileStore struct {
	dir string
}

// NewFileStore 创建并初始化基于目录的跨进程去重存储。
func NewFileStore(dir string) (*FileStore, error) {
	if dir == "" {
		return nil, errors.New("dedup dir cannot be empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create dedup dir %q: %w", dir, err)
	}
	return &FileStore{dir: dir}, nil
}

func (f *FileStore) TryClaim(ctx context.Context, eventID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if eventID == "" {
		return false, errors.New("empty eventID")
	}

	path := f.filePath(eventID)
	// 核心：os.O_CREATE|os.O_EXCL 由操作系统保证原子的“不存在才创建”，天然防多进程并发竞态。
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, fmt.Errorf("claim event %q: %w", eventID, err)
	}

	// 记录可读元信息，方便学员打开 .dedup-state 目录亲眼查看去重账本
	_, _ = fmt.Fprintf(file, "event_id=%s\nclaimed_at=%s\npid=%d\n",
		eventID, time.Now().Format(time.RFC3339Nano), os.Getpid())
	_ = file.Close()
	return true, nil
}

func (f *FileStore) Release(_ context.Context, eventID string) error {
	if eventID == "" {
		return nil
	}
	err := os.Remove(f.filePath(eventID))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("release event %q: %w", eventID, err)
	}
	return nil
}

// filePath 将任意字符串 eventID 做 SHA-256 哈希，避免 Windows 文件名非法字符（如 ":" "/"）问题。
func (f *FileStore) filePath(eventID string) string {
	sum := sha256.Sum256([]byte(eventID))
	return filepath.Join(f.dir, hex.EncodeToString(sum[:16])+".done")
}
