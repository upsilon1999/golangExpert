<#
.SYNOPSIS
    AetherGate 阶段 B（RAG 知识库混合检索 + Agent 持久化异步状态机）端到端 6 大场景一键验收脚本
.NOTES
    兼容 Windows PowerShell 5.1；统一使用 UTF-8 管道向 curl.exe 传 JSON，避免引号剥离问题。
#>
param(
    [string]$BaseURL = "http://127.0.0.1:8083",
    [string]$DemoKey = "ag-demo-key-2026",
    [string]$TightKey = "ag-tight-key-2026",
    [string]$AdminKey = "ag-admin-2026"
)

$ErrorActionPreference = "Stop"
$OutputEncoding = New-Object System.Text.UTF8Encoding($false)
[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)

function Assert-True {
    param([bool]$Cond, [string]$Message)
    if (-not $Cond) { throw "ASSERTION FAILED: $Message" }
    Write-Host "  [PASS] $Message" -ForegroundColor Green
}

Write-Host "=== AetherGate Phase B E2E Verification (RAG Hybrid Search + Agent State Machine) ===" -ForegroundColor Cyan

# 1. 上传企业知识库文档（异步入队，秒回 202 或幂等复用 200）
Write-Host "`n[Step 1] Upload Markdown knowledge document (Async Ingest Queue)..." -ForegroundColor Yellow
$docPayload = @{
    title   = "AetherGate 生产排障与 pgvector 运维手册"
    source  = "ops-runbook"
    content = @"
# 第一章 pgvector HNSW 常见错误码
当线上检索出现错误码 ERR_PGV_4092 时，根本原因是 HNSW 索引创建时使用了默认的 vector_l2_ops，而查询使用了余弦距离运算符 <=>。
修复方案：使用 CREATE INDEX CONCURRENTLY ... USING hnsw (embedding vector_cosine_ops) 重建索引。

# 第二章 LLM 网关流式止损与成本估算
客户端主动断开 SSE 连接时，AetherGate 通过 r.Context().Done() 立刻取消上游推理请求避免白烧费用。
若每次 Agent 平均消耗 1500 Token，单价按每百万 Token 600000 MicroUSD 估算，1000 次运行基础估算公式为 (1500 * 1000) / 1000000 * 600000。
"@
} | ConvertTo-Json -Depth 4 -Compress

$upRaw = $docPayload | curl.exe -sS -X POST "$BaseURL/api/v1/rag/documents" `
    -H "Authorization: Bearer $DemoKey" `
    -H "Content-Type: application/json; charset=utf-8" `
    --data-binary "@-"
$upResp = $upRaw | ConvertFrom-Json
$docID = $upResp.data.id
Assert-True (-not [string]::IsNullOrWhiteSpace($docID)) "Document uploaded/deduped with doc_id=$docID (status=$($upResp.data.status))"

# 2. 轮询等待异步 Worker 完成切片与 Embedding 入库 -> READY
Write-Host "`n[Step 2] Wait for async Worker to chunk & embed document -> READY..." -ForegroundColor Yellow
$readyDoc = $null
for ($i = 0; $i -lt 30; $i++) {
    $resp = Invoke-RestMethod -Uri "$BaseURL/api/v1/rag/documents/$docID" -Headers @{ Authorization = "Bearer $DemoKey" }
    if ($resp.data.status -eq "READY") {
        $readyDoc = $resp.data
        break
    }
    if ($resp.data.status -eq "FAILED") {
        throw "Document ingest FAILED: $($resp.data.error_message)"
    }
    Start-Sleep -Milliseconds 300
}
Assert-True ($null -ne $readyDoc -and $readyDoc.chunk_count -gt 0) "Document reached READY with chunk_count=$($readyDoc.chunk_count)"

# 3. 验证 pgvector + tsvector RRF 混合检索 + 多租户强隔离
Write-Host "`n[Step 3] Verify RRF Hybrid Search (exact error code ERR_PGV_4092) & Tenant Isolation..." -ForegroundColor Yellow
$searchPayload = '{"query":"ERR_PGV_4092 怎么修复？","top_k":3}'
$searchRaw = $searchPayload | curl.exe -sS -X POST "$BaseURL/api/v1/rag/search" `
    -H "Authorization: Bearer $DemoKey" `
    -H "Content-Type: application/json; charset=utf-8" `
    --data-binary "@-"
$searchResp = $searchRaw | ConvertFrom-Json
Assert-True ($searchResp.count -ge 1 -and $searchResp.data[0].content -match "vector_cosine_ops" -and $searchResp.data[0].vector_rank -ge 1 -and $searchResp.data[0].fulltext_rank -ge 1) `
    "Hybrid RRF ranked ERR_PGV_4092 chunk #1 via BOTH branches (rrf=$($searchResp.data[0].rrf_score), v_rank=$($searchResp.data[0].vector_rank), f_rank=$($searchResp.data[0].fulltext_rank))"

$isoRaw = $searchPayload | curl.exe -sS -X POST "$BaseURL/api/v1/rag/search" `
    -H "Authorization: Bearer $TightKey" `
    -H "Content-Type: application/json; charset=utf-8" `
    --data-binary "@-"
$isoResp = $isoRaw | ConvertFrom-Json
Assert-True ($isoResp.count -eq 0) "Tenant isolation verified: tenant-tight got 0 hits from tenant-demo's knowledge base"

# 4. 提交 Agent 异步任务（触发知识库检索 + 计算器 + 幂等工单多步 ReAct 工具链）并通过 SSE 实时订阅进度！
Write-Host "`n[Step 4] Submit async Agent Run & subscribe to real-time SSE progress stream..." -ForegroundColor Yellow
$runPayload = @{
    goal             = "请查知识库说明 ERR_PGV_4092 原因，计算 (120 + 80) * 15 的结果，并创建一个故障工单"
    model            = "gpt-4o-mini"
    max_steps        = 8
    max_total_tokens = 16000
} | ConvertTo-Json -Compress

$runRaw = $runPayload | curl.exe -sS -X POST "$BaseURL/api/v1/agent/runs" `
    -H "Authorization: Bearer $DemoKey" `
    -H "Content-Type: application/json; charset=utf-8" `
    --data-binary "@-"
$runResp = $runRaw | ConvertFrom-Json
$runID = $runResp.data.id
Assert-True (-not [string]::IsNullOrWhiteSpace($runID)) "Agent run submitted asynchronously (202): run_id=$runID"

# 使用 curl.exe -N 实时消费 SSE 进度流直至 event: done
$sseOutput = curl.exe -sS -N --max-time 20 -H "Authorization: Bearer $DemoKey" "$BaseURL/api/v1/agent/runs/$runID/events" | Out-String
Assert-True ($sseOutput -match "event: step") "SSE stream emitted incremental 'event: step' checkpoints"
Assert-True ($sseOutput -match "event: done") "SSE stream emitted terminal 'event: done' event"

# 核查最终持久化运行态与全部步骤
$finalRunResp = Invoke-RestMethod -Uri "$BaseURL/api/v1/agent/runs/$runID" -Headers @{ Authorization = "Bearer $DemoKey" }
Assert-True ($finalRunResp.data.status -eq "COMPLETED") "Agent run reached COMPLETED (steps=$($finalRunResp.steps.Count), tokens=$($finalRunResp.data.total_tokens))"
Assert-True ($finalRunResp.data.final_answer -match "vector_cosine_ops") "Agent grounded final answer cited RAG knowledge base (vector_cosine_ops)"
Assert-True ($finalRunResp.data.final_answer -match "3000") "Agent invoked safe calculator tool and got exact result 3000"
Assert-True ($finalRunResp.data.final_answer -match "tkt-") "Agent invoked idempotent create_support_ticket tool"

# 5. 验证四维硬熔断：连续相同工具调用死循环检测（[MOCK_FORCE_LOOP]）
Write-Host "`n[Step 5] Verify 4D Circuit Breaker (Repeated Tool Call Loop Detection)..." -ForegroundColor Yellow
$loopPayload = '{"goal":"[MOCK_FORCE_LOOP] 触发死循环熔断测试","max_steps":8,"max_total_tokens":16000}'
$loopRaw = $loopPayload | curl.exe -sS -X POST "$BaseURL/api/v1/agent/runs" `
    -H "Authorization: Bearer $DemoKey" `
    -H "Content-Type: application/json; charset=utf-8" `
    --data-binary "@-"
$loopID = ($loopRaw | ConvertFrom-Json).data.id
$loopSSE = curl.exe -sS -N --max-time 15 -H "Authorization: Bearer $DemoKey" "$BaseURL/api/v1/agent/runs/$loopID/events" | Out-String
$loopFinal = Invoke-RestMethod -Uri "$BaseURL/api/v1/agent/runs/$loopID" -Headers @{ Authorization = "Bearer $DemoKey" }
Assert-True ($loopFinal.data.status -eq "FAILED" -and $loopFinal.data.error_message -match "repeated identical tool call") `
    "Loop circuit breaker tripped cleanly: status=$($loopFinal.data.status), msg=$($loopFinal.data.error_message)"

# 6. 校验队列深度与运维可观测接口
Write-Host "`n[Step 6] Check Admin Queue Stats..." -ForegroundColor Yellow
$qStats = Invoke-RestMethod -Uri "$BaseURL/api/v1/admin/queue/stats" -Headers @{ "X-Admin-Key" = $AdminKey }
Assert-True ($null -ne $qStats.data.backend) "Queue stats reachable (backend=$($qStats.data.backend), dlq=$($qStats.data.dlq_depth))"

Write-Host "`n=== ALL 6 PHASE B E2E SCENARIOS PASSED! ===" -ForegroundColor Green
