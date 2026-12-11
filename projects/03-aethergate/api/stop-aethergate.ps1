<#
.SYNOPSIS
    一键停止由 start-aethergate.ps1 启动的 server、worker 与 mockllm 进程
#>
$ProjectRoot = Split-Path -Parent $PSScriptRoot
$PidDir = Join-Path $ProjectRoot ".pids"

if (-not (Test-Path $PidDir)) {
    Write-Host "No running AetherGate PID files found." -ForegroundColor Yellow
    exit 0
}

foreach ($name in @("worker", "server", "mockllm")) {
    $pidFile = Join-Path $PidDir "$name.pid"
    if (Test-Path $pidFile) {
        $procId = (Get-Content $pidFile -ErrorAction SilentlyContinue | Select-Object -First 1)
        if ($procId -match '^\d+$') {
            $p = Get-Process -Id ([int]$procId) -ErrorAction SilentlyContinue
            if ($p) {
                Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
                Write-Host "Stopped $name (PID=$procId)" -ForegroundColor Yellow
            }
        }
        Remove-Item -Path $pidFile -Force -ErrorAction SilentlyContinue
    }
}
