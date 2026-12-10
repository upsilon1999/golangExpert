package httptransport

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/gateway"
)

type OpenAIHandler struct {
	engine    *gateway.Engine
	usageRepo domain.UsageRepository
}

func NewOpenAIHandler(engine *gateway.Engine, usageRepo domain.UsageRepository) *OpenAIHandler {
	return &OpenAIHandler{
		engine:    engine,
		usageRepo: usageRepo,
	}
}

// ChatCompletions 暴露标准 OpenAI 兼容入口：POST /v1/chat/completions。
// 关键工程实践：严禁在流式代理中误用 Gin 的 c.SSEvent()（它会破坏原生 OpenAI JSON 增量协议），
// 而是直接将实现了 http.ResponseWriter + http.Flusher 的 c.Writer 与 c.Request 交给纯标准库流式引擎！
func (h *OpenAIHandler) ChatCompletions(c *gin.Context) {
	identity, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing identity")
		return
	}
	h.engine.HandleChatCompletions(c.Writer, c.Request, identity)
}

func (h *OpenAIHandler) Embeddings(c *gin.Context) {
	identity, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing identity")
		return
	}
	h.engine.HandleEmbeddings(c.Writer, c.Request, identity)
}

func (h *OpenAIHandler) ListModels(c *gin.Context) {
	now := time.Now().Unix()
	c.JSON(http.StatusOK, gin.H{
		"object": "list",
		"data": []gin.H{
			{"id": "gpt-4o-mini", "object": "model", "created": now, "owned_by": "aethergate"},
			{"id": "deepseek-chat", "object": "model", "created": now, "owned_by": "aethergate"},
			{"id": "text-embedding-3-small", "object": "model", "created": now, "owned_by": "aethergate"},
		},
	})
}

// SelfUsageSummary 允许租户持自己的 API Key 查询自身账单汇总。
func (h *OpenAIHandler) SelfUsageSummary(c *gin.Context) {
	identity, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing identity")
		return
	}
	sum, err := h.usageRepo.SummarizeUsage(c.Request.Context(), identity.Tenant.ID)
	if err != nil {
		abortOpenAIError(c, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": sum})
}

// SelfUsageRecords 允许租户查询近期调用账单明细。
func (h *OpenAIHandler) SelfUsageRecords(c *gin.Context) {
	identity, ok := mustAuthIdentity(c)
	if !ok {
		abortOpenAIError(c, http.StatusUnauthorized, "authentication_error", "missing identity")
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	recs, err := h.usageRepo.ListUsage(c.Request.Context(), identity.Tenant.ID, limit)
	if err != nil {
		abortOpenAIError(c, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": recs, "count": len(recs)})
}
