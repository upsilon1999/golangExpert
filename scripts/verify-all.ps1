<#
.SYNOPSIS
    Run full-repository quality gate for golangExpert (Windows PowerShell 5.1+ compatible).

.DESCRIPTION
    1. Auto-discovers all Go modules (go.mod) across the repository (all 17 Stage labs/suites
       and 4 core project modules = 21 modules total).
    2. Runs `go vet ./...` and `go test -race -count=1 ./...` (or without `-race` when
       `-SkipRace` is passed) in each module directory.
    3. Scans all Markdown files in the repository for broken relative file links,
       automatically skipping fenced code blocks, inline code spans, external URLs,
       in-page anchors, and template placeholders.
    4. Prints a structured summary table and exits with code 0 only when all checks pass.

.PARAMETER Filter
    Optional case-insensitive substring filter on module relative path (e.g. -Filter aethergate,
    -Filter lab03, -Filter flashflow).

.PARAMETER SkipRace
    Run `go test -count=1 ./...` without `-race` (useful on Windows machines without GCC/CGO).

.PARAMETER SkipMarkdown
    Skip full-repository Markdown relative link checking (useful for rapid single-module loops).

.PARAMETER VerboseOutput
    Print full `go vet` and `go test` output even for passing modules.

.EXAMPLE
    .\scripts\verify-all.ps1
    .\scripts\verify-all.ps1 -Filter aethergate
    .\scripts\verify-all.ps1 -Filter lab02 -SkipMarkdown
    .\scripts\verify-all.ps1 -SkipRace
#>
param(
    [string]$Filter = "",
    [switch]$SkipRace,
    [switch]$SkipMarkdown,
    [switch]$VerboseOutput
)

$ErrorActionPreference = "Continue"

$repoRoot = (Resolve-Path (Split-Path -Parent $PSScriptRoot)).Path
$totalStopwatch = [System.Diagnostics.Stopwatch]::StartNew()

function Get-RelativeRepoPath {
    param([string]$FullPath)
    if ($FullPath.StartsWith($repoRoot, [System.StringComparison]::OrdinalIgnoreCase)) {
        $rel = $FullPath.Substring($repoRoot.Length).TrimStart('\', '/')
        return ($rel -replace '\\', '/')
    }
    return ($FullPath -replace '\\', '/')
}

function Test-IsIgnoredDir {
    param([string]$FullPath)
    $rel = Get-RelativeRepoPath -FullPath $FullPath
    $segments = $rel -split '/'
    foreach ($seg in $segments) {
        if ($seg -in @(".git", "vendor", "node_modules", ".idea", ".vscode")) {
            return $true
        }
    }
    return $false
}

function Invoke-GoCommand {
    param(
        [string]$ModuleDir,
        [string[]]$Arguments
    )
    Push-Location $ModuleDir
    try {
        $output = & go @Arguments 2>&1
        $exitCode = $LASTEXITCODE
        return [PSCustomObject]@{
            ExitCode = $exitCode
            Output   = @($output | ForEach-Object { "$_" })
        }
    } finally {
        Pop-Location
    }
}

function Test-MarkdownLinks {
    param([string]$RootDir)

    $mdFiles = Get-ChildItem -Path $RootDir -Recurse -File -Filter "*.md" |
        Where-Object { -not (Test-IsIgnoredDir -FullPath $_.FullName) } |
        Sort-Object FullName

    $brokenLinks = New-Object System.Collections.Generic.List[object]
    $totalFiles = 0
    $totalLinks = 0

    # Match Markdown inline links [text](target) and images ![alt](target),
    # capturing target without unescaped closing parenthesis.
    $linkRegex = [regex]'!?\[[^\]]*\]\(([^)]+)\)'
    $inlineCodeRegex = [regex]'``(?:[^`]|`(?!`))*``|`[^`]*`'
    $fenceOpenRegex = [regex]'^\s*(`{3,}|~{3,})'

    foreach ($file in $mdFiles) {
        $totalFiles++
        $fileDir = $file.DirectoryName
        $relFile = Get-RelativeRepoPath -FullPath $file.FullName
        $lines = [System.IO.File]::ReadAllLines($file.FullName, [System.Text.Encoding]::UTF8)

        $inFence = $false
        $fenceChar = ""
        $fenceLen = 0

        for ($i = 0; $i -lt $lines.Length; $i++) {
            $line = $lines[$i]
            $lineNo = $i + 1

            # Handle CommonMark fenced code blocks (``` or ~~~, 3+ chars)
            if (-not $inFence) {
                $openMatch = $fenceOpenRegex.Match($line)
                if ($openMatch.Success) {
                    $marker = $openMatch.Groups[1].Value
                    $inFence = $true
                    $fenceChar = $marker.Substring(0, 1)
                    $fenceLen = $marker.Length
                    continue
                }
            } else {
                $trimmed = $line.Trim()
                if ($trimmed.Length -ge $fenceLen -and ($trimmed -match ("^" + [regex]::Escape($fenceChar) + "{" + $fenceLen + ",}$"))) {
                    $inFence = $false
                    $fenceChar = ""
                    $fenceLen = 0
                }
                continue
            }

            # Remove inline code spans so examples like `[text](fake.md)` are skipped
            $sanitizedLine = $inlineCodeRegex.Replace($line, "")
            $matches = $linkRegex.Matches($sanitizedLine)

            foreach ($m in $matches) {
                $rawTarget = $m.Groups[1].Value.Trim()
                if ([string]::IsNullOrWhiteSpace($rawTarget)) {
                    continue
                }

                # Support angle-bracketed destinations: [label](<path with spaces.md>)
                if ($rawTarget.StartsWith("<") -and $rawTarget.EndsWith(">")) {
                    $target = $rawTarget.Substring(1, $rawTarget.Length - 2).Trim()
                } else {
                    # Strip optional title after whitespace: [label](file.md "title")
                    $spaceIdx = $rawTarget.IndexOfAny(@(' ', "`t"))
                    if ($spaceIdx -gt 0) {
                        $target = $rawTarget.Substring(0, $spaceIdx).Trim()
                    } else {
                        $target = $rawTarget
                    }
                }

                # Skip empty, in-page anchors, external URLs, and URI schemes
                if ([string]::IsNullOrWhiteSpace($target) -or $target.StartsWith("#")) {
                    continue
                }
                if ($target -match '^(https?|mailto|tel|data|javascript|file|conversation):') {
                    continue
                }

                # Skip template placeholders (e.g. <path/to/file>, ../path/to/prev.md)
                if ($target.Contains("<") -or $target.Contains(">") -or ($target -match '(^|/)path/to(/|$)')) {
                    continue
                }

                # Strip #anchor and ?query
                $cleanTarget = $target
                $hashIdx = $cleanTarget.IndexOf("#")
                if ($hashIdx -ge 0) {
                    $cleanTarget = $cleanTarget.Substring(0, $hashIdx)
                }
                $queryIdx = $cleanTarget.IndexOf("?")
                if ($queryIdx -ge 0) {
                    $cleanTarget = $cleanTarget.Substring(0, $queryIdx)
                }
                if ([string]::IsNullOrWhiteSpace($cleanTarget)) {
                    continue
                }

                try {
                    $decodedTarget = [System.Uri]::UnescapeDataString($cleanTarget)
                } catch {
                    $decodedTarget = $cleanTarget
                }

                $totalLinks++
                $resolvedPath = [System.IO.Path]::GetFullPath((Join-Path $fileDir $decodedTarget))
                if (-not (Test-Path -LiteralPath $resolvedPath)) {
                    $brokenLinks.Add([PSCustomObject]@{
                        File   = $relFile
                        Line   = $lineNo
                        Target = $target
                    })
                }
            }
        }
    }

    return [PSCustomObject]@{
        TotalFiles  = $totalFiles
        TotalLinks  = $totalLinks
        BrokenLinks = $brokenLinks
    }
}

Write-Host "================================================================================" -ForegroundColor Cyan
Write-Host " golangExpert Full-Repository Verification Gate (Go Modules + Markdown Links)" -ForegroundColor Cyan
Write-Host "================================================================================" -ForegroundColor Cyan
Write-Host ("Repository Root : {0}" -f $repoRoot)

# 1. Pre-flight Go toolchain check
$goVersionOut = & go version 2>&1
if ($LASTEXITCODE -ne 0) {
    Write-Host "[ERROR] 'go' command not found in PATH. Please install Go 1.23+ first." -ForegroundColor Red
    exit 1
}
Write-Host ("Go Toolchain    : {0}" -f (($goVersionOut | Select-Object -First 1) -as [string]))

$testArgs = @("test", "-race", "-count=1", "./...")
if ($SkipRace) {
    $testArgs = @("test", "-count=1", "./...")
    Write-Host "Test Mode       : go test -count=1 ./... (-SkipRace enabled; race detector skipped)" -ForegroundColor Yellow
} else {
    Write-Host "Test Mode       : go test -race -count=1 ./..."
    $cgoEnabled = (& go env CGO_ENABLED 2>&1 | Select-Object -First 1) -as [string]
    $gccCmd = Get-Command gcc -ErrorAction SilentlyContinue
    if ($cgoEnabled -eq "0" -or $null -eq $gccCmd) {
        Write-Host "[WARN] Go race detector (-race) requires CGO_ENABLED=1 and a C compiler (gcc)." -ForegroundColor Yellow
        Write-Host "       If tests fail with a CGO error, either install MinGW/TDM-GCC (see Stage 0.1)" -ForegroundColor Yellow
        Write-Host "       or re-run with: .\scripts\verify-all.ps1 -SkipRace" -ForegroundColor Yellow
    }
}

if (-not [string]::IsNullOrWhiteSpace($Filter)) {
    Write-Host ("Module Filter   : '{0}'" -f $Filter) -ForegroundColor Yellow
}

# 2. Discover all go.mod modules
$allModules = @(Get-ChildItem -Path $repoRoot -Recurse -File -Filter "go.mod" |
    Where-Object { -not (Test-IsIgnoredDir -FullPath $_.FullName) } |
    Sort-Object FullName)

$selectedModules = @()
foreach ($modFile in $allModules) {
    $relDir = Get-RelativeRepoPath -FullPath $modFile.DirectoryName
    if ([string]::IsNullOrWhiteSpace($Filter) -or ($relDir.IndexOf($Filter, [System.StringComparison]::OrdinalIgnoreCase) -ge 0)) {
        $selectedModules += [PSCustomObject]@{
            RelDir  = $relDir
            FullDir = $modFile.DirectoryName
        }
    }
}

if ($selectedModules.Count -eq 0) {
    Write-Host ("[ERROR] No Go modules matched filter '{0}' (total discovered: {1})." -f $Filter, $allModules.Count) -ForegroundColor Red
    exit 1
}

Write-Host ("Go Modules      : {0} selected (total in repo: {1})" -f $selectedModules.Count, $allModules.Count)
Write-Host ""
Write-Host "--- [Step 1/2] Running go vet & go test across Go modules ---" -ForegroundColor Yellow

$results = New-Object System.Collections.Generic.List[object]
$failedModules = New-Object System.Collections.Generic.List[string]
$idx = 0

foreach ($mod in $selectedModules) {
    $idx++
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    Write-Host ("[{0,2}/{1,2}] {2} ... " -f $idx, $selectedModules.Count, $mod.RelDir) -NoNewline

    $vetRes = Invoke-GoCommand -ModuleDir $mod.FullDir -Arguments @("vet", "./...")
    $vetPassed = ($vetRes.ExitCode -eq 0)

    $testPassed = $false
    $testRes = $null
    if ($vetPassed) {
        $testRes = Invoke-GoCommand -ModuleDir $mod.FullDir -Arguments $testArgs
        $testPassed = ($testRes.ExitCode -eq 0)
    }

    $sw.Stop()
    $elapsedSec = [math]::Round($sw.Elapsed.TotalSeconds, 2)
    $allOk = ($vetPassed -and $testPassed)

    if ($allOk) {
        Write-Host ("PASS ({0:F2}s)" -f $elapsedSec) -ForegroundColor Green
        if ($VerboseOutput -and $null -ne $testRes -and $testRes.Output.Count -gt 0) {
            foreach ($line in $testRes.Output) {
                Write-Host ("    {0}" -f $line) -ForegroundColor DarkGray
            }
        }
    } else {
        Write-Host ("FAIL ({0:F2}s)" -f $elapsedSec) -ForegroundColor Red
        $failedModules.Add($mod.RelDir)
        if (-not $vetPassed) {
            Write-Host "    --- go vet ./... output ---" -ForegroundColor Red
            foreach ($line in $vetRes.Output) {
                Write-Host ("    {0}" -f $line) -ForegroundColor DarkRed
            }
        }
        if ($null -ne $testRes -and -not $testPassed) {
            Write-Host ("    --- go {0} output ---" -f ($testArgs -join " ")) -ForegroundColor Red
            foreach ($line in $testRes.Output) {
                Write-Host ("    {0}" -f $line) -ForegroundColor DarkRed
            }
        }
    }

    $results.Add([PSCustomObject]@{
        Module  = $mod.RelDir
        Vet     = $(if ($vetPassed) { "PASS" } else { "FAIL" })
        Test    = $(if (-not $vetPassed) { "SKIP" } elseif ($testPassed) { "PASS" } else { "FAIL" })
        Status  = $(if ($allOk) { "PASS" } else { "FAIL" })
        Seconds = $elapsedSec
    })
}

# 3. Markdown relative link check
$mdResult = $null
$mdElapsedSec = 0.0
if (-not $SkipMarkdown) {
    Write-Host ""
    Write-Host "--- [Step 2/2] Scanning Markdown relative links across repository ---" -ForegroundColor Yellow
    $mdSw = [System.Diagnostics.Stopwatch]::StartNew()
    $mdResult = Test-MarkdownLinks -RootDir $repoRoot
    $mdSw.Stop()
    $mdElapsedSec = [math]::Round($mdSw.Elapsed.TotalSeconds, 2)

    if ($mdResult.BrokenLinks.Count -eq 0) {
        Write-Host ("[PASS] Scanned {0} Markdown files, verified {1} relative links, 0 broken ({2:F2}s)" -f $mdResult.TotalFiles, $mdResult.TotalLinks, $mdElapsedSec) -ForegroundColor Green
    } else {
        Write-Host ("[FAIL] Scanned {0} Markdown files, verified {1} relative links, {2} broken ({3:F2}s)" -f $mdResult.TotalFiles, $mdResult.TotalLinks, $mdResult.BrokenLinks.Count, $mdElapsedSec) -ForegroundColor Red
        foreach ($broken in $mdResult.BrokenLinks) {
            Write-Host ("    {0}:{1} -> {2}" -f $broken.File, $broken.Line, $broken.Target) -ForegroundColor DarkRed
        }
    }
} else {
    Write-Host ""
    Write-Host "--- [Step 2/2] Markdown link check skipped (-SkipMarkdown) ---" -ForegroundColor Yellow
}

$totalStopwatch.Stop()
$totalSec = [math]::Round($totalStopwatch.Elapsed.TotalSeconds, 2)

# 4. Structured summary table
$modColWidth = 40
foreach ($row in $results) {
    if ($row.Module.Length -gt $modColWidth) {
        $modColWidth = $row.Module.Length
    }
}
$modColWidth += 2
$rowFmt = "{0,-$modColWidth} {1,-5} {2,-5} {3,7}"
$rowDataFmt = "{0,-$modColWidth} {1,-5} {2,-5} {3,7:F2}"
$lineWidth = $modColWidth + 20
$sepLine = "=" * $lineWidth
$subSepLine = "-" * $lineWidth

Write-Host ""
Write-Host $sepLine -ForegroundColor Cyan
Write-Host " Verification Summary Table" -ForegroundColor Cyan
Write-Host $sepLine -ForegroundColor Cyan
Write-Host ($rowFmt -f "Go Module", "Vet", "Test", "Time(s)") -ForegroundColor White
Write-Host ($rowFmt -f ("-" * $modColWidth), "-----", "-----", "-------") -ForegroundColor DarkGray

foreach ($row in $results) {
    $color = $(if ($row.Status -eq "PASS") { "Green" } else { "Red" })
    Write-Host ($rowDataFmt -f $row.Module, $row.Vet, $row.Test, $row.Seconds) -ForegroundColor $color
}

$passedModulesCount = @($results | Where-Object { $_.Status -eq "PASS" }).Count
$failedModulesCount = $failedModules.Count
$brokenLinksCount = $(if ($null -ne $mdResult) { $mdResult.BrokenLinks.Count } else { 0 })

Write-Host $subSepLine -ForegroundColor DarkGray
Write-Host ("Go Modules     : {0}/{1} passed, {2} failed" -f $passedModulesCount, $results.Count, $failedModulesCount) -ForegroundColor $(if ($failedModulesCount -eq 0) { "Green" } else { "Red" })
if ($null -ne $mdResult) {
    Write-Host ("Markdown Links : {0} files, {1} links verified, {2} broken" -f $mdResult.TotalFiles, $mdResult.TotalLinks, $brokenLinksCount) -ForegroundColor $(if ($brokenLinksCount -eq 0) { "Green" } else { "Red" })
} else {
    Write-Host "Markdown Links : SKIPPED" -ForegroundColor Yellow
}
Write-Host ("Total Elapsed  : {0:F2}s" -f $totalSec) -ForegroundColor Cyan

if ($failedModulesCount -gt 0) {
    Write-Host ""
    Write-Host "Failed Go Modules:" -ForegroundColor Red
    foreach ($fm in $failedModules) {
        Write-Host ("  - {0}" -f $fm) -ForegroundColor Red
    }
}

Write-Host $sepLine -ForegroundColor Cyan

if ($failedModulesCount -gt 0 -or $brokenLinksCount -gt 0) {
    exit 1
}
exit 0
