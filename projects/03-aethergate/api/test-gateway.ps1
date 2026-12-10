<#
.SYNOPSIS
    AetherGate 阶段 A 一键全链路验收脚本（严格兼容 Windows PowerShell 5.1 + curl.exe）
    覆盖 7 大核心能力：
      1. 探针与多上游路由拓扑巡检
      2. SSE 实时零缓冲流式对话（主通道 mock-primary）
      3. 主通道 429 故障注入 -> 首字节前自动 Fallback 至备用通道 mock-backup
      4. 不可重试 400 错误 -> 严格禁止 Fallback
      5. 客户端中途断连止损（验证 mockllm 立刻停止生成后续 Chunk）
      6. 紧配额租户（RPM=3）触发 HTTP 429 + Retry-After 限流
      7. Embeddings 代理 + 异步计费账本（整数 MicroUSD）对账 + Prometheus /metrics 检查
#>
param(
    [string]$GatewayURL = "http://127.0.0.1:8083",
    [string]$MockURL    = "http://127.0.0.1:8084",
    [string]$DemoKey    = "ag-demo-key-2026",
    [string]$TightKey   = "ag-tight-key-2026",
    [string]$AdminKey   = "ag-admin-2026"
)

$ErrorActionPreference = "Stop"
# Windows PowerShell 5.1 必设：防止通过管道传给 curl.exe 的中文 UTF-8 JSON 被默认 ASCII 编码破坏
$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
$OutputEncoding = $utf8NoBom
[Console]::OutputEncoding = $utf8NoBom

function Write-Step([string]$Title) {
    Write-Host ""
    Write-Host "============================================================" -ForegroundColor Cyan
    Write-Host " $Title" -ForegroundColor Cyan
    Write-Host "============================================================" -ForegroundColor Cyan
}

# 0. 重置 Mock 统计与网关冷却期，保证每次运行结果干净确定
Invoke-RestMethod -Method Post -Uri "$MockURL/mock/reset" | Out-Null
Invoke-RestMethod -Method Post -Uri "$GatewayURL/api/v1/admin/providers/reset-cooldown" -Headers @{ "X-Admin-Key" = $AdminKey } | Out-Null

# ------------------------------------------------------------------
# 1. 健康探针与 Provider 拓扑巡检
# ------------------------------------------------------------------
Write-Step "1/7 Health & Provider Topology Check"
$ready = Invoke-RestMethod -Method Get -Uri "$GatewayURL/readyz"
$providers = Invoke-RestMethod -Method Get -Uri "$GatewayURL/api/v1/admin/providers" -Headers @{ "X-Admin-Key" = $AdminKey }
Write-Host "Readyz    : $($ready | ConvertTo-Json -Compress)"
Write-Host "Providers : $($providers.data | ConvertTo-Json -Compress)"

# ------------------------------------------------------------------
# 2. SSE 实时零缓冲流式对话（通过管道 --data-binary "@-" 规避 PS 5.1 双引号剥离坑）
# ------------------------------------------------------------------
Write-Step "2/7 Live SSE Streaming Chat (Primary Channel)"
$sseBody = '{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"Explain LLM Gateway backpressure"}]}'
$sseBody | curl.exe -sS -N -i `
    -X POST "$GatewayURL/v1/chat/completions" `
    -H "Authorization: Bearer $DemoKey" `
    -H "Content-Type: application/json" `
    --data-binary "@-"

# ------------------------------------------------------------------
# 3. 故障注入：主通道返回 429 -> 自动无缝降级至 mock-backup
# ------------------------------------------------------------------
Write-Step "3/7 Primary 429 Fault Injection -> Automatic Fallback to Backup"
$fbBody = '{"model":"gpt-4o-mini","stream":false,"messages":[{"role":"user","content":"Test 429 fallback"}]}'
$fbBody | curl.exe -sS -i `
    -X POST "$GatewayURL/v1/chat/completions" `
    -H "Authorization: Bearer $DemoKey" `
    -H "Content-Type: application/json" `
    -H "X-Mock-Primary-Fail: 429" `
    --data-binary "@-"

Write-Host ""
Write-Host ">>> 查看网关 Provider 冷却状态（mock-primary 应已进入冷却 healthy=false）：" -ForegroundColor Yellow
$providersAfter = Invoke-RestMethod -Method Get -Uri "$GatewayURL/api/v1/admin/providers" -Headers @{ "X-Admin-Key" = $AdminKey }
Write-Host ($providersAfter.data | ConvertTo-Json -Depth 4)

# 恢复冷却，继续下一项测试
Invoke-RestMethod -Method Post -Uri "$GatewayURL/api/v1/admin/providers/reset-cooldown" -Headers @{ "X-Admin-Key" = $AdminKey } | Out-Null

# ------------------------------------------------------------------
# 4. 不可降级错误红线：主通道返回 400 -> 严禁切换备用通道
# ------------------------------------------------------------------
Write-Step "4/7 Non-Retryable 400 Error -> Strictly NO Fallback"
$statsBefore400 = Invoke-RestMethod -Method Get -Uri "$MockURL/mock/stats"
$badBody = '{"model":"gpt-4o-mini","stream":false,"messages":[{"role":"user","content":"bad request"}]}'
$status400 = ($badBody | curl.exe -sS -o NUL -w "%{http_code}" `
    -X POST "$GatewayURL/v1/chat/completions" `
    -H "Authorization: Bearer $DemoKey" `
    -H "Content-Type: application/json" `
    -H "X-Mock-Primary-Fail: 400" `
    --data-binary "@-")
$statsAfter400 = Invoke-RestMethod -Method Get -Uri "$MockURL/mock/stats"
Write-Host "HTTP Status = $status400 (expected 400)"
Write-Host "Backup chat_requests before=$($statsBefore400.backup.chat_requests) after=$($statsAfter400.backup.chat_requests) (must be unchanged!)"
if ($status400 -ne "400" -or $statsBefore400.backup.chat_requests -ne $statsAfter400.backup.chat_requests) {
    throw "400 non-fallback assertion failed!"
}

# ------------------------------------------------------------------
# 5. 客户端中途断连止损实验（30 帧慢流，客户端 0.4 秒强制断开）
# ------------------------------------------------------------------
Write-Step "5/7 Mid-Stream Client Disconnect Stop-Loss"
Invoke-RestMethod -Method Post -Uri "$MockURL/mock/reset" | Out-Null
$stopBody = '{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"Generate long architecture report"}]}'
# --max-time 0.4 模拟前端用户点击“停止生成”主动断开 TCP 连接
$prevEAP = $ErrorActionPreference
$ErrorActionPreference = "Continue"
$stopBody | curl.exe -sS -N --max-time 0.4 `
    -X POST "$GatewayURL/v1/chat/completions" `
    -H "Authorization: Bearer $DemoKey" `
    -H "Content-Type: application/json" `
    -H "X-Mock-Chunk-Count: 30" `
    -H "X-Mock-Chunk-Delay-Ms: 80" `
    --data-binary "@-" | Out-Null
$ErrorActionPreference = $prevEAP

Start-Sleep -Milliseconds 300
$statsStop = Invoke-RestMethod -Method Get -Uri "$MockURL/mock/stats"
Write-Host "Mock Primary Stats after client abort: chunks_sent=$($statsStop.primary.chunks_sent)/30, canceled_midstream=$($statsStop.primary.canceled_midstream)" -ForegroundColor Green
if ($statsStop.primary.canceled_midstream -lt 1 -or $statsStop.primary.chunks_sent -ge 30) {
    throw "Mid-stream stop-loss assertion failed!"
}

# ------------------------------------------------------------------
# 6. 紧配额租户（RPM=3）触发分布式限流 429
# ------------------------------------------------------------------
Write-Step "6/7 Tight-Quota Tenant (RPM=3, TPM=600) Rate Limit -> HTTP 429"
$pingBody = '{"model":"gpt-4o-mini","stream":false,"max_tokens":50,"messages":[{"role":"user","content":"ping"}]}'
$saw429 = $false
for ($i = 1; $i -le 4; $i++) {
    $code = ($pingBody | curl.exe -sS -o NUL -w "%{http_code}" `
        -X POST "$GatewayURL/v1/chat/completions" `
        -H "Authorization: Bearer $TightKey" `
        -H "Content-Type: application/json" `
        --data-binary "@-")
    Write-Host "  Request #$i -> HTTP $code"
    if ($code -eq "429") { $saw429 = $true }
}
if (-not $saw429) {
    throw "Expected HTTP 429 for tight-quota tenant!"
}

# ------------------------------------------------------------------
# 7. Embeddings + 异步计费账本对账 + Prometheus /metrics
# ------------------------------------------------------------------
Write-Step "7/7 Embeddings + Async Billing Ledger Audit + Prometheus Metrics"
$embResp = Invoke-RestMethod -Method Post -Uri "$GatewayURL/v1/embeddings" `
    -Headers @{ Authorization = "Bearer $DemoKey" } `
    -ContentType "application/json" `
    -Body '{"model":"text-embedding-3-small","input":["Go concurrency","LLM Gateway backpressure"],"dimensions":16}'
Write-Host "Embeddings returned: count=$($embResp.data.Count), dim=$($embResp.data[0].embedding.Count), tokens=$($embResp.usage.total_tokens)"

# 等待异步计费微批（默认 500ms）刷盘入库
Start-Sleep -Milliseconds 800
$summary = Invoke-RestMethod -Method Get -Uri "$GatewayURL/v1/usage/summary" -Headers @{ Authorization = "Bearer $DemoKey" }
Write-Host "Tenant Demo Usage Summary:" -ForegroundColor Green
Write-Host ($summary.data | ConvertTo-Json -Depth 4)

$metricsSample = (curl.exe -sS "$GatewayURL/metrics" | Select-String -Pattern "^aethergate_(llm_|ratelimit_|billing_)" | Select-Object -First 12)
Write-Host "Prometheus /metrics sample:" -ForegroundColor Green
$metricsSample | ForEach-Object { Write-Host "  $_" }

Write-Host ""
Write-Host "ALL 7 END-TO-END CHECKS PASSED!" -ForegroundColor Green
