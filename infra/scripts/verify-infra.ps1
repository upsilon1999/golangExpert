<#
.SYNOPSIS
    Verify golangExpert local Docker infrastructure by profile (Windows PowerShell 5.1+ compatible).

.DESCRIPTION
    Checks container health, PostgreSQL databases & extensions (vector + pg_stat_statements),
    Redis connectivity, Redpanda cluster health & Console UI, and Observability endpoints
    (OTel Collector, Prometheus, Grafana, Jaeger).

.EXAMPLE
    .\scripts\verify-infra.ps1 -Profile core
    .\scripts\verify-infra.ps1 -Profile mq
    .\scripts\verify-infra.ps1 -Profile observability
    .\scripts\verify-infra.ps1 -Profile all
#>
param(
    [ValidateSet("core", "mq", "observability", "all")]
    [string]$Profile = "core"
)

$ErrorActionPreference = "Continue"
$script:FailedCount = 0
$script:PassedCount = 0

function Write-CheckResult {
    param(
        [string]$Name,
        [bool]$Passed,
        [string]$Detail
    )
    if ($Passed) {
        $script:PassedCount++
        Write-Host ("[PASS] {0,-38} {1}" -f $Name, $Detail) -ForegroundColor Green
    } else {
        $script:FailedCount++
        Write-Host ("[FAIL] {0,-38} {1}" -f $Name, $Detail) -ForegroundColor Red
    }
}

function Test-TcpPort {
    param(
        [string]$HostName = "127.0.0.1",
        [int]$Port
    )
    $client = New-Object System.Net.Sockets.TcpClient
    try {
        $async = $client.BeginConnect($HostName, $Port, $null, $null)
        $connected = $async.AsyncWaitHandle.WaitOne(2000, $false)
        if ($connected -and $client.Connected) {
            $client.EndConnect($async)
            return $true
        }
        return $false
    } catch {
        return $false
    } finally {
        $client.Close()
    }
}

function Test-HttpOk {
    param(
        [string]$Url
    )
    try {
        $resp = Invoke-WebRequest -Uri $Url -UseBasicParsing -TimeoutSec 5
        return ($resp.StatusCode -ge 200 -and $resp.StatusCode -lt 400)
    } catch {
        return $false
    }
}

function Get-EnvOrDefault {
    param(
        [hashtable]$EnvMap,
        [string]$Key,
        [string]$DefaultValue
    )
    if ($EnvMap.ContainsKey($Key) -and -not [string]::IsNullOrWhiteSpace($EnvMap[$Key])) {
        return $EnvMap[$Key]
    }
    return $DefaultValue
}

# Load infra/.env if present so customized ports/credentials are respected
$infraDir = Split-Path -Parent $PSScriptRoot
$envFile = Join-Path $infraDir ".env"
$envMap = @{}
if (Test-Path $envFile) {
    Get-Content $envFile | ForEach-Object {
        $line = $_.Trim()
        if ($line -and -not $line.StartsWith("#") -and $line.Contains("=")) {
            $parts = $line.Split("=", 2)
            $envMap[$parts[0].Trim()] = $parts[1].Trim()
        }
    }
}

$pgUser       = Get-EnvOrDefault $envMap "POSTGRES_USER" "postgres"
$pgDb         = Get-EnvOrDefault $envMap "POSTGRES_DB" "postgres"
$pgPort       = [int](Get-EnvOrDefault $envMap "POSTGRES_PORT" "5432")
$redisPort    = [int](Get-EnvOrDefault $envMap "REDIS_PORT" "6379")
$rpKafkaPort  = [int](Get-EnvOrDefault $envMap "REDPANDA_KAFKA_PORT" "19092")
$rpAdminPort  = [int](Get-EnvOrDefault $envMap "REDPANDA_ADMIN_PORT" "19644")
$rpConsolePt  = [int](Get-EnvOrDefault $envMap "REDPANDA_CONSOLE_PORT" "8085")
$otelGrpcPort = [int](Get-EnvOrDefault $envMap "OTEL_GRPC_PORT" "4317")
$otelHttpPort = [int](Get-EnvOrDefault $envMap "OTEL_HTTP_PORT" "4318")
$promPort     = [int](Get-EnvOrDefault $envMap "PROMETHEUS_PORT" "9090")
$grafanaPort  = [int](Get-EnvOrDefault $envMap "GRAFANA_PORT" "3000")
$jaegerPort   = [int](Get-EnvOrDefault $envMap "JAEGER_UI_PORT" "16686")

Write-Host "========================================================================" -ForegroundColor Cyan
Write-Host ("golangExpert Infrastructure Verification | Profile: {0}" -f $Profile) -ForegroundColor Cyan
Write-Host "========================================================================" -ForegroundColor Cyan

# Pre-check: Docker CLI & Daemon availability
$dockerInfoOut = docker info --format "{{.ServerVersion}}" 2>&1
if ($LASTEXITCODE -ne 0) {
    Write-CheckResult "Docker Daemon" $false "Docker Desktop is not running or inaccessible."
    exit 1
}
Write-CheckResult "Docker Daemon" $true ("Engine v{0}" -f ($dockerInfoOut | Select-Object -First 1))

# ---- Profile: core ----
if ($Profile -eq "core" -or $Profile -eq "all") {
    Write-Host "`n--- [core] PostgreSQL 16 (pgvector) & Redis 7 ---" -ForegroundColor Yellow

    $pgPortOk = Test-TcpPort -Port $pgPort
    Write-CheckResult ("PostgreSQL TCP :{0}" -f $pgPort) $pgPortOk ("localhost:{0}" -f $pgPort)

    $pgReady = docker exec gx-postgres pg_isready -U $pgUser -d $pgDb 2>&1
    Write-CheckResult "PostgreSQL pg_isready" ($LASTEXITCODE -eq 0) (($pgReady | Select-Object -First 1) -as [string])

    $preload = docker exec gx-postgres psql -U $pgUser -d $pgDb -tAc "SHOW shared_preload_libraries;" 2>&1
    $preloadOk = ($LASTEXITCODE -eq 0) -and ($preload -match "pg_stat_statements")
    Write-CheckResult "PostgreSQL shared_preload_libraries" $preloadOk ("value={0}" -f ($preload -join "").Trim())

    foreach ($dbName in @("flashflow", "aethergate")) {
        $exts = docker exec gx-postgres psql -U $pgUser -d $dbName -tAc "SELECT string_agg(extname, ',' ORDER BY extname) FROM pg_extension WHERE extname IN ('vector', 'pg_stat_statements');" 2>&1
        $extsStr = ($exts -join "").Trim()
        $extsOk = ($LASTEXITCODE -eq 0) -and ($extsStr -eq "pg_stat_statements,vector")
        Write-CheckResult ("PG DB '{0}' extensions" -f $dbName) $extsOk ("installed=[{0}]" -f $extsStr)
    }

    $redisPortOk = Test-TcpPort -Port $redisPort
    Write-CheckResult ("Redis TCP :{0}" -f $redisPort) $redisPortOk ("localhost:{0}" -f $redisPort)

    $redisPing = docker exec gx-redis redis-cli ping 2>&1
    $redisOk = ($LASTEXITCODE -eq 0) -and (($redisPing -join "").Trim() -eq "PONG")
    Write-CheckResult "Redis PING" $redisOk ("reply={0}" -f ($redisPing -join "").Trim())
}

# ---- Profile: mq ----
if ($Profile -eq "mq" -or $Profile -eq "all") {
    Write-Host "`n--- [mq] Redpanda (Kafka) & Redpanda Console ---" -ForegroundColor Yellow

    $rpKafkaOk = Test-TcpPort -Port $rpKafkaPort
    Write-CheckResult ("Redpanda Kafka TCP :{0}" -f $rpKafkaPort) $rpKafkaOk ("localhost:{0}" -f $rpKafkaPort)

    $rpAdminOk = Test-TcpPort -Port $rpAdminPort
    Write-CheckResult ("Redpanda Admin TCP :{0}" -f $rpAdminPort) $rpAdminOk ("localhost:{0}" -f $rpAdminPort)

    $rpHealth = docker exec gx-redpanda rpk cluster health 2>&1
    $rpHealthStr = ($rpHealth -join " ")
    $rpHealthOk = ($LASTEXITCODE -eq 0) -and ($rpHealthStr -match "Healthy:\s+true")
    Write-CheckResult "Redpanda rpk cluster health" $rpHealthOk ($(if ($rpHealthOk) { "Healthy: true" } else { $rpHealthStr }))

    $consoleUrl = "http://127.0.0.1:{0}/" -f $rpConsolePt
    $consoleOk = Test-HttpOk -Url $consoleUrl
    Write-CheckResult ("Redpanda Console :{0}" -f $rpConsolePt) $consoleOk $consoleUrl
}

# ---- Profile: observability ----
if ($Profile -eq "observability" -or $Profile -eq "all") {
    Write-Host "`n--- [observability] OTel Collector, Prometheus, Grafana, Jaeger ---" -ForegroundColor Yellow

    $otelGrpcOk = Test-TcpPort -Port $otelGrpcPort
    Write-CheckResult ("OTel Collector gRPC :{0}" -f $otelGrpcPort) $otelGrpcOk ("localhost:{0}" -f $otelGrpcPort)

    $otelHttpOk = Test-TcpPort -Port $otelHttpPort
    Write-CheckResult ("OTel Collector HTTP :{0}" -f $otelHttpPort) $otelHttpOk ("localhost:{0}" -f $otelHttpPort)

    $promUrl = "http://127.0.0.1:{0}/-/healthy" -f $promPort
    $promOk = Test-HttpOk -Url $promUrl
    Write-CheckResult ("Prometheus :{0}" -f $promPort) $promOk ("http://localhost:{0}" -f $promPort)

    $otelScrapeOk = $false
    $otelScrapeDetail = "target not ready"
    try {
        $targetsResp = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/v1/targets" -f $promPort) -TimeoutSec 5
        $otelTarget = $targetsResp.data.activeTargets | Where-Object { $_.labels.job -eq "otel-collector" } | Select-Object -First 1
        if ($null -ne $otelTarget) {
            $otelScrapeDetail = "health={0} ({1})" -f $otelTarget.health, $otelTarget.scrapeUrl
            $otelScrapeOk = ($otelTarget.health -eq "up")
        }
    } catch {
        $otelScrapeDetail = "failed to query Prometheus targets API"
    }
    Write-CheckResult "Prometheus -> OTel Collector scrape" $otelScrapeOk $otelScrapeDetail

    $grafanaUrl = "http://127.0.0.1:{0}/api/health" -f $grafanaPort
    $grafanaOk = Test-HttpOk -Url $grafanaUrl
    Write-CheckResult ("Grafana :{0}" -f $grafanaPort) $grafanaOk ("http://localhost:{0} (admin/admin)" -f $grafanaPort)

    $jaegerUrl = "http://127.0.0.1:{0}/" -f $jaegerPort
    $jaegerOk = Test-HttpOk -Url $jaegerUrl
    Write-CheckResult ("Jaeger UI :{0}" -f $jaegerPort) $jaegerOk ("http://localhost:{0}" -f $jaegerPort)
}

Write-Host "`n========================================================================" -ForegroundColor Cyan
Write-Host ("Summary: {0} passed, {1} failed" -f $script:PassedCount, $script:FailedCount) -ForegroundColor $(if ($script:FailedCount -eq 0) { "Green" } else { "Red" })
Write-Host "========================================================================" -ForegroundColor Cyan

if ($script:FailedCount -gt 0) {
    exit 1
}
exit 0
