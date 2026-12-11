<#
.SYNOPSIS
    一键编译并启动 AetherGate 全量服务：mockllm (:8084) + aethergate-server (:8083) + aethergate-worker (:8086)
.EXAMPLE
    # 默认连接本机 Docker PostgreSQL (pgvector) + Redis 7（需先在 infra/ 执行 docker compose --profile core up -d）
    powershell -ExecutionPolicy Bypass -File .\api\start-aethergate.ps1

    # 零 Docker 极速演练模式（内存存储 + 内嵌异步 Worker，3 秒体验完整网关 + RAG + Agent）
    powershell -ExecutionPolicy Bypass -File .\api\start-aethergate.ps1 -StoreMode memory
#>
param(
    [ValidateSet("postgres", "memory")]
    [string]$StoreMode = "postgres"
)

$ErrorActionPreference = "Stop"
$ProjectRoot = Split-Path -Parent $PSScriptRoot
Set-Location $ProjectRoot

$BinDir = Join-Path $ProjectRoot "bin"
$PidDir = Join-Path $ProjectRoot ".pids"
New-Item -ItemType Directory -Force -Path $BinDir, $PidDir | Out-Null

# 先清理可能残留的旧进程
& (Join-Path $PSScriptRoot "stop-aethergate.ps1")

Write-Host "[1/4] Compiling mockllm, aethergate-server, and aethergate-worker..." -ForegroundColor Cyan
go build -o (Join-Path $BinDir "mockllm.exe") ./cmd/mockllm
if ($LASTEXITCODE -ne 0) { throw "Failed to build mockllm" }

go build -o (Join-Path $BinDir "server.exe") ./cmd/server
if ($LASTEXITCODE -ne 0) { throw "Failed to build server" }

if ($StoreMode -eq "postgres") {
    go build -o (Join-Path $BinDir "worker.exe") ./cmd/worker
    if ($LASTEXITCODE -ne 0) { throw "Failed to build worker" }
}

Write-Host "[2/4] Starting mockllm on :8084..." -ForegroundColor Cyan
$mockOut = Join-Path $BinDir "mockllm.log"
$mockErr = Join-Path $BinDir "mockllm.err.log"
$mockProc = Start-Process -FilePath (Join-Path $BinDir "mockllm.exe") `
    -WorkingDirectory $ProjectRoot `
    -RedirectStandardOutput $mockOut `
    -RedirectStandardError $mockErr `
    -PassThru -WindowStyle Hidden
Set-Content -Path (Join-Path $PidDir "mockllm.pid") -Value $mockProc.Id

Write-Host "[3/4] Starting aethergate-server on :8083 (StoreMode=$StoreMode)..." -ForegroundColor Cyan
$env:AETHERGATE_STORE_MODE = $StoreMode
$srvOut = Join-Path $BinDir "server.log"
$srvErr = Join-Path $BinDir "server.err.log"
$srvProc = Start-Process -FilePath (Join-Path $BinDir "server.exe") `
    -WorkingDirectory $ProjectRoot `
    -RedirectStandardOutput $srvOut `
    -RedirectStandardError $srvErr `
    -PassThru -WindowStyle Hidden
Set-Content -Path (Join-Path $PidDir "server.pid") -Value $srvProc.Id

if ($StoreMode -eq "postgres") {
    Write-Host "[4/4] Starting aethergate-worker on :8086 (Redis Streams + pgvector RAG + Agent)..." -ForegroundColor Cyan
    $wrkOut = Join-Path $BinDir "worker.log"
    $wrkErr = Join-Path $BinDir "worker.err.log"
    $wrkProc = Start-Process -FilePath (Join-Path $BinDir "worker.exe") `
        -WorkingDirectory $ProjectRoot `
        -RedirectStandardOutput $wrkOut `
        -RedirectStandardError $wrkErr `
        -PassThru -WindowStyle Hidden
    Set-Content -Path (Join-Path $PidDir "worker.pid") -Value $wrkProc.Id
} else {
    Write-Host "[4/4] Memory mode enabled: embedded async worker running inside server (:8083)." -ForegroundColor Yellow
}

function Wait-Healthy {
    param([string]$Url, [string]$Name, [int]$TimeoutSec = 15)
    $deadline = (Get-Date).AddSeconds($TimeoutSec)
    while ((Get-Date) -lt $deadline) {
        try {
            $resp = Invoke-RestMethod -Uri $Url -TimeoutSec 2
            if ($resp.status -eq "ok") {
                Write-Host "  [OK] $Name is healthy ($Url)" -ForegroundColor Green
                return
            }
        } catch {
            Start-Sleep -Milliseconds 300
        }
    }
    throw "$Name failed to become healthy within ${TimeoutSec}s. Check logs in $BinDir"
}

Wait-Healthy -Url "http://127.0.0.1:8084/healthz" -Name "mockllm (:8084)"
Wait-Healthy -Url "http://127.0.0.1:8083/healthz" -Name "aethergate-server (:8083)"
if ($StoreMode -eq "postgres") {
    Wait-Healthy -Url "http://127.0.0.1:8086/healthz" -Name "aethergate-worker (:8086)"
}

Write-Host ""
Write-Host "AetherGate (Phase A + Phase B) is READY!" -ForegroundColor Green
Write-Host "  Gateway API : http://127.0.0.1:8083  (Demo Key: ag-demo-key-2026 | Tight Key: ag-tight-key-2026)"
Write-Host "  Mock LLM    : http://127.0.0.1:8084  (Stats: http://127.0.0.1:8084/mock/stats)"
if ($StoreMode -eq "postgres") {
    Write-Host "  Async Worker: http://127.0.0.1:8086  (Health: /healthz | Metrics: /metrics)"
}
Write-Host "  Admin Key   : ag-admin-2026"
Write-Host "  Logs        : $BinDir\server.log , $BinDir\worker.log , $BinDir\mockllm.log"
Write-Host "  Phase A Test: powershell -ExecutionPolicy Bypass -File .\api\test-gateway.ps1"
Write-Host "  Phase B Test: powershell -ExecutionPolicy Bypass -File .\api\test-rag-and-agent.ps1"
