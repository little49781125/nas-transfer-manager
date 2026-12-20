param(
    [int]$PortA = 8443,
    [int]$PortB = 8444,
    [switch]$Unpaired
)
$ErrorActionPreference = 'Stop'
$ntmProject = Split-Path -Parent $PSScriptRoot
$ntmGoCommand = Get-Command go.exe -ErrorAction SilentlyContinue
$ntmGo = if ($ntmGoCommand) { $ntmGoCommand.Source } else { Join-Path $env:TEMP 'ntm-go-1.26.10\go\bin\go.exe' }
if (-not (Test-Path -LiteralPath $ntmGo)) {
    throw 'Install Go 1.26 or newer, then run this script again.'
}
$ntmBin = Join-Path $env:TEMP 'ntm-mvp-binaries'
New-Item -ItemType Directory -Force -Path $ntmBin | Out-Null
Push-Location $ntmProject
try {
    & $ntmGo build -buildvcs=false -o (Join-Path $ntmBin 'ntm.exe') ./cmd/ntm
    if ($LASTEXITCODE -ne 0) { throw 'Node build failed.' }
    & $ntmGo build -buildvcs=false -o (Join-Path $ntmBin 'ntm-demo.exe') ./cmd/ntm-demo
    if ($LASTEXITCODE -ne 0) { throw 'Demo launcher build failed.' }
    $ntmDemoArguments = @('-binary', (Join-Path $ntmBin 'ntm.exe'), '-port-a', [string]$PortA, '-port-b', [string]$PortB)
    if ($Unpaired) { $ntmDemoArguments += '-unpaired' }
    & (Join-Path $ntmBin 'ntm-demo.exe') @ntmDemoArguments
    if ($LASTEXITCODE -ne 0) { throw 'Demo startup failed.' }
} finally {
    Pop-Location
}
