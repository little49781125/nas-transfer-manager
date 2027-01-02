param(
    [string]$EnvFile = 'examples/node.env'
)
$ErrorActionPreference = 'Stop'

if (-not (Test-Path -LiteralPath $EnvFile)) { throw "Environment file not found: $EnvFile" }
$docker = Get-Command docker.exe -ErrorAction SilentlyContinue
if (-not $docker) { throw 'Docker is required.' }
& $docker.Source info *> $null
if ($LASTEXITCODE -ne 0) { throw 'Docker is not available to this user.' }

$values = @{}
foreach ($line in Get-Content -LiteralPath $EnvFile) {
    if ($line -match '^\s*([A-Za-z_][A-Za-z0-9_]*)=(.*)$') { $values[$Matches[1]] = $Matches[2] }
}
foreach ($key in @('NTM_IMAGE','NTM_DATA_VOLUME','NTM_NODE_ID','NTM_ORIGIN')) {
    if (-not $values[$key]) { throw "Set $key first." }
}
if ($values.NTM_DATA_VOLUME -match 'REPLACE') { throw 'Choose a new data volume name first.' }

$composeFiles = @('-f', (Join-Path $PSScriptRoot '..\\examples\\compose.yaml'))
if ($values.NTM_ORIGIN_ALTERNATES) {
    if (-not $values.NTM_PRIMARY_BIND_ADDRESS -or -not $values.NTM_SECONDARY_BIND_ADDRESS) {
        throw 'Set NTM_PRIMARY_BIND_ADDRESS and NTM_SECONDARY_BIND_ADDRESS when using alternate origins.'
    }
    $composeFiles += @('-f', (Join-Path $PSScriptRoot '..\\examples\\compose.multilan.yaml'))
}

& $docker.Source image inspect $values.NTM_IMAGE *> $null
if ($LASTEXITCODE -ne 0) { throw "Image not found locally: $($values.NTM_IMAGE). This script will not download it." }
& $docker.Source volume inspect $values.NTM_DATA_VOLUME *> $null
if ($LASTEXITCODE -eq 0) { throw "Refusing to use an existing volume: $($values.NTM_DATA_VOLUME)" }

& $docker.Source volume create '--label' 'org.ntm.purpose=developer-preview' $values.NTM_DATA_VOLUME *> $null
if ($LASTEXITCODE -ne 0) { throw 'Could not create the new data volume.' }
$secure = Read-Host '새 프로그램 비밀번호 (12자 이상)' -AsSecureString
$ptr = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($secure)
try {
    $password = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($ptr)
    $password | & $docker.Source compose --env-file $EnvFile @composeFiles --profile setup run --rm -T setup
    if ($LASTEXITCODE -ne 0) { throw 'Initial setup failed. Keep the new volume for inspection; do not reinitialize it.' }
} finally {
    if ($ptr -ne [IntPtr]::Zero) { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($ptr) }
}
& $docker.Source compose --env-file $EnvFile @composeFiles up -d --no-build app
if ($LASTEXITCODE -ne 0) { throw 'The app did not start.' }
Write-Output "설치가 끝났습니다. $($values.NTM_ORIGIN) 을 브라우저에서 여세요."
