-- name: InsertOutboxEvent :one
INSERT INTO outbox_events (
    event_id,
    aggregate_type,
    aggregate_id,
    topic,
    partition_key,
    payload,
    trace_parent,
    status
)
VALUES ($1, $2, $3, $4, $5, $6, $7, 'PENDING')
RETURNING id, event_id, aggregate_type, aggregate_id, topic, partition_key, payload, trace_parent, status, retry_count, last_error, next_retry_at, sent_at, created_at, updated_at;

-- name: ClaimOutboxBatch :many
-- 使用 FOR UPDATE SKIP LOCKED 支持多 Relay 实例水平扩展且零锁冲突；
-- 同时自动回收因进程崩溃滞留超过 30 秒的 PROCESSING 记录（崩溃恢复）。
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
RETURNING o.id, o.event_id, o.aggregate_type, o.aggregate_id, o.topic, o.partition_key, o.payload, o.trace_parent, o.status, o.retry_count, o.last_error, o.next_retry_at, o.sent_at, o.created_at, o.updated_at;

-- name: MarkOutboxSent :exec
UPDATE outbox_events
SET status = 'SENT',
    sent_at = NOW(),
    last_error = '',
    updated_at = NOW()
WHERE id = $1;

-- name: MarkOutboxRetry :exec
UPDATE outbox_events
SET status = 'PENDING',
    retry_count = retry_count + 1,
    last_error = $2,
    next_retry_at = $3,
    updated_at = NOW()
WHERE id = $1;

-- name: MarkOutboxDead :exec
UPDATE outbox_events
SET status = 'DEAD',
    retry_count = retry_count + 1,
    last_error = $2,
    updated_at = NOW()
WHERE id = $1;

-- name: GetOutboxStatsByProduct :one
SELECT
    COUNT(*) FILTER (WHERE status IN ('PENDING', 'PROCESSING'))::bigint AS pending_count,
    COUNT(*) FILTER (WHERE status = 'SENT')::bigint AS sent_count,
    COUNT(*) FILTER (WHERE status = 'DEAD')::bigint AS dead_count
FROM outbox_events
WHERE partition_key = $1;

-- name: CountAllPendingOutbox :one
SELECT COUNT(*)::bigint
FROM outbox_events
WHERE status IN ('PENDING', 'PROCESSING');

-- name: InsertConsumedEvent :execrows
-- 消费者幂等去重表写入：冲突时返回 0 行，绝不抛错中断批量流。
INSERT INTO consumed_events (event_id, consumer_group, order_no, product_id, result_status)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (event_id) DO NOTHING;

-- name: IsEventConsumed :one
SELECT EXISTS(SELECT 1 FROM consumed_events WHERE event_id = $1)::boolean;

-- name: CountConsumedEventsByProduct :one
SELECT COUNT(*)::bigint
FROM consumed_events
WHERE product_id = $1;
