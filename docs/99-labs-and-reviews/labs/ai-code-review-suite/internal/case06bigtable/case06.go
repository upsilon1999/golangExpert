package case06bigtable

import (
	"slices"
	"sort"
)

type OrderRow struct {
	ID        int64
	UserID    int64
	CreatedAt int64
	Amount    int64
}

type OrderItem struct {
	OrderID int64
	SKU     string
}

type OrderWithItems struct {
	Order OrderRow
	Items []OrderItem
}

// SimulatedBigTable 模拟按 (CreatedAt DESC, ID DESC) 建立联合索引的 10 万行订单表，
// 精确统计扫描行数（RowsScanned）与数据库往返次数（QueryCount）。
type SimulatedBigTable struct {
	// orders 已按 (CreatedAt DESC, ID DESC) 倒序排列，等价于 B-Tree 联合索引顺序
	orders []OrderRow
	items  map[int64][]OrderItem
}

func NewSimulatedBigTable(totalOrders int) *SimulatedBigTable {
	orders := make([]OrderRow, totalOrders)
	items := make(map[int64][]OrderItem, totalOrders)
	for i := range totalOrders {
		id := int64(totalOrders - i)
		orders[i] = OrderRow{
			ID:        id,
			UserID:    1001,
			CreatedAt: 1700000000 + id,
			Amount:    9900,
		}
		items[id] = []OrderItem{{OrderID: id, SKU: "SKU-PRO"}}
	}
	return &SimulatedBigTable{orders: orders, items: items}
}

type PageMetrics struct {
	RowsReturned int
	RowsScanned  int
	QueryCount   int
	HasMore      bool
}

// BuggyListOrdersPage 还原 AI 写的管理后台分页接口：
// 1. 深分页 OFFSET 90000 LIMIT 20：必须先空扫并丢弃前 90000 行；
// 2. 盲目执行精确 COUNT(*)：再全表扫一遍 100000 行；
// 3. 拿到 20 条订单后在 for 循环里逐条查明细（N+1 查询 = 1 + 1 + 20 = 22 次 DB RTT！）。
func (t *SimulatedBigTable) BuggyListOrdersPage(offset, limit int) ([]OrderWithItems, int, PageMetrics) {
	m := PageMetrics{}

	// 查询 1：盲目精确 COUNT(*) 扫描全部索引/表
	m.QueryCount++
	total := len(t.orders)
	m.RowsScanned += total

	// 查询 2：深分页 OFFSET，必须逐行跳过前 offset 行
	m.QueryCount++
	if offset >= len(t.orders) {
		return nil, total, m
	}
	end := min(offset+limit, len(t.orders))
	m.RowsScanned += end // OFFSET + LIMIT 全部需要扫描并丢弃前 offset 行
	pageOrders := t.orders[offset:end]

	// 查询 3 ~ 22：循环内 N+1 查子表！
	out := make([]OrderWithItems, 0, len(pageOrders))
	for _, o := range pageOrders {
		m.QueryCount++
		it := t.items[o.ID]
		m.RowsScanned += len(it)
		out = append(out, OrderWithItems{Order: o, Items: it})
	}
	m.RowsReturned = len(out)
	m.HasMore = end < len(t.orders)
	return out, total, m
}

// FixedListOrdersKeyset 生产级修复：
// 1. Keyset 游标分页 WHERE (created_at, id) < ($1, $2) LIMIT limit+1，B-Tree 二分直接定位起点，只扫 limit+1 行；
// 2. 用 LIMIT+1 探测 hasMore 替代昂贵的精确 COUNT(*)；
// 3. 收集订单 ID 切片后 1 次 WHERE order_id = ANY($1) 批量取回全部明细（彻底消除 N+1，恒定 2 次查询）。
func (t *SimulatedBigTable) FixedListOrdersKeyset(cursorCreatedAt, cursorID int64, limit int) ([]OrderWithItems, PageMetrics) {
	m := PageMetrics{}

	// 查询 1：利用 B-Tree 索引二分定位游标之后的第一行，仅扫描 limit+1 行
	m.QueryCount++
	startIdx := 0
	if cursorID > 0 {
		startIdx = sort.Search(len(t.orders), func(i int) bool {
			o := t.orders[i]
			return o.CreatedAt < cursorCreatedAt || (o.CreatedAt == cursorCreatedAt && o.ID < cursorID)
		})
	}
	end := min(startIdx+limit+1, len(t.orders))
	fetched := t.orders[startIdx:end]
	m.RowsScanned += len(fetched)

	hasMore := len(fetched) > limit
	if hasMore {
		fetched = fetched[:limit]
	}

	// 查询 2：1 次批量 ANY($1) 查询取回全部子项
	m.QueryCount++
	ids := make([]int64, len(fetched))
	for i, o := range fetched {
		ids[i] = o.ID
	}
	itemsByOrder := make(map[int64][]OrderItem, len(ids))
	for _, id := range ids {
		it := t.items[id]
		itemsByOrder[id] = it
		m.RowsScanned += len(it)
	}

	out := make([]OrderWithItems, 0, len(fetched))
	for _, o := range fetched {
		out = append(out, OrderWithItems{Order: o, Items: itemsByOrder[o.ID]})
	}
	m.RowsReturned = len(out)
	m.HasMore = hasMore
	return out, m
}

// BuggyExportAllInMemory 还原 AI 一次性 CollectRows 把 10 万行全加载到内存，极易 OOMKill。
func (t *SimulatedBigTable) BuggyExportAllInMemory() (peakBufferedRows int) {
	all := slices.Clone(t.orders)
	return len(all)
}

// FixedExportStreaming 生产级修复：按 Keyset 游标每次仅缓存 batchSize 行并流式写出，内存 O(batchSize)。
func (t *SimulatedBigTable) FixedExportStreaming(batchSize int, sink func(batch []OrderRow)) (peakBufferedRows int, totalExported int) {
	if batchSize <= 0 {
		batchSize = 500
	}
	var cursorCreatedAt, cursorID int64
	for {
		startIdx := 0
		if cursorID > 0 {
			startIdx = sort.Search(len(t.orders), func(i int) bool {
				o := t.orders[i]
				return o.CreatedAt < cursorCreatedAt || (o.CreatedAt == cursorCreatedAt && o.ID < cursorID)
			})
		}
		if startIdx >= len(t.orders) {
			break
		}
		end := min(startIdx+batchSize, len(t.orders))
		batch := t.orders[startIdx:end]
		if len(batch) > peakBufferedRows {
			peakBufferedRows = len(batch)
		}
		sink(batch)
		totalExported += len(batch)
		last := batch[len(batch)-1]
		cursorCreatedAt, cursorID = last.CreatedAt, last.ID
	}
	return peakBufferedRows, totalExported
}

type Summary struct {
	BuggyRowsScanned     int
	BuggyQueryCount      int
	FixedRowsScanned     int
	FixedQueryCount      int
	BuggyExportPeakRows  int
	FixedExportPeakRows  int
	FixedExportTotalRows int
}

func RunDemo() Summary {
	tbl := NewSimulatedBigTable(100_000)

	// 翻到第 4501 页（OFFSET 90000，每页 20 条）
	_, _, buggyMetrics := tbl.BuggyListOrdersPage(90_000, 20)

	// 同一位置（第 90000 行作为上一页末尾游标）用 Keyset 游标翻下一页
	prev := tbl.orders[89_999]
	_, fixedMetrics := tbl.FixedListOrdersKeyset(prev.CreatedAt, prev.ID, 20)

	buggyPeak := tbl.BuggyExportAllInMemory()
	fixedPeak, exported := tbl.FixedExportStreaming(1000, func([]OrderRow) {})

	return Summary{
		BuggyRowsScanned:     buggyMetrics.RowsScanned,
		BuggyQueryCount:      buggyMetrics.QueryCount,
		FixedRowsScanned:     fixedMetrics.RowsScanned,
		FixedQueryCount:      fixedMetrics.QueryCount,
		BuggyExportPeakRows:  buggyPeak,
		FixedExportPeakRows:  fixedPeak,
		FixedExportTotalRows: exported,
	}
}
