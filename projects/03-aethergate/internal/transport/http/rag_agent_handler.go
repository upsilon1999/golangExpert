package httptransport

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/golangExpert/aethergate/internal/agent"
	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/rag"
)

// RAGAgentHandler 承载阶段 B 的企业级 RAG 知识库与 Agent 异步工作流 HTTP/SSE 接口。
type RAGAgentHandler struct {
	ragSvc      *rag.Service
	agentEngine *agent.Engine
	taskQueue   domain.TaskQueue
}

func NewRAGAgentHandler(ragSvc *rag.Service, agentEngine *agent.Engine, taskQueue domain.TaskQueue) *RAGAgentHandler {
	return &RAGAgentHandler{
		ragSvc:      ragSvc,
		agentEngine: agentEngine,
		taskQueue:   taskQueue,
	}
}

// =============================================================================
// 企业级 RAG 知识库接口（租户强隔离）
// =============================================================================

func (h *RAGAgentHandler) UploadDocument(c *gin.Context) {
	id, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing auth context")
		return
	}
	var req struct {
		Title   string `json:"title" binding:"required"`
		Source  string `json:"source"`
		Content string `json:"content" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		abortOpenAIError(c, http.StatusBadRequest, "invalid_request_error", "title and content are required: "+err.Error())
		return
	}

	doc, created, err := h.ragSvc.UploadDocument(c.Request.Context(), id.Tenant.ID, req.Title, req.Source, req.Content)
	if err != nil {
		writeDomainError(c, err)
		return
	}

	statusCode := http.StatusAccepted
	if !created && doc.Status == domain.DocStatusReady {
		statusCode = http.StatusOK
	}
	docResp := doc
	docResp.Content = ""
	c.JSON(statusCode, gin.H{
		"data":         docResp,
		"deduplicated": !created,
	})
}

func (h *RAGAgentHandler) ListDocuments(c *gin.Context) {
	id, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing auth context")
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	docs, err := h.ragSvc.ListDocuments(c.Request.Context(), id.Tenant.ID, limit)
	if err != nil {
		writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": docs})
}

func (h *RAGAgentHandler) GetDocument(c *gin.Context) {
	id, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing auth context")
		return
	}
	doc, err := h.ragSvc.GetDocument(c.Request.Context(), id.Tenant.ID, c.Param("id"))
	if err != nil {
		writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": doc})
}

func (h *RAGAgentHandler) HybridSearch(c *gin.Context) {
	id, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing auth context")
		return
	}
	var req struct {
		Query string `json:"query" binding:"required"`
		TopK  int    `json:"top_k"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		abortOpenAIError(c, http.StatusBadRequest, "invalid_request_error", "query is required: "+err.Error())
		return
	}
	hits, err := h.ragSvc.Search(c.Request.Context(), id.Tenant.ID, req.Query, req.TopK)
	if err != nil {
		writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"query": req.Query,
		"count": len(hits),
		"data":  hits,
	})
}

// =============================================================================
// Agent 持久化异步工作流接口（提交 + 查询 + 取消 + SSE 实时进度流）
// =============================================================================

func (h *RAGAgentHandler) SubmitRun(c *gin.Context) {
	id, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing auth context")
		return
	}
	var req agent.SubmitRunRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		abortOpenAIError(c, http.StatusBadRequest, "invalid_request_error", "invalid agent run request: "+err.Error())
		return
	}
	run, err := h.agentEngine.SubmitRun(c.Request.Context(), id.Tenant.ID, id.APIKey.ID, req)
	if err != nil {
		writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{
		"data":       run,
		"events_url": "/api/v1/agent/runs/" + run.ID + "/events",
	})
}

func (h *RAGAgentHandler) ListRuns(c *gin.Context) {
	id, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing auth context")
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	runs, err := h.agentEngine.ListRuns(c.Request.Context(), id.Tenant.ID, limit)
	if err != nil {
		writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": runs})
}

func (h *RAGAgentHandler) GetRun(c *gin.Context) {
	id, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing auth context")
		return
	}
	run, steps, err := h.agentEngine.GetRun(c.Request.Context(), id.Tenant.ID, c.Param("id"))
	if err != nil {
		writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"data":  run,
		"steps": steps,
	})
}

func (h *RAGAgentHandler) CancelRun(c *gin.Context) {
	id, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing auth context")
		return
	}
	run, err := h.agentEngine.CancelRun(c.Request.Context(), id.Tenant.ID, c.Param("id"))
	if err != nil {
		writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": run})
}

// StreamRunEvents 暴露 Agent 执行步骤实时 SSE 订阅接口（支持 Last-Event-ID 断线重连续订）。
func (h *RAGAgentHandler) StreamRunEvents(c *gin.Context) {
	id, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing auth context")
		return
	}
	afterStep := 0
	if raw := strings.TrimSpace(c.GetHeader("Last-Event-ID")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			afterStep = n
		}
	}
	if raw := strings.TrimSpace(c.Query("after_step")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			afterStep = n
		}
	}

	if err := h.agentEngine.StreamRunEvents(c.Request.Context(), c.Writer, id.Tenant.ID, c.Param("id"), afterStep); err != nil {
		if !c.Writer.Written() {
			writeDomainError(c, err)
		}
	}
}

func (h *RAGAgentHandler) ListTickets(c *gin.Context) {
	id, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing auth context")
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	tickets, err := h.agentEngine.ListTickets(c.Request.Context(), id.Tenant.ID, limit)
	if err != nil {
		writeDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": tickets})
}

// QueueStats 供管理员查看异步作业队列各优先级深度、PEL 未确认数与 DLQ 死信数。
func (h *RAGAgentHandler) QueueStats(c *gin.Context) {
	if h.taskQueue == nil {
		c.JSON(http.StatusOK, gin.H{"data": domain.QueueStats{Backend: "disabled"}})
		return
	}
	stats, err := h.taskQueue.Stats(c.Request.Context())
	if err != nil {
		abortOpenAIError(c, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": stats})
}

func writeDomainError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		abortOpenAIError(c, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, domain.ErrInvalidArgument):
		abortOpenAIError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
	case errors.Is(err, domain.ErrConflict):
		abortOpenAIError(c, http.StatusConflict, "conflict_error", err.Error())
	default:
		abortOpenAIError(c, http.StatusInternalServerError, "server_error", err.Error())
	}
}
