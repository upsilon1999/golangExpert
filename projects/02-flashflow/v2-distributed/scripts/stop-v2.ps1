# ==============================================================================
# FlashFlow V2 一键优雅停止全部四个服务进程（Windows PowerShell 5.1+）
# ==============================================================================

$Root = Resolve-Path (Join-Path $PSScriptRoot "..")
$PidFile = Join-Path $Root ".v2-pids.json"

if (-not (Test-Path $PidFile)) {
    Write-Host "未找到 .v2-pids.json，没有需要停止的后台 V2 进程。" -ForegroundColor Yellow
    exit 0
}

$entries = Get-Content -Path $PidFile -Raw | ConvertFrom-Json
foreach ($e in $entries) {
    $proc = Get-Process -Id $e.pid -ErrorAction SilentlyContinue
    if ($proc) {
        Stop-Process -Id $e.pid -Force -ErrorAction SilentlyContinue
        Write-Host "  -> stopped $($e.name) (PID=$($e.pid))" -ForegroundColor Yellow
    }
}
Remove-Item -Path $PidFile -Force -ErrorAction SilentlyContinue
Write-Host "FlashFlow V2 全部服务已停止。" -ForegroundColor Green
