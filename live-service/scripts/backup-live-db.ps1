<#
.SYNOPSIS
    Creates a compressed pg_dump backup of the Live PostgreSQL database and applies retention cleanup.
.PARAMETER RetentionDays
    Number of days to keep backup files in live-service/backups/ (default: 7).
#>
[CmdletBinding()]
param(
    [int]$RetentionDays = 7
)

$ErrorActionPreference = "Stop"

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$LiveDir   = Split-Path -Parent $ScriptDir
$BackupDir = Join-Path $LiveDir "backups"
$EnvFile   = Join-Path $LiveDir ".env"

$PgUser = "postgres"
$PgDb   = "bpi_middleware_live"
$ContainerName = "bpi-postgres-live"

if (Test-Path $EnvFile) {
    Get-Content $EnvFile | ForEach-Object {
        $line = $_.Trim()
        if ($line -and -not $line.StartsWith("#") -and $line.Contains("=")) {
            $parts = $line.Split("=", 2)
            $k = $parts[0].Trim()
            $v = $parts[1].Trim().Trim('"').Trim("'")
            if ($k -eq "POSTGRES_USER" -and $v) { $PgUser = $v }
            if ($k -eq "POSTGRES_DB" -and $v)   { $PgDb   = $v }
        }
    }
}

if (-not (Test-Path $BackupDir)) {
    New-Item -ItemType Directory -Force -Path $BackupDir | Out-Null
}

$Timestamp  = Get-Date -Format "yyyyMMdd_HHmmss"
$FileName   = "${PgDb}_${Timestamp}.dump"
$HostPath   = Join-Path $BackupDir $FileName
$ContPath   = "/backups/$FileName"

Write-Host "[BACKUP] Dumping $PgDb from container $ContainerName -> $HostPath..."
& docker exec $ContainerName pg_dump -U $PgUser -d $PgDb -Fc -Z 6 -f $ContPath
if ($LASTEXITCODE -ne 0) {
    throw "pg_dump failed with exit code $LASTEXITCODE"
}

if (-not (Test-Path $HostPath) -or (Get-Item $HostPath).Length -eq 0) {
    throw "Backup file was not created or is empty: $HostPath"
}

$SizeKB = [math]::Round((Get-Item $HostPath).Length / 1KB, 2)
Write-Host "[BACKUP] Created $FileName ($SizeKB KB)"

if ($RetentionDays -gt 0) {
    $Cutoff = (Get-Date).AddDays(-$RetentionDays)
    $OldFiles = Get-ChildItem -Path $BackupDir -Filter "${PgDb}_*.dump" -File | Where-Object { $_.LastWriteTime -lt $Cutoff }
    foreach ($f in $OldFiles) {
        Write-Host "[CLEANUP] Removing expired backup ($RetentionDays+ days): $($f.Name)"
        Remove-Item -Force $f.FullName
    }
}

Write-Host "[DONE] Backup completed successfully."
