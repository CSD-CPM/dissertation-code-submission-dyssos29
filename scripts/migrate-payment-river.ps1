# Local reproducible River bootstrap. Run from any directory with Docker Desktop.
# Prerequisites: Compose postgres running, payment_service_db and payment_service_user
# provisioned (Cycle 1), River CLI v0.51.2 installed, PG* variables configured.
param([string]$RiverCli = "")
$ErrorActionPreference = "Stop"
$repoRoot = Split-Path $PSScriptRoot -Parent
if ($env:PGDATABASE -ne "payment_service_db" -or $env:PGUSER -ne "payment_service_user") {
    throw "Set PGDATABASE=payment_service_db and PGUSER=payment_service_user before running this script."
}
if (-not $env:PGPASSWORD) { throw "Set PGPASSWORD securely before running migrations." }
if (-not $RiverCli) {
    $RiverCli = Join-Path (go env GOPATH) "bin/river.exe"
}
if (-not (Test-Path $RiverCli)) { throw "River executable not found: $RiverCli" }

Push-Location $repoRoot
try {
    $admin = (docker compose exec -T postgres printenv POSTGRES_USER).Trim()
    if ($LASTEXITCODE -ne 0 -or -not $admin) { throw "Could not get Compose PostgreSQL administrator" }

    Get-Content -Raw "infrastructure/postgres/river/river-schema.sql" |
        docker compose exec -T postgres psql -v ON_ERROR_STOP=1 -U $admin -d payment_service_db
    if ($LASTEXITCODE -ne 0) { throw "River schema provisioning failed" }

    & $RiverCli migrate-up --line main --schema river
    if ($LASTEXITCODE -ne 0) { throw "River migration failed" }

    & $RiverCli migrate-list --line main --schema river
    if ($LASTEXITCODE -ne 0) { throw "River migration verification failed" }
}
finally {
    Pop-Location
}
