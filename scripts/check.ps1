# Runs every check CI runs: format, vet, staticcheck, tests.
# Usage: pwsh scripts/check.ps1 [-Race]
# -Race needs CGO_ENABLED=1 and a gcc on PATH (MSYS2/MinGW).
param([switch]$Race)
$ErrorActionPreference = 'Stop'
Set-Location (Join-Path $PSScriptRoot '..')

function Invoke-Step($name, [scriptblock]$body) {
    Write-Host "== $name"
    & $body
    if ($LASTEXITCODE -ne 0) { throw "$name failed (exit $LASTEXITCODE)" }
}

Invoke-Step 'gofmt' {
    $unformatted = gofmt -l .
    if ($unformatted) { $unformatted; $global:LASTEXITCODE = 1 } else { $global:LASTEXITCODE = 0 }
}
Invoke-Step 'go vet' { go vet ./... }
Invoke-Step 'staticcheck' { go run honnef.co/go/tools/cmd/staticcheck@latest ./... }
if ($Race) {
    $env:CGO_ENABLED = '1'
    Invoke-Step 'go test -race' { go test -race -timeout 300s ./... }
} else {
    Invoke-Step 'go test' { go test -timeout 300s ./... }
}
Write-Host 'all checks passed'
