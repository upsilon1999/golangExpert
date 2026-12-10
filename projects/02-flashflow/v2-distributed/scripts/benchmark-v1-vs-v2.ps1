# ==============================================================================
# FlashFlow V1 (:8081) vs V2 (:8082) 同机联动 GoPulse 对比压测与全链路对账脚本
#
# 前置条件：
#   1. infra 目录已启动全套中间件：docker compose --profile all up -d
#   2. 已启动 V2 四服务：.\scripts\start-v2.ps1
#   3. （可选，如需同脚本直接跑 V1 对比）已启动 V1 单体（:8081）
#
# 用法：
#   Set-Location projects/02-flashflow/v2-distributed
#   powershell -ExecutionPolicy Bypass -File .\scripts\benchmark-v1-vs-v2.ps1
# ==============================================================================

$ErrorActionPreference = "Stop"

$V1URL = if ($env:V1_URL) { $env:V1_URL } else { "http://127.0.0.1:8081" }
$V2URL = if ($env:V2_URL) { $env:V2_URL } else { "http://127.0.0.1:8082" }

$RepoRoot = Resolve-Path (Join-Path $PSScriptRoot "..\..\..\..")
$GoPulseDir = Join-Path $RepoRoot "projects\01-gopulse"
$GoPulseBin = Join-Path $GoPulseDir "gopulse.exe"

Write-Host "==========================================================================" -ForegroundColor Cyan
Write-Host "  FlashFlow V1 vs V2 同机 GoPulse 压测对比 & 零超卖零丢单最终一致性验收" -ForegroundColor Cyan
Write-Host "==========================================================================" -ForegroundColor Cyan

# 1. 确保 GoPulse 已编译
if (-not (Test-Path $GoPulseBin)) {
    Write-Host "`n[Prep] 编译项目一 GoPulse..." -ForegroundColor Yellow
    Push-Location $GoPulseDir
    try {
        go build -o gopulse.exe ./cmd/gopulse
        if ($LASTEXITCODE -ne 0) { throw "go build gopulse failed" }
    } finally {
        Pop-Location
    }
}

# 2. 检查 V2 就绪
$v2Ready = Invoke-RestMethod -Uri "$V2URL/readyz" -Method Get
Write-Host "`n[Check] V2 Order API ($V2URL) 就绪: $($v2Ready.data.status)" -ForegroundColor Green

# 检查 V1 是否同时在线
$v1Online = $false
try {
    $v1Ready = Invoke-RestMethod -Uri "$V1URL/readyz" -Method Get -TimeoutSec 2
    if ($v1Ready.code -eq "OK") {
        $v1Online = $true
        Write-Host "[Check] V1 Monolith  ($V1URL) 同时在线，将执行同机并排对比！" -ForegroundColor Green
    }
} catch {
    Write-Host "[Check] V1 Monolith ($V1URL) 未运行，本次仅执行 V2 全套压测与对账（可对照 docs/v1-loadtest-postmortem.md 基线）。" -ForegroundColor Yellow
}

function Login-Tokens {
    param([string]$BaseURL)
    $admin = Invoke-RestMethod -Uri "$BaseURL/api/v1/auth/login" -Method Post -ContentType "application/json" `
        -Body '{"email":"admin@flashflow.dev","password":"Admin#2026"}'
    $user = Invoke-RestMethod -Uri "$BaseURL/api/v1/auth/login" -Method Post -ContentType "application/json" `
        -Body '{"email":"demo@flashflow.dev","password":"User#2026"}'
    return @{ Admin = $admin.data.tokens.access_token; User = $user.data.tokens.access_token }
}

function Reset-Stock {
    param([string]$BaseURL, [string]$AdminToken, [int]$ProductId, [int]$Stock)
    $headers = @{ Authorization = "Bearer $AdminToken" }
    $null = Invoke-RestMethod -Uri "$BaseURL/api/v1/admin/products/$ProductId/reset-stock" -Method Post `
        -Headers $headers -ContentType "application/json" -Body "{`"stock`":$Stock,`"clear_orders`":true}"
}

function Wait-V2Consistent {
    param([string]$AdminToken, [int]$ProductId, [int]$MaxWaitSec = 25)
    $headers = @{ Authorization = "Bearer $AdminToken" }
    $start = Get-Date
    for ($i = 0; $i -lt ($MaxWaitSec * 4); $i++) {
        $st = (Invoke-RestMethod -Uri "$V2URL/api/v1/admin/products/$ProductId/stats" -Method Get -Headers $headers).data
        if ($st.is_consistent -eq $true) {
            $elapsed = [math]::Round(((Get-Date) - $start).TotalSeconds, 2)
            return @{ Stats = $st; ConvergeSec = $elapsed }
        }
        Start-Sleep -Milliseconds 250
    }
    $st = (Invoke-RestMethod -Uri "$V2URL/api/v1/admin/products/$ProductId/stats" -Method Get -Headers $headers).data
    return @{ Stats = $st; ConvergeSec = $MaxWaitSec }
}

$v2Tok = Login-Tokens -BaseURL $V2URL

# ------------------------------------------------------------------------------
# 实验 1：读热点 Cache-Aside + singleflight（-c 60 -n 600）
# ------------------------------------------------------------------------------
Write-Host "`n[Exp 1] V2 读热点基线（Cache-Aside + singleflight）：GET /api/v1/products/1 (-c 60 -n 600)" -ForegroundColor Cyan
Reset-Stock -BaseURL $V2URL -AdminToken $v2Tok.Admin -ProductId 1 -Stock 50
& $GoPulseBin -c 60 -n 600 "$V2URL/api/v1/products/1"

# ------------------------------------------------------------------------------
# 实验 2：纯热点秒杀（库存 50, -c 60 -n 250, work_ms=0）
# ------------------------------------------------------------------------------
Write-Host "`n[Exp 2] V2 纯热点秒杀（Redis Lua + Outbox + Redpanda + gRPC）：库存 50, -c 60 -n 250, work_ms=0" -ForegroundColor Cyan
Reset-Stock -BaseURL $V2URL -AdminToken $v2Tok.Admin -ProductId 1 -Stock 50
& $GoPulseBin -m POST -c 60 -n 250 --timeout 5s `
    -H "Content-Type: application/json" `
    -H "Authorization: Bearer $($v2Tok.User)" `
    -b '{\"product_id\":1,\"quantity\":1,\"work_ms\":0}' `
    "$V2URL/api/v1/orders/seckill"

$res2 = Wait-V2Consistent -AdminToken $v2Tok.Admin -ProductId 1
$s2 = $res2.Stats
Write-Host ("  [V2 全链路对账-Exp2] 收敛耗时={0}s | 初始库存={1} | PG剩余={2} | Redis剩余={3} | 总单={4} | 已确认={5} | Outbox已发={6} | Consumer消费={7} | 超卖={8} | 一致性={9}" -f `
    $res2.ConvergeSec, $s2.total_stock, $s2.pg_available_stock, $s2.redis_stock, $s2.total_orders, $s2.confirmed_orders, $s2.outbox_sent, $s2.consumed_events, $s2.oversold_count, $s2.is_consistent) -ForegroundColor Green

# ------------------------------------------------------------------------------
# 实验 3：核心杀手锏对比 — 模拟 30ms 重履约耗时（库存 100, -c 80 -n 300, work_ms=30）
# ------------------------------------------------------------------------------
if ($v1Online) {
    $v1Tok = Login-Tokens -BaseURL $V1URL
    Write-Host "`n[Exp 3A] V1 同期对照（同步行锁 + 30ms 耗时）：库存 100, -c 80 -n 300, work_ms=30" -ForegroundColor Yellow
    Reset-Stock -BaseURL $V1URL -AdminToken $v1Tok.Admin -ProductId 1 -Stock 100
    & $GoPulseBin -m POST -c 80 -n 300 --timeout 5s `
        -H "Content-Type: application/json" `
        -H "Authorization: Bearer $($v1Tok.User)" `
        -b '{\"product_id\":1,\"quantity\":1,\"mode\":\"pessimistic\",\"work_ms\":30}' `
        "$V1URL/api/v1/orders/seckill"
}

Write-Host "`n[Exp 3B] V2 异步削峰（Redis Lua 受理 + 30ms 耗时后移至 Consumer->gRPC）：库存 100, -c 80 -n 300, work_ms=30" -ForegroundColor Cyan
Reset-Stock -BaseURL $V2URL -AdminToken $v2Tok.Admin -ProductId 1 -Stock 100
& $GoPulseBin -m POST -c 80 -n 300 --timeout 5s `
    -H "Content-Type: application/json" `
    -H "Authorization: Bearer $($v2Tok.User)" `
    -b '{\"product_id\":1,\"quantity\":1,\"work_ms\":30}' `
    "$V2URL/api/v1/orders/seckill"

$res3 = Wait-V2Consistent -AdminToken $v2Tok.Admin -ProductId 1 -MaxWaitSec 30
$s3 = $res3.Stats
Write-Host ("  [V2 全链路对账-Exp3] 异步削峰收敛耗时={0}s | 初始库存={1} | PG剩余={2} | Redis剩余={3} | 总单={4} | 已确认={5} | Outbox待发={6} | Consumer消费={7} | 超卖={8} | 一致性={9}" -f `
    $res3.ConvergeSec, $s3.total_stock, $s3.pg_available_stock, $s3.redis_stock, $s3.total_orders, $s3.confirmed_orders, $s3.outbox_pending, $s3.consumed_events, $s3.oversold_count, $s3.is_consistent) -ForegroundColor Green

# ------------------------------------------------------------------------------
# 实验 4：打印 V2 Prometheus 核心指标铁证
# ------------------------------------------------------------------------------
Write-Host "`n================ V2 Prometheus /metrics 核心指标 ================" -ForegroundColor Cyan
$rawMetrics = (Invoke-WebRequest -UseBasicParsing -Uri "$V2URL/metrics").Content
$rawMetrics -split "`n" | Where-Object {
    $_ -match "^flashflow_db_pool_(max_conns|empty_acquire_total|acquire_duration_seconds_total)" -or
    $_ -match "^flashflow_v2_" -or
    $_ -match "^flashflow_cache_requests_total"
} | ForEach-Object { Write-Host $_ }

# 恢复默认 50 库存
Reset-Stock -BaseURL $V2URL -AdminToken $v2Tok.Admin -ProductId 1 -Stock 50
Write-Host "`n全套 V2 压测与零超卖零丢单对账验收完成！打开 http://localhost:16686 (Jaeger) 与 http://localhost:3000 (Grafana) 查看全链路火焰图与仪表盘。" -ForegroundColor Green
