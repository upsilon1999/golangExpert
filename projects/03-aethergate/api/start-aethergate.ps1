<#
.SYNOPSIS
    一键编译并启动 AetherGate 阶段 A 服务：mockllm (:8084) + aethergate-server (:8083)
.EXAMPLE
    # 默认连接本机 Docker PostgreSQL + Redis（需先在 infra/ 执行 docker compose --profile core up -d）
    powershell -ExecutionPolicy Bypass -File .\api\start-aethergate.ps1

    # 零 Docker 极速演练模式（内存存储 + 内存限流，3 秒体验完整网关）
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

Write-Host "[1/3] Compiling mockllm and aethergate-server..." -ForegroundColor Cyan
go build -o (Join-Path $BinDir "mockllm.exe") ./cmd/mockllm
if ($LASTEXITCODE -ne 0) { throw "Failed to build mockllm" }

go build -o (Join-Path $BinDir "server.exe") ./cmd/server
if ($LASTEXITCODE -ne 0) { throw "Failed to build server" }

Write-Host "[2/3] Starting mockllm on :8084..." -ForegroundColor Cyan
$mockOut = Join-Path $BinDir "mockllm.log"
$mockErr = Join-Path $BinDir "mockllm.err.log"
$mockProc = Start-Process -FilePath (Join-Path $BinDir "mockllm.exe") `
    -WorkingDirectory $ProjectRoot `
    -RedirectStandardOutput $mockOut `
    -RedirectStandardError $mockErr `
    -PassThru -WindowStyle Hidden
Set-Content -Path (Join-Path $PidDir "mockllm.pid") -Value $mockProc.Id

Write-Host "[3/3] Starting aethergate-server on :8083 (StoreMode=$StoreMode)..." -ForegroundColor Cyan
$env:AETHERGATE_STORE_MODE = $StoreMode
$srvOut = Join-Path $BinDir "server.log"
$srvErr = Join-Path $BinDir "server.err.log"
$srvProc = Start-Process -FilePath (Join-Path $BinDir "server.exe") `
    -WorkingDirectory $ProjectRoot `
    -RedirectStandardOutput $srvOut `
    -RedirectStandardError $srvErr `
    -PassThru -WindowStyle Hidden
Set-Content -Path (Join-Path $PidDir "server.pid") -Value $srvProc.Id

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

Write-Host ""
Write-Host "AetherGate is READY!" -ForegroundColor Green
Write-Host "  Gateway API : http://127.0.0.1:8083  (Demo Key: ag-demo-key-2026 | Tight Key: ag-tight-key-2026)"
Write-Host "  Mock LLM    : http://127.0.0.1:8084  (Stats: http://127.0.0.1:8084/mock/stats)"
Write-Host "  Admin Key   : ag-admin-2026"
Write-Host "  Logs        : $BinDir\server.log , $BinDir\mockllm.log"
Write-Host "  Next step   : powershell -ExecutionPolicy Bypass -File .\api\test-gateway.ps1"
