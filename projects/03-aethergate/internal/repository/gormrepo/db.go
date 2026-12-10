package gormrepo

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/migrations"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// DemoAPIKeys 定义零基础学员开箱即用的两个演示 API Key（仅用于本地学习环境种子数据）。
const (
	DemoStandardAPIKey = "ag-demo-key-2026"
	DemoTightAPIKey    = "ag-tight-key-2026"
)

// OpenDB 使用生产级最佳配置打开 PostgreSQL GORM 连接：
// 1. SkipDefaultTransaction: true（关闭单条 SQL 隐式事务，写性能提升 ~30%）
// 2. PrepareStmt: false（兼容 PgBouncer 事务级连接池）
// 3. 自定义 slog 慢查询日志适配器（仅记录慢 SQL 与异常错误，避免日志泄漏敏感内容）
// 4. 显式解包底层 *sql.DB 并设置连接池 4 大参数 + 启动期 Fail-Fast Ping
func OpenDB(ctx context.Context, dsn string, log *slog.Logger) (*gorm.DB, error) {
	if log == nil {
		log = slog.Default()
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		SkipDefaultTransaction: true,
		PrepareStmt:            false,
		Logger:                 newSlogGormLogger(log, 200*time.Millisecond),
	})
	if err != nil {
		return nil, fmt.Errorf("open gorm postgres: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("unwrap sql.DB: %w", err)
	}
	sqlDB.SetMaxOpenConns(25)
	sqlDB.SetMaxIdleConns(5)
	sqlDB.SetConnMaxLifetime(30 * time.Minute)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return db, nil
}

// RunMigrations 按文件名升序执行 migrations/*.sql 中的幂等 DDL 迁移脚本。
// 架构铁律：绝不在生产中调用 db.AutoMigrate()，所有表结构变更均由版本化纯 SQL 严格控制。
func RunMigrations(ctx context.Context, db *gorm.DB) error {
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}
	var sqlFiles []string
	for _, e := range entries {
		if !e.IsDir() && len(e.Name()) > 4 && e.Name()[len(e.Name())-4:] == ".sql" {
			sqlFiles = append(sqlFiles, e.Name())
		}
	}
	sort.Strings(sqlFiles)

	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("unwrap sql.DB for migrations: %w", err)
	}
	for _, name := range sqlFiles {
		raw, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", name, err)
		}
		if _, err := sqlDB.ExecContext(ctx, string(raw)); err != nil {
			return fmt.Errorf("execute migration %s: %w", name, err)
		}
	}
	return nil
}

// SeedDemoKeys 幂等写入两个演示 API Key（仅存 SHA-256 哈希，不存明文）。
func SeedDemoKeys(ctx context.Context, db *gorm.DB) error {
	seeds := []apiKeyModel{
		{
			TenantID:  "tenant-demo",
			Name:      "Demo Standard Key",
			KeyPrefix: domain.KeyDisplayPrefix(DemoStandardAPIKey),
			KeyHash:   domain.HashAPIKey(DemoStandardAPIKey),
			IsActive:  true,
		},
		{
			TenantID:  "tenant-tight",
			Name:      "Tight Quota Lab Key (RPM=3, TPM=600)",
			KeyPrefix: domain.KeyDisplayPrefix(DemoTightAPIKey),
			KeyHash:   domain.HashAPIKey(DemoTightAPIKey),
			IsActive:  true,
		},
	}
	return db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "key_hash"}},
			DoNothing: true,
		}).
		Create(&seeds).Error
}

// -----------------------------------------------------------------------------
// 自定义 slog GORM Logger（过滤正常 SQL 噪音，只记录错误和超过阈值的慢 SQL）
// -----------------------------------------------------------------------------

type slogGormLogger struct {
	log           *slog.Logger
	slowThreshold time.Duration
	level         gormlogger.LogLevel
}

func newSlogGormLogger(log *slog.Logger, slowThreshold time.Duration) gormlogger.Interface {
	return &slogGormLogger{
		log:           log,
		slowThreshold: slowThreshold,
		level:         gormlogger.Warn,
	}
}

func (l *slogGormLogger) LogMode(level gormlogger.LogLevel) gormlogger.Interface {
	cp := *l
	cp.level = level
	return &cp
}

func (l *slogGormLogger) Info(ctx context.Context, msg string, data ...any) {
	if l.level >= gormlogger.Info {
		l.log.InfoContext(ctx, fmt.Sprintf(msg, data...))
	}
}

func (l *slogGormLogger) Warn(ctx context.Context, msg string, data ...any) {
	if l.level >= gormlogger.Warn {
		l.log.WarnContext(ctx, fmt.Sprintf(msg, data...))
	}
}

func (l *slogGormLogger) Error(ctx context.Context, msg string, data ...any) {
	if l.level >= gormlogger.Error {
		l.log.ErrorContext(ctx, fmt.Sprintf(msg, data...))
	}
}

func (l *slogGormLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	if l.level <= gormlogger.Silent {
		return
	}
	elapsed := time.Since(begin)
	sqlText, rows := fc()

	switch {
	case err != nil && !errors.Is(err, gorm.ErrRecordNotFound) && l.level >= gormlogger.Error:
		l.log.ErrorContext(ctx, "gorm query error",
			"err", err,
			"elapsed_ms", elapsed.Milliseconds(),
			"rows", rows,
			"sql", sqlText,
		)
	case l.slowThreshold > 0 && elapsed > l.slowThreshold && l.level >= gormlogger.Warn:
		l.log.WarnContext(ctx, "gorm slow query",
			"elapsed_ms", elapsed.Milliseconds(),
			"rows", rows,
			"sql", sqlText,
		)
	}
}
