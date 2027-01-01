param([string]$OutputDirectory)
$ErrorActionPreference = 'Stop'
$ntmProject = Split-Path -Parent $PSScriptRoot
$ntmGoCommand = Get-Command go.exe -ErrorAction SilentlyContinue
$ntmGo = if ($ntmGoCommand) { $ntmGoCommand.Source } else { Join-Path $env:TEMP 'ntm-go-1.26.10\go\bin\go.exe' }
if (-not (Test-Path -LiteralPath $ntmGo)) { throw 'Go 1.26 or newer is required.' }
if (-not $OutputDirectory) { $OutputDirectory = Join-Path $ntmProject ('dist\' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '-' + [guid]::NewGuid().ToString('N').Substring(0,8)) }
$ntmOutput = [IO.Path]::GetFullPath($OutputDirectory)
if (Test-Path -LiteralPath $ntmOutput) { throw 'Use a new output directory. Existing package data is never replaced.' }
$null = New-Item -ItemType Directory -Path $ntmOutput
$ntmSavedEnvironment = @{}
foreach ($ntmKey in @('GOOS','GOARCH','GOAMD64','CGO_ENABLED')) { $ntmSavedEnvironment[$ntmKey] = [Environment]::GetEnvironmentVariable($ntmKey,'Process') }
Push-Location $ntmProject
try {
    $env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:GOAMD64 = 'v1'; $env:CGO_ENABLED = '0'
    $ntmPacker = Join-Path $ntmOutput 'ntm-image.exe'
    & $ntmGo build -trimpath -buildvcs=false '-ldflags=-s -w' -o $ntmPacker ./cmd/ntm-image
    if ($LASTEXITCODE -ne 0) { throw 'Image packager build failed.' }
    $env:GOOS = 'linux'
    $ntmApplication = Join-Path $ntmOutput 'ntm-linux-amd64'
    $ntmSmoke = Join-Path $ntmOutput 'ntm-linux-amd64.test'
    & $ntmGo build -trimpath -buildvcs=false '-ldflags=-s -w' -o $ntmApplication ./cmd/ntm
    if ($LASTEXITCODE -ne 0) { throw 'Linux application build failed.' }
    & $ntmGo test -c -trimpath -buildvcs=false '-ldflags=-s -w' -o $ntmSmoke ./cmd/ntm
    if ($LASTEXITCODE -ne 0) { throw 'Linux smoke test build failed.' }
    $ntmLicenses = Join-Path $ntmOutput 'licenses'
    & $ntmPacker -collect-licenses $ntmLicenses -binary $ntmApplication -go $ntmGo
    if ($LASTEXITCODE -ne 0) { throw 'License collection failed. Preserve the partial package.' }
    $ntmReceipts = @()
    foreach ($ntmKind in @('app','smoke')) {
        $ntmBinary = if ($ntmKind -eq 'app') { $ntmApplication } else { $ntmSmoke }
        $ntmArchive = Join-Path $ntmOutput ('ntm-' + $ntmKind + '-linux-amd64.tar')
        $ntmRawReceipt = & $ntmPacker -binary $ntmBinary -licenses $ntmLicenses -output $ntmArchive -kind $ntmKind
        if ($LASTEXITCODE -ne 0) { throw "Image packaging failed: $ntmKind" }
        $ntmReceipts += ($ntmRawReceipt | ConvertFrom-Json)
    }
    Copy-Item -LiteralPath (Join-Path $ntmProject 'THIRD_PARTY_NOTICES.md') -Destination $ntmOutput
    Copy-Item -LiteralPath (Join-Path $ntmProject 'deploy\compose.yaml') -Destination (Join-Path $ntmOutput 'compose.yaml')
    Copy-Item -LiteralPath (Join-Path $ntmProject 'deploy\PACKAGE_README.md') -Destination (Join-Path $ntmOutput 'README.md')
    $ntmAppReceipt = @($ntmReceipts | Where-Object kind -EQ 'app')
    if ($ntmAppReceipt.Count -ne 1) { throw 'Expected exactly one application image.' }
    # Docker may normalize the config JSON and assign a different local image
    # ID when this archive is loaded. The archive's immutable generated tag is
    # the portable selector; package.json still records the source receipt ID.
    $ntmExample = @(('NTM_IMAGE=' + $ntmAppReceipt[0].tag),
        'NTM_DATA_VOLUME=ntm_local_a_REPLACE_WITH_NEW_ID', 'NTM_NODE_ID=local-a',
        'NTM_ORIGIN=https://127.0.0.1:8543', 'NTM_BIND_ADDRESS=127.0.0.1', 'NTM_PORT=8543')
    if ($ntmExample.Count -ne 6 -or $ntmExample[0] -notmatch '^NTM_IMAGE=nas-transfer-manager-local:app-v1-[a-f0-9]{12}$') { throw 'Invalid deployment environment example. Preserve the incomplete package.' }
    [IO.File]::WriteAllText((Join-Path $ntmOutput 'node.env.example'), ($ntmExample -join "`n") + "`n", (New-Object Text.UTF8Encoding($false)))
    $ntmDeploymentFiles = @{}
    foreach ($ntmName in @('compose.yaml','README.md','node.env.example','THIRD_PARTY_NOTICES.md')) {
        $ntmDeploymentFiles[$ntmName] = (Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $ntmOutput $ntmName)).Hash.ToLowerInvariant()
    }
    $ntmManifest = @{ format = 'ntm-local-package-v1'; go_version = (& $ntmGo version); runtime_verified = $false; images = $ntmReceipts; deployment_files = $ntmDeploymentFiles }
    [IO.File]::WriteAllText((Join-Path $ntmOutput 'package.json'), ($ntmManifest | ConvertTo-Json -Depth 8) + "`n", (New-Object Text.UTF8Encoding($false)))
    $ntmHashes = @()
    foreach ($ntmReceipt in $ntmReceipts) { $ntmHashes += ($ntmReceipt.archive_sha256 + '  ' + [IO.Path]::GetFileName($ntmReceipt.archive)) }
    foreach ($ntmName in @('compose.yaml','README.md','node.env.example','THIRD_PARTY_NOTICES.md','package.json')) {
        $ntmHashes += ((Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $ntmOutput $ntmName)).Hash.ToLowerInvariant() + '  ' + $ntmName)
    }
    [IO.File]::WriteAllText((Join-Path $ntmOutput 'SHA256SUMS'), ($ntmHashes -join "`n") + "`n", (New-Object Text.UTF8Encoding($false)))
    Write-Output $ntmOutput
} finally {
    foreach ($ntmKey in $ntmSavedEnvironment.Keys) { [Environment]::SetEnvironmentVariable($ntmKey,$ntmSavedEnvironment[$ntmKey],'Process') }
    Pop-Location
}
