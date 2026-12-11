package lab03slowapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Order 表示大表中的一条订单主记录。
type Order struct {
	ID          int64
	UserID      int64
	Status      string
	AmountCents int64
	CreatedAt   int64 // Unix 毫秒时间戳
	RawPayload  string // 模拟大文本字段，说明 SELECT * 回表的代价
}

// OrderItem 表示订单商品明细（用于演示 N+1 查询 vs 批量 ANY($1) 查询）。
type OrderItem struct {
	ID      int64
	OrderID int64
	SKU     string
	Qty     int
}

// OrderView 是接口返回的聚合视图。
type OrderView struct {
	ID          int64
	Status      string
	AmountCents int64
	CreatedAt   int64
	Items       []OrderItem
}

// PageCursor 封装游标分页所需的复合锚点 (created_at, id)，防止同一毫秒多条记录平局漂移。
type PageCursor struct {
	CreatedAt int64 `json:"c"`
	ID        int64 `json:"i"`
}

// EncodeCursor 将游标编码为不透明 Base64URL 字符串（隐藏内部表结构）。
func EncodeCursor(c PageCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeCursor 解码不透明游标字符串。
func DecodeCursor(raw string) (PageCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return PageCursor{}, fmt.Errorf("invalid cursor encoding: %w", err)
	}
	var c PageCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return PageCursor{}, fmt.Errorf("invalid cursor payload: %w", err)
	}
	return c, nil
}

// StatEntry 模拟 PostgreSQL pg_stat_statements 的单条归一化 SQL 统计。
type StatEntry struct {
	QueryTemplate string
	Calls         int64
	TotalExecMs   float64
	MeanExecMs    float64
	RowsScanned   int64
	PagesRead     int64
}

// StatCollector 模拟 pg_stat_statements 视图，按 total_exec_time DESC 输出 Top 慢 SQL。
type StatCollector struct {
	mu      sync.Mutex
	entries map[string]*StatEntry
}

// NewStatCollector 创建统计器。
func NewStatCollector() *StatCollector {
	return &StatCollector{entries: make(map[string]*StatEntry)}
}

// Record 记录一次 SQL 执行统计。
func (s *StatCollector) Record(template string, dur time.Duration, rowsScanned, pagesRead int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[template]
	if !ok {
		e = &StatEntry{QueryTemplate: template}
		s.entries[template] = e
	}
	ms := float64(dur.Microseconds()) / 1000.0
	e.Calls++
	e.TotalExecMs += ms
	e.MeanExecMs = e.TotalExecMs / float64(e.Calls)
	e.RowsScanned += rowsScanned
	e.PagesRead += pagesRead
}

// TopByTotalTime 按累计耗时（total_exec_time DESC）返回 Top N SQL。
func (s *StatCollector) TopByTotalTime(limit int) []StatEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]StatEntry, 0, len(s.entries))
	for _, e := range s.entries {
		list = append(list, *e)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].TotalExecMs > list[j].TotalExecMs
	})
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	return list
}

// coveringEntry 模拟 PostgreSQL 联合覆盖索引叶子节点：
// CREATE INDEX idx_orders_user_status_created_cov
//   ON orders (user_id, status, created_at DESC, id DESC)
//   INCLUDE (amount_cents);
type coveringEntry struct {
	UserID      int64
	Status      string
	CreatedAt   int64
	ID          int64
	AmountCents int64
}

// MockOrderDB 模拟包含大表与索引的 PostgreSQL 存储层，精确量化扫描行数、8KB 页读取数、回表数与 SQL 往返次数。
type MockOrderDB struct {
	orders        []Order
	itemsByOrder  map[int64][]OrderItem
	coveringIndex []coveringEntry // 已按 (user_id ASC, status ASC, created_at DESC, id DESC) 有序排列
	Stats         *StatCollector
}

// NewMockOrderDB 构造高仿真大表数据集（默认建议 120,000+ 行，使 SeqScan vs CoveringIndex 差距立竿见影）。
func NewMockOrderDB(totalOrders int) *MockOrderDB {
	orders := make([]Order, totalOrders)
	items := make(map[int64][]OrderItem, totalOrders)
	idx := make([]coveringEntry, totalOrders)

	baseTS := int64(1735689600000) // 2025-01-01 00:00:00 UTC (ms)
	statuses := []string{"paid", "paid", "pending", "cancelled"}

	for i := 0; i < totalOrders; i++ {
		id := int64(i + 1)
		// 让 user_id=42 拥有海量订单（约占总表 25%），方便构造真实深分页场景
		var userID int64
		if i%4 == 0 {
			userID = 42
		} else {
			userID = int64((i % 500) + 1)
			if userID == 42 {
				userID = 43
			}
		}
		status := statuses[i%len(statuses)]
		// 故意让相邻两单共享同一毫秒时间戳，验证 (created_at, id) 复合游标能消除平局漂移！
		ts := baseTS + int64(i/2)*1000
		amt := int64(1990 + (i%50)*100)

		orders[i] = Order{
			ID:          id,
			UserID:      userID,
			Status:      status,
			AmountCents: amt,
			CreatedAt:   ts,
			RawPayload:  "padding-json-metadata-for-heap-row-width",
		}
		idx[i] = coveringEntry{
			UserID:      userID,
			Status:      status,
			CreatedAt:   ts,
			ID:          id,
			AmountCents: amt,
		}
		items[id] = []OrderItem{
			{ID: id*10 + 1, OrderID: id, SKU: fmt.Sprintf("SKU-%04d", i%300), Qty: 1 + (i % 3)},
			{ID: id*10 + 2, OrderID: id, SKU: fmt.Sprintf("SKU-%04d", (i+7)%300), Qty: 1},
		}
	}

	sort.Slice(idx, func(i, j int) bool {
		a, b := idx[i], idx[j]
		if a.UserID != b.UserID {
			return a.UserID < b.UserID
		}
		if a.Status != b.Status {
			return a.Status < b.Status
		}
		if a.CreatedAt != b.CreatedAt {
			return a.CreatedAt > b.CreatedAt
		}
		return a.ID > b.ID
	})

	return &MockOrderDB{
		orders:        orders,
		itemsByOrder:  items,
		coveringIndex: idx,
		Stats:         NewStatCollector(),
	}
}

// APIDiagnosticMetrics 记录单次接口请求的完整诊断证据。
type APIDiagnosticMetrics struct {
	PlanType      string
	SQLQueries    int
	RowsScanned   int64
	PagesRead     int64 // 折合 PostgreSQL 8KB shared buffers 读取页数
	HeapFetches   int64
	Elapsed       time.Duration
	ReturnedCount int
	NextCursor    string
}

// ListOrdersBuggy 复现线上最惨烈的“四大慢因叠加”接口：
// 1. 无合适覆盖索引 + SELECT * 全表顺序扫描（Seq Scan）；
// 2. 深分页 LIMIT $1 OFFSET $2（即使排完序也必须先扫完并扔掉前 offset 行）；
// 3. 顺手跑一条精确全表 SELECT COUNT(*)；
// 4. 拿到 20 条订单后，在 for 循环里逐条查 order_items，触发 N+1 SQL 爆炸（1 + 1 + 20 = 22 次 DB RTT）！
func (db *MockOrderDB) ListOrdersBuggy(userID int64, status string, offset, limit int) ([]OrderView, int, APIDiagnosticMetrics) {
	totalStart := time.Now()
	const rowsPerHeapPage = 40 // 约 200B/行 -> 8KB/页约存 40 行

	// SQL #1: 全表顺序扫描 + 过滤 + 内存排序 + 深 OFFSET
	q1Start := time.Now()
	matched := make([]Order, 0, 1024)
	for _, o := range db.orders {
		if o.UserID == userID && o.Status == status {
			matched = append(matched, o)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].CreatedAt != matched[j].CreatedAt {
			return matched[i].CreatedAt > matched[j].CreatedAt
		}
		return matched[i].ID > matched[j].ID
	})
	pageOrders := []Order{}
	if offset < len(matched) {
		end := offset + limit
		if end > len(matched) {
			end = len(matched)
		}
		pageOrders = matched[offset:end]
	}
	q1Pages := int64(len(db.orders)/rowsPerHeapPage + 1)
	db.Stats.Record(
		"SELECT * FROM orders WHERE user_id=$1 AND status=$2 ORDER BY created_at DESC, id DESC LIMIT $3 OFFSET $4",
		time.Since(q1Start), int64(len(db.orders)), q1Pages,
	)

	// SQL #2: 顺手查一次全表精确 COUNT(*)
	q2Start := time.Now()
	totalCount := 0
	for _, o := range db.orders {
		if o.UserID == userID && o.Status == status {
			totalCount++
		}
	}
	db.Stats.Record(
		"SELECT COUNT(*) FROM orders WHERE user_id=$1 AND status=$2",
		time.Since(q2Start), int64(len(db.orders)), q1Pages,
	)

	// SQL #3 ~ #(2+N): 经典 N+1 查询！for 循环里逐条查明细，每次产生一次 DB 网络 RTT（这里用极短计算模拟，真实跨网络每次约 0.5~2ms）
	views := make([]OrderView, 0, len(pageOrders))
	var nPlusOnePages int64
	for _, o := range pageOrders {
		qiStart := time.Now()
		// 模拟每次单条查询的索引查找 + 极小开销
		items := append([]OrderItem(nil), db.itemsByOrder[o.ID]...)
		nPlusOnePages += 3
		db.Stats.Record(
			"SELECT id, order_id, sku, qty FROM order_items WHERE order_id=$1",
			time.Since(qiStart)+150*time.Microsecond, int64(len(items)), 3,
		)
		views = append(views, OrderView{
			ID:          o.ID,
			Status:      o.Status,
			AmountCents: o.AmountCents,
			CreatedAt:   o.CreatedAt,
			Items:       items,
		})
	}

	return views, totalCount, APIDiagnosticMetrics{
		PlanType:      "Seq Scan + Sort + Deep OFFSET + COUNT(*) + N+1",
		SQLQueries:    2 + len(pageOrders),
		RowsScanned:   int64(len(db.orders))*2 + int64(len(pageOrders)*2),
		PagesRead:     q1Pages*2 + nPlusOnePages,
		HeapFetches:   int64(len(matched)),
		Elapsed:       time.Since(totalStart),
		ReturnedCount: len(views),
	}
}

// ListOrdersFixed 生产级系统优化版：
// 1. 联合覆盖索引 (user_id, status, created_at DESC, id DESC) INCLUDE (amount_cents) -> Index Only Scan, Heap Fetches = 0；
// 2. 游标分页 Keyset Pagination: (created_at, id) < ($3, $4) -> 二分直达目标页，无论翻到第几万页都恒定 O(log N + limit)；
// 3. 移除昂贵的全表精确 COUNT(*)，多查 limit+1 行判断 has_more；
// 4. 消灭 N+1：一次 `SELECT ... FROM order_items WHERE order_id = ANY($1)` 批量取回全部明细并在 Go 内存组装！
func (db *MockOrderDB) ListOrdersFixed(userID int64, status string, cursorRaw string, limit int) ([]OrderView, bool, APIDiagnosticMetrics, error) {
	totalStart := time.Now()

	var (
		hasCursor bool
		cursor    PageCursor
		err       error
	)
	if cursorRaw != "" {
		cursor, err = DecodeCursor(cursorRaw)
		if err != nil {
			return nil, false, APIDiagnosticMetrics{}, err
		}
		hasCursor = true
	}

	// SQL #1: Index Only Scan + Keyset Pagination（通过 B-Tree 二分查找精准定位起点）
	q1Start := time.Now()
	pos := sort.Search(len(db.coveringIndex), func(i int) bool {
		e := db.coveringIndex[i]
		if e.UserID != userID {
			return e.UserID > userID
		}
		if e.Status != status {
			return e.Status > status
		}
		if !hasCursor {
			return true
		}
		if e.CreatedAt != cursor.CreatedAt {
			return e.CreatedAt < cursor.CreatedAt
		}
		return e.ID < cursor.ID
	})

	fetched := make([]coveringEntry, 0, limit+1)
	for i := pos; i < len(db.coveringIndex) && len(fetched) < limit+1; i++ {
		e := db.coveringIndex[i]
		if e.UserID != userID || e.Status != status {
			break
		}
		fetched = append(fetched, e)
	}
	hasMore := len(fetched) > limit
	if hasMore {
		fetched = fetched[:limit]
	}

	// B-Tree 3 层树高寻址 + 1~2 个叶子页 = 仅约 4~5 个 8KB Buffer 页，Heap Fetches = 0！
	q1Pages := int64(4)
	db.Stats.Record(
		"SELECT id, status, amount_cents, created_at FROM orders WHERE user_id=$1 AND status=$2 AND (created_at, id) < ($3, $4) ORDER BY created_at DESC, id DESC LIMIT $5",
		time.Since(q1Start), int64(len(fetched)+1), q1Pages,
	)

	// SQL #2: 消灭 N+1！一次性 WHERE order_id = ANY($1) 批量取回明细
	q2Start := time.Now()
	batchItems := make(map[int64][]OrderItem, len(fetched))
	var itemRows int64
	for _, e := range fetched {
		list := db.itemsByOrder[e.ID]
		batchItems[e.ID] = append([]OrderItem(nil), list...)
		itemRows += int64(len(list))
	}
	q2Pages := int64(4)
	db.Stats.Record(
		"SELECT id, order_id, sku, qty FROM order_items WHERE order_id = ANY($1)",
		time.Since(q2Start), itemRows, q2Pages,
	)

	views := make([]OrderView, 0, len(fetched))
	for _, e := range fetched {
		views = append(views, OrderView{
			ID:          e.ID,
			Status:      e.Status,
			AmountCents: e.AmountCents,
			CreatedAt:   e.CreatedAt,
			Items:       batchItems[e.ID],
		})
	}

	nextCursor := ""
	if hasMore && len(fetched) > 0 {
		last := fetched[len(fetched)-1]
		nextCursor = EncodeCursor(PageCursor{CreatedAt: last.CreatedAt, ID: last.ID})
	}

	return views, hasMore, APIDiagnosticMetrics{
		PlanType:      "Index Only Scan (INCLUDE) + Keyset Cursor + Batch ANY($1)",
		SQLQueries:    2,
		RowsScanned:   int64(len(fetched)+1) + itemRows,
		PagesRead:     q1Pages + q2Pages,
		HeapFetches:   0,
		Elapsed:       time.Since(totalStart),
		ReturnedCount: len(views),
		NextCursor:    nextCursor,
	}, nil
}

// FindCursorAtOffset 辅助函数：找到第 offset 行之前的锚点游标，用于同页对比 OFFSET 与 Keyset 结果 100% 一致。
func (db *MockOrderDB) FindCursorAtOffset(userID int64, status string, offset int) string {
	if offset <= 0 {
		return ""
	}
	pos := sort.Search(len(db.coveringIndex), func(i int) bool {
		e := db.coveringIndex[i]
		if e.UserID != userID {
			return e.UserID > userID
		}
		return e.Status >= status
	})
	anchorIdx := pos + offset - 1
	if anchorIdx >= len(db.coveringIndex) {
		return ""
	}
	anchor := db.coveringIndex[anchorIdx]
	return EncodeCursor(PageCursor{CreatedAt: anchor.CreatedAt, ID: anchor.ID})
}
