package gormrepo

import (
	"context"
	"sync"
	"time"

	"gorm.io/gorm/logger"
)

// SQLCounterLogger 实现 gorm/logger.Interface，用于记录每次业务操作实际发往 PostgreSQL 的 SQL 数量与语句。
// 在生产排障或集成测试中，这是抓住“N+1 查询雪崩”和“隐藏隐式事务”的最锋利显微镜。
type SQLCounterLogger struct {
	mu      sync.Mutex
	queries []string
	level   logger.LogLevel
}

func NewSQLCounterLogger() *SQLCounterLogger {
	return &SQLCounterLogger{level: logger.Info}
}

func (l *SQLCounterLogger) LogMode(level logger.LogLevel) logger.Interface {
	// 注意：为了共享同一个计数器实例统计整个请求的 SQL 条数，这里返回自身指针。
	l.mu.Lock()
	defer l.mu.Unlock()
	l.level = level
	return l
}

func (l *SQLCounterLogger) Info(context.Context, string, ...any)  {}
func (l *SQLCounterLogger) Warn(context.Context, string, ...any)  {}
func (l *SQLCounterLogger) Error(context.Context, string, ...any) {}

func (l *SQLCounterLogger) Trace(_ context.Context, _ time.Time, fc func() (sql string, rowsAffected int64), _ error) {
	sqlStr, _ := fc()
	l.mu.Lock()
	l.queries = append(l.queries, sqlStr)
	l.mu.Unlock()
}

// Reset 清空历史计数，方便在单次实验前归零。
func (l *SQLCounterLogger) Reset() {
	l.mu.Lock()
	l.queries = l.queries[:0]
	l.mu.Unlock()
}

// Count 返回累计执行的 SQL 条数。
func (l *SQLCounterLogger) Count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.queries)
}

// Queries 返回累计执行的 SQL 拷贝。
func (l *SQLCounterLogger) Queries() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.queries))
	copy(out, l.queries)
	return out
}
