package sqlc

import "context"

const insertOutboxEvent = `
INSERT INTO outbox_events (
    event_id, aggregate_type, aggregate_id, topic, partition_key, payload, trace_parent, status
)
VALUES ($1, $2, $3, $4, $5, $6, $7, 'PENDING')
RETURNING id, event_id, aggregate_type, aggregate_id, topic, partition_key, payload, trace_parent, status, retry_count, last_error, next_retry_at, sent_at, created_at, updated_at
`

type InsertOutboxEventParams struct {
	EventID       string `json:"event_id"`
	AggregateType string `json:"aggregate_type"`
	AggregateID   string `json:"aggregate_id"`
	Topic         string `json:"topic"`
	PartitionKey  string `json:"partition_key"`
	Payload       []byte `json:"payload"`
	TraceParent   string `json:"trace_parent"`
}

func (q *Queries) InsertOutboxEvent(ctx context.Context, arg InsertOutboxEventParams) (OutboxEvent, error) {
	row := q.db.QueryRow(ctx, insertOutboxEvent,
		arg.EventID, arg.AggregateType, arg.AggregateID, arg.Topic,
		arg.PartitionKey, arg.Payload, arg.TraceParent,
	)
	var i OutboxEvent
	err := row.Scan(
		&i.ID, &i.EventID, &i.AggregateType, &i.AggregateID, &i.Topic, &i.PartitionKey,
		&i.Payload, &i.TraceParent, &i.Status, &i.RetryCount, &i.LastError,
		&i.NextRetryAt, &i.SentAt, &i.CreatedAt, &i.UpdatedAt,
	)
	return i, err
}

const claimOutboxBatch = `
WITH picked AS (
    SELECT id
    FROM outbox_events
    WHERE (status = 'PENDING' AND next_retry_at <= NOW())
       OR (status = 'PROCESSING' AND updated_at < NOW() - INTERVAL '30 seconds')
    ORDER BY id ASC
    LIMIT $1
    FOR UPDATE SKIP LOCKED
)
UPDATE outbox_events o
SET status = 'PROCESSING',
    updated_at = NOW()
FROM picked
WHERE o.id = picked.id
RETURNING o.id, o.event_id, o.aggregate_type, o.aggregate_id, o.topic, o.partition_key, o.payload, o.trace_parent, o.status, o.retry_count, o.last_error, o.next_retry_at, o.sent_at, o.created_at, o.updated_at
`

func (q *Queries) ClaimOutboxBatch(ctx context.Context, limit int32) ([]OutboxEvent, error) {
	rows, err := q.db.Query(ctx, claimOutboxBatch, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []OutboxEvent{}
	for rows.Next() {
		var i OutboxEvent
		if err := rows.Scan(
			&i.ID, &i.EventID, &i.AggregateType, &i.AggregateID, &i.Topic, &i.PartitionKey,
			&i.Payload, &i.TraceParent, &i.Status, &i.RetryCount, &i.LastError,
			&i.NextRetryAt, &i.SentAt, &i.CreatedAt, &i.UpdatedAt,
		); err != nil {
			return nil, err
		}
		items = append(items, i)
	}
	return items, rows.Err()
}

func (q *Queries) MarkOutboxSent(ctx context.Context, id int64) error {
	_, err := q.db.Exec(ctx, `
UPDATE outbox_events
SET status = 'SENT', sent_at = NOW(), last_error = '', updated_at = NOW()
WHERE id = $1`, id)
	return err
}

func (q *Queries) MarkOutboxRetry(ctx context.Context, arg MarkOutboxRetryParams) error {
	_, err := q.db.Exec(ctx, `
UPDATE outbox_events
SET status = 'PENDING', retry_count = retry_count + 1, last_error = $2, next_retry_at = $3, updated_at = NOW()
WHERE id = $1`, arg.ID, arg.LastError, arg.NextRetryAt)
	return err
}

func (q *Queries) MarkOutboxDead(ctx context.Context, arg MarkOutboxDeadParams) error {
	_, err := q.db.Exec(ctx, `
UPDATE outbox_events
SET status = 'DEAD', retry_count = retry_count + 1, last_error = $2, updated_at = NOW()
WHERE id = $1`, arg.ID, arg.LastError)
	return err
}

const getOutboxStatsByProduct = `
SELECT
    COUNT(*) FILTER (WHERE status IN ('PENDING', 'PROCESSING'))::bigint AS pending_count,
    COUNT(*) FILTER (WHERE status = 'SENT')::bigint AS sent_count,
    COUNT(*) FILTER (WHERE status = 'DEAD')::bigint AS dead_count
FROM outbox_events
WHERE partition_key = $1
`

type GetOutboxStatsByProductRow struct {
	PendingCount int64 `json:"pending_count"`
	SentCount    int64 `json:"sent_count"`
	DeadCount    int64 `json:"dead_count"`
}

func (q *Queries) GetOutboxStatsByProduct(ctx context.Context, partitionKey string) (GetOutboxStatsByProductRow, error) {
	row := q.db.QueryRow(ctx, getOutboxStatsByProduct, partitionKey)
	var i GetOutboxStatsByProductRow
	err := row.Scan(&i.PendingCount, &i.SentCount, &i.DeadCount)
	return i, err
}

func (q *Queries) CountAllPendingOutbox(ctx context.Context) (int64, error) {
	row := q.db.QueryRow(ctx, `SELECT COUNT(*)::bigint FROM outbox_events WHERE status IN ('PENDING', 'PROCESSING')`)
	var n int64
	err := row.Scan(&n)
	return n, err
}

type InsertConsumedEventParams struct {
	EventID       string `json:"event_id"`
	ConsumerGroup string `json:"consumer_group"`
	OrderNo       string `json:"order_no"`
	ProductID     int64  `json:"product_id"`
	ResultStatus  string `json:"result_status"`
}

func (q *Queries) InsertConsumedEvent(ctx context.Context, arg InsertConsumedEventParams) (int64, error) {
	tag, err := q.db.Exec(ctx, `
INSERT INTO consumed_events (event_id, consumer_group, order_no, product_id, result_status)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (event_id) DO NOTHING`,
		arg.EventID, arg.ConsumerGroup, arg.OrderNo, arg.ProductID, arg.ResultStatus,
	)
	return tag.RowsAffected(), err
}

func (q *Queries) IsEventConsumed(ctx context.Context, eventID string) (bool, error) {
	row := q.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM consumed_events WHERE event_id = $1)::boolean`, eventID)
	var exists bool
	err := row.Scan(&exists)
	return exists, err
}

func (q *Queries) CountConsumedEventsByProduct(ctx context.Context, productID int64) (int64, error) {
	row := q.db.QueryRow(ctx, `SELECT COUNT(*)::bigint FROM consumed_events WHERE product_id = $1`, productID)
	var n int64
	err := row.Scan(&n)
	return n, err
}
