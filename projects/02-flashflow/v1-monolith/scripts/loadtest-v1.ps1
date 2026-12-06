# ==============================================================================
# FlashFlow V1 一键联动 GoPulse 压测与瓶颈复现脚本（Windows PowerShell 5.1+）
#
# 前置条件：
#   1. 已在 infra/ 目录启动核心底座：docker compose --profile core up -d
#   2. 已在另一终端启动 FlashFlow V1：
#      Set-Location projects/02-flashflow/v1-monolith
#      $env:DB_MAX_CONNS="15"; $env:DB_QUERY_TIMEOUT="1500ms"; go run ./cmd/server
#
# 用法：
#   Set-Location projects/02-flashflow/v1-monolith
#   powershell -ExecutionPolicy Bypass -File .\scripts\loadtest-v1.ps1
# ==============================================================================

$ErrorActionPreference = "Stop"

$BaseURL = if ($env:FLASHFLOW_URL) { $env:FLASHFLOW_URL } else { "http://127.0.0.1:8081" }
$RepoRoot = Resolve-Path (Join-Path $PSScriptRoot "..\..\..\..")
$GoPulseDir = Join-Path $RepoRoot "projects\01-gopulse"
$GoPulseBin = Join-Path $GoPulseDir "gopulse.exe"

Write-Host "======================================================================" -ForegroundColor Cyan
Write-Host "  FlashFlow V1 x GoPulse 压测诊断实验（目标: $BaseURL）" -ForegroundColor Cyan
Write-Host "======================================================================" -ForegroundColor Cyan

# 1. 检查 FlashFlow V1 就绪探针
Write-Host "`n[1/7] 检查 /readyz 依赖就绪状态..." -ForegroundColor Yellow
$ready = Invoke-RestMethod -Uri "$BaseURL/readyz" -Method Get
Write-Host "  -> /readyz OK: $($ready.data.status)" -ForegroundColor Green

# 2. 编译项目一 GoPulse（若不存在）
if (-not (Test-Path $GoPulseBin)) {
    Write-Host "`n[2/7] 编译项目一 GoPulse 压测引擎..." -ForegroundColor Yellow
    Push-Location $GoPulseDir
    try {
        go build -o gopulse.exe ./cmd/gopulse
        if ($LASTEXITCODE -ne 0) { throw "go build gopulse failed" }
    } finally {
        Pop-Location
    }
} else {
    Write-Host "`n[2/7] 复用已编译的 GoPulse: $GoPulseBin" -ForegroundColor Green
}

# 3. 登录管理员与普通压测买家，获取 JWT Access Token
Write-Host "`n[3/7] 登录预设账号获取 JWT Access Token..." -ForegroundColor Yellow
$adminLogin = Invoke-RestMethod -Uri "$BaseURL/api/v1/auth/login" -Method Post `
    -ContentType "application/json" `
    -Body '{"email":"admin@flashflow.dev","password":"Admin#2026"}'
$adminToken = $adminLogin.data.tokens.access_token

$userLogin = Invoke-RestMethod -Uri "$BaseURL/api/v1/auth/login" -Method Post `
    -ContentType "application/json" `
    -Body '{"email":"demo@flashflow.dev","password":"User#2026"}'
$userToken = $userLogin.data.tokens.access_token
Write-Host "  -> 登录成功（admin + demo user JWT 已签发）" -ForegroundColor Green

function Reset-ProductStock {
    param([int]$ProductId, [int]$Stock)
    $headers = @{ Authorization = "Bearer $adminToken" }
    $body = "{`"stock`":$Stock,`"clear_orders`":true}"
    $null = Invoke-RestMethod -Uri "$BaseURL/api/v1/admin/products/$ProductId/reset-stock" `
        -Method Post -Headers $headers -ContentType "application/json" -Body $body
}

function Get-ProductStats {
    param([int]$ProductId)
    $headers = @{ Authorization = "Bearer $adminToken" }
    $res = Invoke-RestMethod -Uri "$BaseURL/api/v1/admin/products/$ProductId/stats" `
        -Method Get -Headers $headers
    return $res.data
}

function Get-PoolMetricsSummary {
    $raw = (Invoke-WebRequest -UseBasicParsing -Uri "$BaseURL/metrics").Content
    $lines = $raw -split "`n" | Where-Object {
        $_ -match "^flashflow_db_pool_(max_conns|empty_acquire_total|acquire_duration_seconds_total)" -or
        $_ -match "^flashflow_seckill_requests_total" -or
        $_ -match "^flashflow_cache_requests_total"
    }
    return ($lines -join "`n")
}

# 4. 实验 A：商品详情读热点基线（Redis Cache-Aside）
Write-Host "`n[4/7] 实验 A（读基线）：GET /api/v1/products/1（Redis Cache-Aside, -c 60 -n 600）" -ForegroundColor Cyan
& $GoPulseBin -c 60 -n 600 "$BaseURL/api/v1/products/1"

# 5. 实验 B：unsafe 无锁模式 -> 复现丢失更新严重超卖
Write-Host "`n[5/7] 实验 B（反面教材）：unsafe 无锁秒杀（库存 50, -c 60 -n 150, work_ms=10）" -ForegroundColor Cyan
Reset-ProductStock -ProductId 1 -Stock 50
& $GoPulseBin -m POST -c 60 -n 150 --timeout 5s `
    -H "Content-Type: application/json" `
    -H "Authorization: Bearer $userToken" `
    -b '{\"product_id\":1,\"quantity\":1,\"mode\":\"unsafe\",\"work_ms\":10}' `
    "$BaseURL/api/v1/orders/seckill"
$statsUnsafe = Get-ProductStats -ProductId 1
Write-Host ("  [对账结论-unsafe] 初始库存={0}, 剩余库存={1}, 实卖订单数={2}, 超卖件数={3}" -f `
    $statsUnsafe.total_stock, $statsUnsafe.available_stock, $statsUnsafe.total_sold, $statsUnsafe.oversold_count) -ForegroundColor Red

# 6. 实验 C：pessimistic（SELECT FOR UPDATE）纯热点行锁 vs 事务内模拟耗时打满连接池
Write-Host "`n[6/7] 实验 C1（V1 默认行锁）：pessimistic 纯热点（库存 50, -c 60 -n 250, work_ms=0）" -ForegroundColor Cyan
Reset-ProductStock -ProductId 1 -Stock 50
& $GoPulseBin -m POST -c 60 -n 250 --timeout 5s `
    -H "Content-Type: application/json" `
    -H "Authorization: Bearer $userToken" `
    -b '{\"product_id\":1,\"quantity\":1,\"mode\":\"pessimistic\",\"work_ms\":0}' `
    "$BaseURL/api/v1/orders/seckill"
$statsPess0 = Get-ProductStats -ProductId 1
Write-Host ("  [对账结论-pessimistic 0ms] 初始库存={0}, 剩余库存={1}, 实卖订单数={2}, 超卖件数={3}" -f `
    $statsPess0.total_stock, $statsPess0.available_stock, $statsPess0.total_sold, $statsPess0.oversold_count) -ForegroundColor Green

Write-Host "`n[6b/7] 实验 C2（打爆连接池复现）：pessimistic + 事务内 30ms 业务耗时（库存 100, -c 80 -n 300, work_ms=30）" -ForegroundColor Cyan
Reset-ProductStock -ProductId 1 -Stock 100
& $GoPulseBin -m POST -c 80 -n 300 --timeout 5s `
    -H "Content-Type: application/json" `
    -H "Authorization: Bearer $userToken" `
    -b '{\"product_id\":1,\"quantity\":1,\"mode\":\"pessimistic\",\"work_ms\":30}' `
    "$BaseURL/api/v1/orders/seckill"
$statsPess30 = Get-ProductStats -ProductId 1
Write-Host ("  [对账结论-pessimistic 30ms] 初始库存={0}, 剩余库存={1}, 实卖订单数={2}, 超卖件数={3}" -f `
    $statsPess30.total_stock, $statsPess30.available_stock, $statsPess30.total_sold, $statsPess30.oversold_count) -ForegroundColor Yellow

# 7. 实验 D：optimistic 乐观锁 CAS 冲突风暴对比
Write-Host "`n[7/7] 实验 D（乐观锁对比）：optimistic version CAS（库存 50, -c 60 -n 250, work_ms=0）" -ForegroundColor Cyan
Reset-ProductStock -ProductId 1 -Stock 50
& $GoPulseBin -m POST -c 60 -n 250 --timeout 5s `
    -H "Content-Type: application/json" `
    -H "Authorization: Bearer $userToken" `
    -b '{\"product_id\":1,\"quantity\":1,\"mode\":\"optimistic\",\"work_ms\":0}' `
    "$BaseURL/api/v1/orders/seckill"
$statsOpt = Get-ProductStats -ProductId 1
Write-Host ("  [对账结论-optimistic] 初始库存={0}, 剩余库存={1}, 实卖订单数={2}, 超卖件数={3}" -f `
    $statsOpt.total_stock, $statsOpt.available_stock, $statsOpt.total_sold, $statsOpt.oversold_count) -ForegroundColor Magenta

Write-Host "`n================ Prometheus /metrics 关键瓶颈证据 ================" -ForegroundColor Cyan
Write-Host (Get-PoolMetricsSummary)

# 恢复默认 50 库存
Reset-ProductStock -ProductId 1 -Stock 50
Write-Host "`n实验完成！商品 #1 已恢复至初始 50 库存。" -ForegroundColor Green
