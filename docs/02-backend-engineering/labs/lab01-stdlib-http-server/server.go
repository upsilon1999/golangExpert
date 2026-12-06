package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ServerConfig 定义 HTTP 服务器的生产级超时与监听参数。
type ServerConfig struct {
	Addr              string
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
	RequestTimeout    time.Duration
	ShutdownTimeout   time.Duration
	MaxHeaderBytes    int
}

// DefaultServerConfig 返回符合 Stage 2 端口规划（:8080）的生产级默认配置。
func DefaultServerConfig() ServerConfig {
	return ServerConfig{
		Addr:              ":8080",
		ReadHeaderTimeout: 3 * time.Second,  // 防御 Slowloris 慢速请求头攻击
		ReadTimeout:       10 * time.Second, // 读完整请求头 + Body 上限
		WriteTimeout:      15 * time.Second, // 写完整响应上限（注意：若做长连接 SSE 需单独处理或用 ResponseController.SetWriteDeadline）
		IdleTimeout:       60 * time.Second, // HTTP/1.1 Keep-Alive 空闲连接存活时间
		RequestTimeout:    5 * time.Second,  // 单个请求的业务 Context 超时预算
		ShutdownTimeout:   10 * time.Second, // 优雅停机最多等待在途请求多久
		MaxHeaderBytes:    1 << 20,          // 限制请求头最大 1MB
	}
}

// Item 是演示用的商品资源模型。
type Item struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	PriceCent int64     `json:"price_cent"`
	CreatedAt time.Time `json:"created_at"`
}

// ItemStore 是一个并发安全的内存仓库（Stage 2B 会平滑替换为 PostgreSQL + pgx/sqlc）。
type ItemStore struct {
	mu    sync.RWMutex
	seq   int
	items map[string]Item
}

func NewItemStore() *ItemStore {
	s := &ItemStore{
		items: make(map[string]Item),
	}
	// 预置两条演示数据，方便启动后直接 curl.exe 测试 GET
	s.Create("Go 并发编程实战", 8900)
	s.Create("PostgreSQL 内核解析", 9900)
	return s
}

func (s *ItemStore) List() []Item {
	s.mu.RLock()
	defer s.mu.RUnlock()

	res := make([]Item, 0, len(s.items))
	for _, it := range s.items {
		res = append(res, it)
	}
	return res
}

func (s *ItemStore) Get(id string) (Item, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	it, ok := s.items[id]
	return it, ok
}

func (s *ItemStore) Create(name string, priceCent int64) Item {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.seq++
	id := fmt.Sprintf("item-%d", s.seq)
	it := Item{
		ID:        id,
		Name:      name,
		PriceCent: priceCent,
		CreatedAt: time.Now().UTC(),
	}
	s.items[id] = it
	return it
}

// NewMux 使用 Go 1.22+ 增强版标准库 http.ServeMux 注册全部 REST 路由。
func NewMux(store *ItemStore) *http.ServeMux {
	mux := http.NewServeMux()

	// 1. 探活接口：供 K8s / Docker / 负载均衡器检测服务健康状态
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "ok",
			"request_id": RequestIDFromContext(r.Context()),
		})
	})

	// 2. 获取商品列表
	mux.HandleFunc("GET /api/v1/items", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"items":      store.List(),
			"request_id": RequestIDFromContext(r.Context()),
		})
	})

	// 3. 创建商品：演示使用 http.MaxBytesReader 防止超大 Body 攻击与严格 JSON 校验
	mux.HandleFunc("POST /api/v1/items", func(w http.ResponseWriter, r *http.Request) {
		// 生产红线：限制单个请求 Body 最多读取 1MB，防止恶意超大 JSON 撑爆内存
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		defer r.Body.Close()

		var req struct {
			Name      string `json:"name"`
			PriceCent int64  `json:"price_cent"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":      "invalid JSON payload: " + err.Error(),
				"request_id": RequestIDFromContext(r.Context()),
			})
			return
		}
		req.Name = strings.TrimSpace(req.Name)
		if req.Name == "" || req.PriceCent <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":      "name must be non-empty and price_cent must be > 0",
				"request_id": RequestIDFromContext(r.Context()),
			})
			return
		}

		created := store.Create(req.Name, req.PriceCent)
		writeJSON(w, http.StatusCreated, map[string]any{
			"item":       created,
			"request_id": RequestIDFromContext(r.Context()),
		})
	})

	// 4. Go 1.22+ 原生路径参数匹配：GET /api/v1/items/{id}
	mux.HandleFunc("GET /api/v1/items/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		it, ok := store.Get(id)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{
				"error":      "item not found",
				"item_id":    id,
				"request_id": RequestIDFromContext(r.Context()),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"item":       it,
			"request_id": RequestIDFromContext(r.Context()),
		})
	})

	// 5. 模拟慢接口：用于演练请求超时取消（Context Deadline）与优雅停机（等待在途请求完成）
	// 支持查询参数 ?delay_ms=1500（默认 1500ms）
	mux.HandleFunc("GET /api/v1/slow", func(w http.ResponseWriter, r *http.Request) {
		delayMs := 1500
		if raw := r.URL.Query().Get("delay_ms"); raw != "" {
			if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 0 && parsed <= 30000 {
				delayMs = parsed
			}
		}

		timer := time.NewTimer(time.Duration(delayMs) * time.Millisecond)
		defer timer.Stop()

		select {
		case <-timer.C:
			writeJSON(w, http.StatusOK, map[string]any{
				"message":    "slow work completed cleanly",
				"delay_ms":   delayMs,
				"request_id": RequestIDFromContext(r.Context()),
			})
		case <-r.Context().Done():
			// 可能是：1) 请求超时中间件触发 DeadlineExceeded；2) 客户端主动断开连接 Canceled
			status := http.StatusGatewayTimeout
			if errors.Is(r.Context().Err(), context.Canceled) {
				status = 499 // Nginx 约定：Client Closed Request
			}
			writeJSON(w, status, map[string]any{
				"error":      "request aborted: " + r.Context().Err().Error(),
				"request_id": RequestIDFromContext(r.Context()),
			})
		}
	})

	// 6. 极简流式刷新演示：验证 statusRecorder 包装后依然保留 http.Flusher（Stage 4 SSE 基础）
	mux.HandleFunc("GET /api/v1/stream", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")

		for i := 1; i <= 3; i++ {
			select {
			case <-r.Context().Done():
				return
			default:
				fmt.Fprintf(w, "data: chunk-%d\n\n", i)
				if err := rc.Flush(); err != nil {
					return
				}
			}
		}
	})

	// 7. 故意触发 panic：验证 RecoveryMiddleware 兜底，不会击穿整个服务进程
	mux.HandleFunc("GET /api/v1/panic", func(w http.ResponseWriter, r *http.Request) {
		panic("simulated nil pointer or unexpected runtime bug")
	})

	return mux
}

// NewHandler 组装完整的洋葱中间件链 + 路由。
// 顺序至关重要：
// RequestID（最外层） -> AccessLog（记录所有请求含 panic 后的 500） -> Recovery（兜住业务 panic） -> Timeout -> Mux
func NewHandler(store *ItemStore, logger *slog.Logger, reqTimeout time.Duration) http.Handler {
	mux := NewMux(store)
	return Chain(
		mux,
		RequestIDMiddleware(),
		AccessLogMiddleware(logger),
		RecoveryMiddleware(logger),
		RequestTimeoutMiddleware(reqTimeout),
	)
}

// NewHTTPServer 构造带完整超时防护的生产级 *http.Server。
func NewHTTPServer(cfg ServerConfig, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    cfg.MaxHeaderBytes,
	}
}

// ServeWithGracefulShutdown 在指定 Listener 上启动服务，并在 ctx 取消（如收到 Ctrl+C / SIGTERM）时执行优雅停机。
// 使用显式 net.Listener 参数而不是直接 srv.ListenAndServe，方便单元测试传入 :0 随机端口零冲突测试！
func ServeWithGracefulShutdown(
	ctx context.Context,
	ln net.Listener,
	srv *http.Server,
	shutdownTimeout time.Duration,
	logger *slog.Logger,
) error {
	serveErrCh := make(chan error, 1)
	go func() {
		logger.Info("http_server_started", slog.String("addr", ln.Addr().String()))
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErrCh <- err
			return
		}
		serveErrCh <- nil
	}()

	select {
	case err := <-serveErrCh:
		// 服务在收到停机信号前就异常退出了（如端口被占用）
		return err
	case <-ctx.Done():
		logger.Info("graceful_shutdown_triggered",
			slog.Duration("timeout", shutdownTimeout),
		)
	}

	// 注意：此时外部 ctx 已经处于 Canceled 状态！
	// 必须基于 context.Background() 创建全新的停机超时预算，绝不能传已取消的 ctx！
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful_shutdown_forced_close", slog.String("error", err.Error()))
		_ = srv.Close()
		return fmt.Errorf("graceful shutdown failed: %w", err)
	}

	// 等待 Serve goroutine 彻底退出
	if err := <-serveErrCh; err != nil {
		return err
	}
	logger.Info("http_server_stopped_cleanly")
	return nil
}
