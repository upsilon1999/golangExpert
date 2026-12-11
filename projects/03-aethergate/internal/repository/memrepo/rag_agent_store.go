package memrepo

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
)

// Compile-time assertions: memrepo.Store 实现全部 Phase A + Phase B 领域仓储接口。
var (
	_ domain.RAGRepository   = (*Store)(nil)
	_ domain.AgentRepository = (*Store)(nil)
)

// ragAgentState 延迟初始化，确保无需改动 NewStore() 签名即可向后兼容全部 Phase A 测试。
type ragAgentState struct {
	docs        map[string]domain.KnowledgeDocument
	docByHash   map[string]string // tenantID + ":" + contentHash -> docID
	chunks      map[string][]domain.DocumentChunk
	nextChunkID int64

	runs          map[string]domain.AgentRun
	steps         map[string][]domain.AgentStep
	nextStepID    int64
	ticketsByIdem map[string]domain.SupportTicket
}

func (s *Store) ensurePhaseB() {
	if s.phaseB == nil {
		s.phaseB = &ragAgentState{
			docs:          make(map[string]domain.KnowledgeDocument),
			docByHash:     make(map[string]string),
			chunks:        make(map[string][]domain.DocumentChunk),
			runs:          make(map[string]domain.AgentRun),
			steps:         make(map[string][]domain.AgentStep),
			ticketsByIdem: make(map[string]domain.SupportTicket),
		}
	}
}

// =============================================================================
// RAGRepository 内存实现（含真实余弦相似度 + 词法全文 + RRF 融合算法）
// =============================================================================

func (s *Store) CreateOrGetDocument(_ context.Context, doc domain.KnowledgeDocument) (domain.KnowledgeDocument, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensurePhaseB()

	hashKey := doc.TenantID + ":" + doc.ContentHash
	if existingID, ok := s.phaseB.docByHash[hashKey]; ok {
		return s.phaseB.docs[existingID], false, nil
	}
	now := time.Now().UTC()
	doc.CreatedAt = now
	doc.UpdatedAt = now
	s.phaseB.docs[doc.ID] = doc
	s.phaseB.docByHash[hashKey] = doc.ID
	return doc, true, nil
}

func (s *Store) GetDocument(_ context.Context, tenantID, docID string) (domain.KnowledgeDocument, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.phaseB == nil {
		return domain.KnowledgeDocument{}, domain.ErrNotFound
	}
	doc, ok := s.phaseB.docs[docID]
	if !ok || (tenantID != "" && doc.TenantID != tenantID) {
		return domain.KnowledgeDocument{}, domain.ErrNotFound
	}
	return doc, nil
}

func (s *Store) ListDocuments(_ context.Context, tenantID string, limit int) ([]domain.KnowledgeDocument, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.phaseB == nil {
		return nil, nil
	}
	out := make([]domain.KnowledgeDocument, 0, len(s.phaseB.docs))
	for _, doc := range s.phaseB.docs {
		if tenantID == "" || doc.TenantID == tenantID {
			docCopy := doc
			docCopy.Content = "" // 与 PostgreSQL 列表查询保持一致，不返回超大正文
			out = append(out, docCopy)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) UpdateDocumentStatus(_ context.Context, docID string, status domain.DocumentStatus, chunkCount int, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensurePhaseB()
	doc, ok := s.phaseB.docs[docID]
	if !ok {
		return domain.ErrNotFound
	}
	doc.Status = status
	doc.ChunkCount = chunkCount
	doc.ErrorMessage = errMsg
	doc.UpdatedAt = time.Now().UTC()
	s.phaseB.docs[docID] = doc
	return nil
}

func (s *Store) ReplaceDocumentChunks(_ context.Context, docID string, chunks []domain.DocumentChunk) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensurePhaseB()
	doc, ok := s.phaseB.docs[docID]
	if !ok {
		return domain.ErrNotFound
	}
	now := time.Now().UTC()
	stored := make([]domain.DocumentChunk, len(chunks))
	for i, c := range chunks {
		s.phaseB.nextChunkID++
		c.ID = s.phaseB.nextChunkID
		c.CreatedAt = now
		stored[i] = c
	}
	s.phaseB.chunks[docID] = stored
	doc.Status = domain.DocStatusReady
	doc.ChunkCount = len(stored)
	doc.ErrorMessage = ""
	doc.UpdatedAt = now
	s.phaseB.docs[docID] = doc
	return nil
}

func (s *Store) HybridSearch(_ context.Context, q domain.HybridSearchQuery) ([]domain.HybridSearchHit, error) {
	topK := q.TopK
	if topK <= 0 {
		topK = 5
	}
	candidateLimit := topK * 4
	if candidateLimit < 20 {
		candidateLimit = 20
	}
	rrfK := q.RRFK
	if rrfK <= 0 {
		rrfK = 60
	}
	vecW := q.VectorWeight
	if vecW <= 0 {
		vecW = 1.0
	}
	ftsW := q.FullTextWeight
	if ftsW <= 0 {
		ftsW = 1.0
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.phaseB == nil {
		return nil, nil
	}

	type scoredChunk struct {
		chunk    domain.DocumentChunk
		docTitle string
		vecSim   float64
		ftsScore float64
	}

	queryTokens := strings.Fields(q.SearchText)
	queryTokenSet := make(map[string]struct{}, len(queryTokens))
	for _, tok := range queryTokens {
		queryTokenSet[tok] = struct{}{}
	}

	var all []scoredChunk
	for docID, doc := range s.phaseB.docs {
		if doc.TenantID != q.TenantID || doc.Status != domain.DocStatusReady {
			continue
		}
		for _, c := range s.phaseB.chunks[docID] {
			sim := cosineSim(q.QueryEmbedding, c.Embedding)
			fts := lexicalOverlapScore(queryTokenSet, c.SearchText)
			all = append(all, scoredChunk{
				chunk:    c,
				docTitle: doc.Title,
				vecSim:   sim,
				ftsScore: fts,
			})
		}
	}
	if len(all) == 0 {
		return nil, nil
	}

	// 路 1：向量余弦相似度排名
	vecRanked := make([]scoredChunk, len(all))
	copy(vecRanked, all)
	sort.Slice(vecRanked, func(i, j int) bool {
		if vecRanked[i].vecSim != vecRanked[j].vecSim {
			return vecRanked[i].vecSim > vecRanked[j].vecSim
		}
		return vecRanked[i].chunk.ID < vecRanked[j].chunk.ID
	})
	if len(vecRanked) > candidateLimit {
		vecRanked = vecRanked[:candidateLimit]
	}

	// 路 2：全文词法得分排名（仅保留得分 > 0 的命中项）
	ftsRanked := make([]scoredChunk, 0, len(all))
	for _, item := range all {
		if item.ftsScore > 0 {
			ftsRanked = append(ftsRanked, item)
		}
	}
	sort.Slice(ftsRanked, func(i, j int) bool {
		if ftsRanked[i].ftsScore != ftsRanked[j].ftsScore {
			return ftsRanked[i].ftsScore > ftsRanked[j].ftsScore
		}
		return ftsRanked[i].chunk.ID < ftsRanked[j].chunk.ID
	})
	if len(ftsRanked) > candidateLimit {
		ftsRanked = ftsRanked[:candidateLimit]
	}

	// RRF 融合：score = w_vec / (k + v_rank) + w_fts / (k + f_rank)
	merged := make(map[int64]*domain.HybridSearchHit, candidateLimit*2)
	for idx, item := range vecRanked {
		rank := idx + 1
		merged[item.chunk.ID] = &domain.HybridSearchHit{
			ChunkID:          item.chunk.ID,
			DocumentID:       item.chunk.DocumentID,
			DocumentTitle:    item.docTitle,
			ChunkIndex:       item.chunk.ChunkIndex,
			SectionTitle:     item.chunk.SectionTitle,
			Content:          item.chunk.Content,
			VectorRank:       rank,
			CosineSimilarity: item.vecSim,
			RRFScore:         vecW / float64(rrfK+rank),
		}
	}
	for idx, item := range ftsRanked {
		rank := idx + 1
		hit, exists := merged[item.chunk.ID]
		if !exists {
			hit = &domain.HybridSearchHit{
				ChunkID:          item.chunk.ID,
				DocumentID:       item.chunk.DocumentID,
				DocumentTitle:    item.docTitle,
				ChunkIndex:       item.chunk.ChunkIndex,
				SectionTitle:     item.chunk.SectionTitle,
				Content:          item.chunk.Content,
				CosineSimilarity: item.vecSim,
			}
			merged[item.chunk.ID] = hit
		}
		hit.FullTextRank = rank
		hit.RRFScore += ftsW / float64(rrfK+rank)
	}

	out := make([]domain.HybridSearchHit, 0, len(merged))
	for _, hit := range merged {
		out = append(out, *hit)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RRFScore != out[j].RRFScore {
			return out[i].RRFScore > out[j].RRFScore
		}
		return out[i].ChunkID < out[j].ChunkID
	})
	if len(out) > topK {
		out = out[:topK]
	}
	return out, nil
}

func cosineSim(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		fa, fb := float64(a[i]), float64(b[i])
		dot += fa * fb
		na += fa * fa
		nb += fb * fb
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func lexicalOverlapScore(queryTokens map[string]struct{}, docSearchText string) float64 {
	if len(queryTokens) == 0 || docSearchText == "" {
		return 0
	}
	docFreq := make(map[string]int)
	for _, tok := range strings.Fields(docSearchText) {
		docFreq[tok]++
	}
	var score float64
	for qt := range queryTokens {
		if cnt := docFreq[qt]; cnt > 0 {
			// 长词元（尤其是精准错误码 / 代码标识符）给予更高权重，逼近 PostgreSQL ts_rank_cd 行为
			weight := 1.0
			if len(qt) >= 6 {
				weight = 3.0
			} else if len([]rune(qt)) >= 2 {
				weight = 1.5
			}
			score += weight * (1.0 + math.Log1p(float64(cnt)))
		}
	}
	return score
}

// =============================================================================
// AgentRepository 内存实现（含乐观锁 CAS、租约防并发抢占与工单幂等）
// =============================================================================

func (s *Store) CreateRun(_ context.Context, run domain.AgentRun) (domain.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensurePhaseB()
	if _, dup := s.phaseB.runs[run.ID]; dup {
		return domain.AgentRun{}, domain.ErrConflict
	}
	now := time.Now().UTC()
	run.Version = 1
	run.TotalCostUSD = domain.FormatMicroUSD(run.TotalCostMicroUSD)
	run.CreatedAt = now
	run.UpdatedAt = now
	s.phaseB.runs[run.ID] = run
	return run, nil
}

func (s *Store) GetRun(_ context.Context, tenantID, runID string) (domain.AgentRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.phaseB == nil {
		return domain.AgentRun{}, domain.ErrNotFound
	}
	run, ok := s.phaseB.runs[runID]
	if !ok || (tenantID != "" && run.TenantID != tenantID) {
		return domain.AgentRun{}, domain.ErrNotFound
	}
	run.TotalCostUSD = domain.FormatMicroUSD(run.TotalCostMicroUSD)
	return run, nil
}

func (s *Store) GetRunByID(ctx context.Context, runID string) (domain.AgentRun, error) {
	return s.GetRun(ctx, "", runID)
}

func (s *Store) ListRuns(_ context.Context, tenantID string, limit int) ([]domain.AgentRun, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.phaseB == nil {
		return nil, nil
	}
	out := make([]domain.AgentRun, 0, len(s.phaseB.runs))
	for _, run := range s.phaseB.runs {
		if tenantID == "" || run.TenantID == tenantID {
			run.TotalCostUSD = domain.FormatMicroUSD(run.TotalCostMicroUSD)
			out = append(out, run)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) ClaimRunLease(_ context.Context, runID, workerID string, leaseTTL time.Duration) (domain.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensurePhaseB()

	run, ok := s.phaseB.runs[runID]
	if !ok {
		return domain.AgentRun{}, domain.ErrNotFound
	}
	now := time.Now().UTC()
	canClaim := run.Status == domain.AgentStatusPending ||
		((run.Status == domain.AgentStatusRunning || run.Status == domain.AgentStatusWaitingTool) &&
			(run.LeaseExpiresAt == nil || run.LeaseExpiresAt.Before(now)))
	if !canClaim {
		return domain.AgentRun{}, domain.ErrOptimisticLock
	}

	exp := now.Add(leaseTTL)
	run.Status = domain.AgentStatusRunning
	run.LeaseOwner = workerID
	run.LeaseExpiresAt = &exp
	run.Version++
	run.UpdatedAt = now
	s.phaseB.runs[runID] = run
	return run, nil
}

func (s *Store) UpdateRunProgress(_ context.Context, runID string, expectedVersion int64, p domain.AgentRunProgress) (domain.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensurePhaseB()

	run, ok := s.phaseB.runs[runID]
	if !ok {
		return domain.AgentRun{}, domain.ErrNotFound
	}
	if run.Version != expectedVersion {
		return domain.AgentRun{}, domain.ErrOptimisticLock
	}
	run.Status = p.Status
	run.LeaseOwner = p.LeaseOwner
	run.LeaseExpiresAt = p.LeaseExpiresAt
	run.CurrentStep = p.CurrentStep
	run.TotalTokens = p.TotalTokens
	run.TotalCostMicroUSD = p.TotalCostMicroUSD
	run.TotalCostUSD = domain.FormatMicroUSD(p.TotalCostMicroUSD)
	run.FinalAnswer = p.FinalAnswer
	run.ErrorMessage = p.ErrorMessage
	run.FinishedAt = p.FinishedAt
	run.Version++
	run.UpdatedAt = time.Now().UTC()
	s.phaseB.runs[runID] = run
	return run, nil
}

func (s *Store) RequestCancel(_ context.Context, tenantID, runID string) (domain.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensurePhaseB()

	run, ok := s.phaseB.runs[runID]
	if !ok || (tenantID != "" && run.TenantID != tenantID) {
		return domain.AgentRun{}, domain.ErrNotFound
	}
	if run.Status.IsTerminal() {
		return run, nil
	}
	now := time.Now().UTC()
	run.CancelRequested = true
	run.UpdatedAt = now
	if run.Status == domain.AgentStatusPending {
		run.Status = domain.AgentStatusCancelled
		run.ErrorMessage = "cancelled before worker start"
		run.FinishedAt = &now
		run.Version++
	}
	s.phaseB.runs[runID] = run
	return run, nil
}

func (s *Store) FindExpiredLeaseRuns(_ context.Context, now time.Time, limit int) ([]domain.AgentRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.phaseB == nil {
		return nil, nil
	}
	var out []domain.AgentRun
	for _, run := range s.phaseB.runs {
		if (run.Status == domain.AgentStatusRunning || run.Status == domain.AgentStatusWaitingTool) &&
			run.LeaseExpiresAt != nil && run.LeaseExpiresAt.Before(now) {
			out = append(out, run)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LeaseExpiresAt.Before(*out[j].LeaseExpiresAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) AppendStep(_ context.Context, step domain.AgentStep) (domain.AgentStep, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensurePhaseB()

	for _, existing := range s.phaseB.steps[step.RunID] {
		if existing.StepNo == step.StepNo {
			return existing, nil
		}
	}
	s.phaseB.nextStepID++
	step.ID = s.phaseB.nextStepID
	if step.CreatedAt.IsZero() {
		step.CreatedAt = time.Now().UTC()
	}
	s.phaseB.steps[step.RunID] = append(s.phaseB.steps[step.RunID], step)
	return step, nil
}

func (s *Store) ListSteps(_ context.Context, runID string, afterStepNo int) ([]domain.AgentStep, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.phaseB == nil {
		return nil, nil
	}
	var out []domain.AgentStep
	for _, st := range s.phaseB.steps[runID] {
		if st.StepNo > afterStepNo {
			out = append(out, st)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StepNo < out[j].StepNo })
	return out, nil
}

func (s *Store) CreateTicketIdempotent(_ context.Context, ticket domain.SupportTicket) (domain.SupportTicket, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensurePhaseB()

	if existing, ok := s.phaseB.ticketsByIdem[ticket.IdempotencyKey]; ok {
		return existing, false, nil
	}
	ticket.CreatedAt = time.Now().UTC()
	s.phaseB.ticketsByIdem[ticket.IdempotencyKey] = ticket
	return ticket, true, nil
}

func (s *Store) ListTickets(_ context.Context, tenantID string, limit int) ([]domain.SupportTicket, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.phaseB == nil {
		return nil, nil
	}
	var out []domain.SupportTicket
	for _, t := range s.phaseB.ticketsByIdem {
		if tenantID == "" || t.TenantID == tenantID {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
