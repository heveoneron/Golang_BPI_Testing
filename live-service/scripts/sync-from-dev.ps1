<#
.SYNOPSIS
    Syncs middleware/ and middleware-panel/ source + vendor/ into live-service/app/.
.DESCRIPTION
    Prepares live-service/ as a self-contained, copy-ready Live deployment bundle.
    Strictly excludes .env, .env.* (except .env.example), logs/, *.exe, .git/, tmp/.
#>
[CmdletBinding()]
param()

$ErrorActionPreference = "Stop"

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$LiveDir   = Split-Path -Parent $ScriptDir
$RepoRoot  = Split-Path -Parent $LiveDir
$AppDir    = Join-Path $LiveDir "app"

$Targets = @("middleware", "middleware-panel")

foreach ($t in $Targets) {
    $src = Join-Path $RepoRoot $t
    $dst = Join-Path $AppDir $t

    if (-not (Test-Path $src)) {
        throw "Source directory not found: $src"
    }

    if (Test-Path $dst) {
        Write-Host "[SYNC] Cleaning existing $dst..."
        Remove-Item -Recurse -Force $dst
    }
    New-Item -ItemType Directory -Force -Path $dst | Out-Null

    Write-Host "[SYNC] Copying $t -> live-service/app/$t (excluding .env, logs, *.exe, .git, tmp)..."
    # robocopy exit codes 0-7 indicate success
    $null = & robocopy $src $dst /E /NFL /NDL /NJH /NJS /NC /NS `
        /XD ".git" "logs" "tmp" "bin" "obj" "node_modules" `
        /XF ".env" ".env.*" "*.exe" "*.log" "cookies.txt" "*.zip"
    if ($LASTEXITCODE -ge 8) {
        throw "robocopy failed for $t with exit code $LASTEXITCODE"
    }

    # Restore .env.example if present in source (excluded by .env.* above)
    $envExampleSrc = Join-Path $src ".env.example"
    if (Test-Path $envExampleSrc) {
        Copy-Item -Path $envExampleSrc -Destination (Join-Path $dst ".env.example") -Force
    }

    # Safety verification: ensure no .env or .env.* secret files slipped through
    $leakedEnv = Get-ChildItem -Path $dst -Recurse -Force -File -Filter ".env*" | Where-Object { $_.Name -ne ".env.example" }
    if ($leakedEnv) {
        $leakedEnv | Remove-Item -Force
    }
}

Write-Host "[DONE] live-service/app/ is synced and ready for docker compose or server transfer."
