package gormrepo

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/google/uuid"
)

// TestPhaseBRAGAndAgentPostgresIntegration 在本机 Docker PostgreSQL (pgvector) 在线时真实验证：
// 1. 002_rag_and_agent.sql 迁移与 vector 扩展；
// 2. pgvector HNSW + tsvector GIN 单 SQL CTE RRF 混合检索 + 多租户严格隔离；
// 3. Agent 乐观锁 CAS、租约防双抢、步骤幂等落库与工单幂等创建。
func TestPhaseBRAGAndAgentPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("AETHERGATE_PG_DSN")
	if dsn == "" {
		dsn = "postgres://postgres:postgres@127.0.0.1:5432/aethergate?sslmode=disable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	db, err := OpenDB(ctx, dsn, nil)
	if err != nil {
		t.Skipf("PostgreSQL not reachable locally, skipping Phase B integration test: %v", err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()

	if err := RunMigrations(ctx, db); err != nil {
		t.Fatalf("RunMigrations failed: %v", err)
	}

	ragRepo := NewRAGRepo(db)
	agentRepo := NewAgentRepo(db)

	// 1. 测试 RAG 文档幂等写入、切片事务替换与 pgvector+tsvector RRF 混合检索
	uniqueTag := uuid.NewString()[:8]
	docID := "doc-it-" + uniqueTag
	doc := domain.KnowledgeDocument{
		ID:          docID,
		TenantID:    "tenant-demo",
		Title:       "pgvector 集成测试 " + uniqueTag,
		Source:      "integration-test",
		Content:     "错误码 ERR_PGV_" + uniqueTag + " 必须使用 vector_cosine_ops 索引。",
		ContentHash: domain.HashDocumentContent("pgvector 集成测试 "+uniqueTag, "body-"+uniqueTag),
		Status:      domain.DocStatusPending,
	}
	saved, created, err := ragRepo.CreateOrGetDocument(ctx, doc)
	if err != nil || !created {
		t.Fatalf("CreateOrGetDocument failed: created=%v err=%v", created, err)
	}
	defer func() {
		_ = db.Exec("DELETE FROM knowledge_documents WHERE id = ?", saved.ID).Error
	}()

	vec := make([]float32, 384)
	vec[0] = 1.0
	if err := ragRepo.ReplaceDocumentChunks(ctx, saved.ID, []domain.DocumentChunk{
		{
			DocumentID:   saved.ID,
			TenantID:     "tenant-demo",
			ChunkIndex:   0,
			SectionTitle: "错误码说明",
			Content:      doc.Content,
			SearchText:   "err_pgv_" + uniqueTag + " vector_cosine_ops 索引",
			TokenCount:   24,
			Embedding:    vec,
		},
	}); err != nil {
		t.Fatalf("ReplaceDocumentChunks failed: %v", err)
	}

	// 使用含口语多余词（"怎么修复"）的自然语言+错误码混合查询，验证 OR tsquery 不会像 plainto_tsquery 一样误判 0 命中！
	hits, err := ragRepo.HybridSearch(ctx, domain.HybridSearchQuery{
		TenantID:       "tenant-demo",
		QueryText:      "ERR_PGV_" + uniqueTag + " 怎么修复",
		SearchText:     "err_pgv_" + uniqueTag + " 怎 怎么 么 修复",
		QueryEmbedding: vec,
		TopK:           3,
		RRFK:           60,
		VectorWeight:   1.0,
		FullTextWeight: 1.0,
	})
	if err != nil || len(hits) == 0 || hits[0].DocumentID != saved.ID || hits[0].FullTextRank == 0 || hits[0].VectorRank == 0 {
		t.Fatalf("pgvector RRF hybrid search mismatch (both vector_rank and fulltext_rank must be > 0): hits=%+v err=%v", hits, err)
	}

	// 验证租户隔离：tenant-tight 绝对检索不到 tenant-demo 的切片
	otherHits, err := ragRepo.HybridSearch(ctx, domain.HybridSearchQuery{
		TenantID:       "tenant-tight",
		QueryText:      "ERR_PGV_" + uniqueTag,
		SearchText:     "err_pgv_" + uniqueTag,
		QueryEmbedding: vec,
		TopK:           3,
		RRFK:           60,
	})
	if err != nil {
		t.Fatalf("tenant isolation query err: %v", err)
	}
	for _, h := range otherHits {
		if h.DocumentID == saved.ID {
			t.Fatalf("CRITICAL: tenant-tight saw tenant-demo document %s!", saved.ID)
		}
	}

	// 2. 测试 Agent 乐观锁抢租约、版本冲突检测、步骤幂等与工单幂等
	runID := "run-it-" + uniqueTag
	createdRun, err := agentRepo.CreateRun(ctx, domain.AgentRun{
		ID:             runID,
		TenantID:       "tenant-demo",
		Goal:           "pg integration goal",
		Model:          "gpt-4o-mini",
		Status:         domain.AgentStatusPending,
		MaxSteps:       5,
		MaxTotalTokens: 5000,
		TimeoutSec:     60,
	})
	if err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}
	defer func() {
		_ = db.Exec("DELETE FROM agent_runs WHERE id = ?", runID).Error
	}()

	claimed, err := agentRepo.ClaimRunLease(ctx, createdRun.ID, "w-a", 30*time.Second)
	if err != nil || claimed.Version != 2 || claimed.Status != domain.AgentStatusRunning {
		t.Fatalf("ClaimRunLease failed: %+v err=%v", claimed, err)
	}
	// 第二个 Worker 尝试抢占未过期租约必须被拒绝
	if _, err := agentRepo.ClaimRunLease(ctx, createdRun.ID, "w-b", 30*time.Second); !errors.Is(err, domain.ErrOptimisticLock) {
		t.Fatalf("expected ErrOptimisticLock for competing worker, got %v", err)
	}
	// 用过期版本号更新进度必须返回 ErrOptimisticLock
	if _, err := agentRepo.UpdateRunProgress(ctx, createdRun.ID, 1, domain.AgentRunProgress{Status: domain.AgentStatusCompleted}); !errors.Is(err, domain.ErrOptimisticLock) {
		t.Fatalf("expected ErrOptimisticLock for stale version, got %v", err)
	}

	// 幂等写入工单两次，第二次 created=false 且返回原工单 ID
	tktKey := runID + ":step-1:create_support_ticket"
	t1, c1, err := agentRepo.CreateTicketIdempotent(ctx, domain.SupportTicket{
		ID:             "tkt-it-" + uniqueTag,
		TenantID:       "tenant-demo",
		IdempotencyKey: tktKey,
		Title:          "Integration Ticket",
		Severity:       "high",
		Description:    "testing idempotency",
	})
	if err != nil || !c1 {
		t.Fatalf("first CreateTicketIdempotent failed: c1=%v err=%v", c1, err)
	}
	defer func() {
		_ = db.Exec("DELETE FROM agent_support_tickets WHERE id = ?", t1.ID).Error
	}()

	t2, c2, err := agentRepo.CreateTicketIdempotent(ctx, domain.SupportTicket{
		ID:             "tkt-it-dup-" + uniqueTag,
		TenantID:       "tenant-demo",
		IdempotencyKey: tktKey,
		Title:          "Integration Ticket",
		Severity:       "high",
		Description:    "testing idempotency",
	})
	if err != nil || c2 || t2.ID != t1.ID {
		t.Fatalf("second CreateTicketIdempotent violated idempotency: c2=%v t2=%s vs t1=%s err=%v", c2, t2.ID, t1.ID, err)
	}
}
