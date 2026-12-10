# ==============================================================================
# FlashFlow V2 四服务一键编译与启动脚本（Windows PowerShell 5.1+）
#
# 启动顺序：
#   1. inventory-rpc  (:9091 gRPC)
#   2. order-api      (:8082 HTTP + /metrics)
#   3. outbox-relay   (PG Outbox -> Redpanda)
#   4. order-consumer (Redpanda -> inventory-rpc gRPC -> PG confirm)
#
# 用法：
#   Set-Location projects/02-flashflow/v2-distributed
#   powershell -ExecutionPolicy Bypass -File .\scripts\start-v2.ps1
# ==============================================================================

$ErrorActionPreference = "Stop"

$Root = Resolve-Path (Join-Path $PSScriptRoot "..")
$BinDir = Join-Path $Root "bin"
$PidFile = Join-Path $Root ".v2-pids.json"

New-Item -ItemType Directory -Force -Path $BinDir | Out-Null

# 先清理可能残留的旧进程
if (Test-Path $PidFile) {
    powershell -ExecutionPolicy Bypass -File (Join-Path $PSScriptRoot "stop-v2.ps1")
}

Push-Location $Root
try {
    Write-Host "[1/3] 编译 FlashFlow V2 四个核心服务二进制..." -ForegroundColor Yellow
    $services = @(
        @{ Name = "inventory-rpc";  Pkg = "./cmd/inventory-rpc" },
        @{ Name = "order-api";      Pkg = "./cmd/order-api" },
        @{ Name = "outbox-relay";   Pkg = "./cmd/outbox-relay" },
        @{ Name = "order-consumer"; Pkg = "./cmd/order-consumer" }
    )
    foreach ($svc in $services) {
        $outExe = Join-Path $BinDir "$($svc.Name).exe"
        go build -o $outExe $svc.Pkg
        if ($LASTEXITCODE -ne 0) { throw "go build $($svc.Name) failed" }
        Write-Host "  -> built $outExe" -ForegroundColor Green
    }

    Write-Host "`n[2/3] 后台启动四个服务进程（日志写入 bin/*.log）..." -ForegroundColor Yellow
    $pids = @()
    foreach ($svc in $services) {
        $exe = Join-Path $BinDir "$($svc.Name).exe"
        $outLog = Join-Path $BinDir "$($svc.Name).out.log"
        $errLog = Join-Path $BinDir "$($svc.Name).err.log"
        $proc = Start-Process -FilePath $exe -WorkingDirectory $Root `
            -RedirectStandardOutput $outLog -RedirectStandardError $errLog `
            -WindowStyle Hidden -PassThru
        $pids += @{ name = $svc.Name; pid = $proc.Id }
        Write-Host "  -> started $($svc.Name) (PID=$($proc.Id))" -ForegroundColor Cyan
        Start-Sleep -Milliseconds 600
    }
    $pids | ConvertTo-Json | Set-Content -Path $PidFile -Encoding UTF8

    Write-Host "`n[3/3] 等待 order-api (:8082) /readyz 就绪..." -ForegroundColor Yellow
    $ready = $false
    for ($i = 0; $i -lt 30; $i++) {
        try {
            $resp = Invoke-RestMethod -Uri "http://127.0.0.1:8082/readyz" -Method Get -TimeoutSec 2
            if ($resp.code -eq "OK") {
                $ready = $true
                break
            }
        } catch {
            Start-Sleep -Milliseconds 500
        }
    }
    if (-not $ready) {
        throw "order-api did not become ready within 15s; check bin/order-api.out.log and .err.log"
    }

    Write-Host "`nFlashFlow V2 四服务已全部启动就绪！" -ForegroundColor Green
    Write-Host "  - Order API      : http://127.0.0.1:8082 (Prometheus: /metrics)"
    Write-Host "  - Inventory gRPC : 127.0.0.1:9091"
    Write-Host "  - Redpanda UI    : http://localhost:8085"
    Write-Host "  - Jaeger UI      : http://localhost:16686"
    Write-Host "  - Grafana UI     : http://localhost:3000 (admin/admin)"
    Write-Host "  - 停止全部服务   : powershell -ExecutionPolicy Bypass -File .\scripts\stop-v2.ps1"
} finally {
    Pop-Location
}
