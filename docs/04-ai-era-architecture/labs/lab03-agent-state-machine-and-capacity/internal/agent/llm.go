package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// LLMResponse 表示单次大模型推理的输出：要么给最终答案，要么输出结构化 ToolCalls 意图。
type LLMResponse struct {
	Thought          string
	Content          string
	ToolCalls        []ToolCall
	PromptTokens     int
	CompletionTokens int
}

// LLMClient 是 Agent 引擎依赖的消费方极小接口（隔离上游 SDK / Gateway 实现细节）。
type LLMClient interface {
	Chat(ctx context.Context, messages []Message, tools []ToolDefinition) (LLMResponse, error)
}

// MockScenario 控制离线 Mock ReAct LLM 的行为脚本，零 API Key 成本复现全部生产场景。
type MockScenario string

const (
	// ScenarioNormalMultiStep 正常三步工具协同：查知识库 -> 算费用 -> 幂等建工单 -> 总结回答
	ScenarioNormalMultiStep MockScenario = "normal_multi_step"
	// ScenarioInfiniteLoop 模拟模型抽风反复调用同一个工具+相同参数，验证死循环检测熔断
	ScenarioInfiniteLoop MockScenario = "infinite_loop"
	// ScenarioMaxStepsOnly 模拟模型每次换不同参数无限探索，验证 MaxSteps 硬上限熔断
	ScenarioMaxStepsOnly MockScenario = "max_steps_only"
	// ScenarioTokenExplosion 模拟上下文 Token 暴涨，验证 MaxTotalTokens 预算熔断
	ScenarioTokenExplosion MockScenario = "token_explosion"
	// ScenarioSlowTool 模拟调用慢外部 API，验证单工具超时后将错误 Observation 反馈给模型降级收敛
	ScenarioSlowTool MockScenario = "slow_tool"
)

// MockScriptedLLM 是一个无状态、确定性的脚本化 LLM，仅依据 messages 中的历史工具结果决定下一步动作。
// 正因为它完全无状态、只看传入的 messages，才能真实验证“Worker B 仅靠数据库检查点即可无缝续跑”。
type MockScriptedLLM struct {
	Scenario MockScenario
}

func NewMockScriptedLLM(scenario MockScenario) *MockScriptedLLM {
	return &MockScriptedLLM{Scenario: scenario}
}

func (m *MockScriptedLLM) Chat(ctx context.Context, messages []Message, _ []ToolDefinition) (LLMResponse, error) {
	if err := ctx.Err(); err != nil {
		return LLMResponse{}, err
	}

	// 统计历史中已完成的工具观察结果（role == "tool"），决定当前走到 ReAct 的第几步。
	toolResults := make([]Message, 0)
	totalChars := 0
	for _, msg := range messages {
		totalChars += len(msg.Content)
		if msg.Role == "tool" {
			toolResults = append(toolResults, msg)
		}
	}
	// 演示真实场景中 Prompt Token 随历史累加呈二次增长（每步都要重发全部历史消息！）
	basePromptTokens := 220 + totalChars/2 + len(messages)*45

	switch m.Scenario {
	case ScenarioInfiniteLoop:
		return LLMResponse{
			Thought: "我觉得刚才查得不够清楚，再一模一样查一次 ERR_PGV_4092",
			ToolCalls: []ToolCall{{
				ID:        fmt.Sprintf("call_loop_%d", len(toolResults)+1),
				Name:      "search_kb",
				Arguments: json.RawMessage(`{"query":"ERR_PGV_4092"}`),
			}},
			PromptTokens:     basePromptTokens,
			CompletionTokens: 60,
		}, nil

	case ScenarioMaxStepsOnly:
		step := len(toolResults) + 1
		return LLMResponse{
			Thought: fmt.Sprintf("第 %d 轮继续换关键词检索", step),
			ToolCalls: []ToolCall{{
				ID:        fmt.Sprintf("call_explore_%d", step),
				Name:      "search_kb",
				Arguments: json.RawMessage(fmt.Sprintf(`{"query":"topic_round_%d"}`, step)),
			}},
			PromptTokens:     basePromptTokens,
			CompletionTokens: 55,
		}, nil

	case ScenarioTokenExplosion:
		step := len(toolResults) + 1
		return LLMResponse{
			Thought: fmt.Sprintf("第 %d 步处理超长文档上下文", step),
			ToolCalls: []ToolCall{{
				ID:        fmt.Sprintf("call_tok_%d", step),
				Name:      "search_kb",
				Arguments: json.RawMessage(fmt.Sprintf(`{"query":"huge_doc_%d"}`, step)),
			}},
			PromptTokens:     3500 * step,
			CompletionTokens: 900,
		}, nil

	case ScenarioSlowTool:
		if len(toolResults) == 0 {
			return LLMResponse{
				Thought: "先调用外部慢接口查询实时状态",
				ToolCalls: []ToolCall{{
					ID:        "call_slow_1",
					Name:      "slow_external_api",
					Arguments: json.RawMessage(`{"endpoint":"https://status.example.internal/health"}`),
				}},
				PromptTokens:     basePromptTokens,
				CompletionTokens: 50,
			}, nil
		}
		last := toolResults[len(toolResults)-1].Content
		if strings.Contains(last, "deadline exceeded") {
			return LLMResponse{
				Thought:          "外部接口超时了，不再死等，改为直接告知用户降级结论",
				Content:          "外部实时状态接口响应超时（已被网关单工具超时保护熔断），已自动降级为离线排障建议，请先检查上游健康度。",
				PromptTokens:     basePromptTokens,
				CompletionTokens: 85,
			}, nil
		}
		return LLMResponse{
			Content:          "外部接口正常返回：" + last,
			PromptTokens:     basePromptTokens,
			CompletionTokens: 40,
		}, nil

	default: // ScenarioNormalMultiStep
		switch len(toolResults) {
		case 0:
			return LLMResponse{
				Thought: "第 1 步：先去知识库查 ERR_PGV_4092 的权威修复方案",
				ToolCalls: []ToolCall{{
					ID:        "call_kb_1",
					Name:      "search_kb",
					Arguments: json.RawMessage(`{"query":"ERR_PGV_4092 pgvector"}`),
				}},
				PromptTokens:     basePromptTokens,
				CompletionTokens: 65,
			}, nil
		case 1:
			return LLMResponse{
				Thought: "第 2 步：估算本次 500,000 输入 Token + 100,000 输出 Token 的修复回刷成本",
				ToolCalls: []ToolCall{{
					ID:        "call_calc_2",
					Name:      "calc_token_cost",
					Arguments: json.RawMessage(`{"input_tokens":500000,"output_tokens":100000}`),
				}},
				PromptTokens:     basePromptTokens,
				CompletionTokens: 70,
			}, nil
		case 2:
			return LLMResponse{
				Thought: "第 3 步：已有权威方案与预算估算，调用工单工具创建一条带幂等键的跟进工单",
				ToolCalls: []ToolCall{{
					ID:        "call_ticket_3",
					Name:      "create_ticket",
					Arguments: json.RawMessage(`{"title":"修复 ERR_PGV_4092 HNSW 索引操作符类并开启 iterative_scan"}`),
				}},
				PromptTokens:     basePromptTokens,
				CompletionTokens: 75,
			}, nil
		default:
			return LLMResponse{
				Thought: "全部 3 个工具步骤已落盘完成，汇总最终可执行方案回复用户",
				Content: fmt.Sprintf(
					"已完成自动排查与工单创建：\n1) 知识库方案：%s\n2) 预算评估：%s\n3) 跟踪工单：%s",
					toolResults[0].Content,
					toolResults[1].Content,
					toolResults[2].Content,
				),
				PromptTokens:     basePromptTokens,
				CompletionTokens: 110,
			}, nil
		}
	}
}
