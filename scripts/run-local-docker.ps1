param(
    [int]$PortA = 18543,
    [int]$PortB = 18544,
    [string]$Image = 'ntm:local-ui-trash'
)

$ErrorActionPreference = 'Stop'
$projectRoot = Split-Path -Parent $PSScriptRoot
$docker = Get-Command docker.exe -ErrorAction SilentlyContinue
if (-not $docker) { throw 'Docker Desktop을 먼저 설치하고 실행하세요.' }

docker image inspect $Image *> $null
if ($LASTEXITCODE -ne 0) {
    throw "이미지 '$Image'가 없습니다. 먼저 프로젝트 폴더에서 docker build -t $Image . 를 실행하세요."
}
if ($PortA -eq $PortB) { throw '두 포트는 서로 달라야 합니다.' }

$suffix = Get-Date -Format 'yyyyMMdd-HHmmss'
$projectA = "ntm-local-a-$suffix"
$projectB = "ntm-local-b-$suffix"
$volumeA = "$projectA-data"
$volumeB = "$projectB-data"
$passwordSecure = Read-Host '새 로컬 데모 비밀번호(12자 이상)' -AsSecureString
$passwordPtr = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($passwordSecure)
$password = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($passwordPtr)
if ($password.Length -lt 12) { throw '비밀번호는 12자 이상이어야 합니다.' }

function Start-NtmDemoNode([string]$Project, [string]$Volume, [string]$Node, [int]$Port) {
    $env:NTM_IMAGE = $Image
    $env:NTM_DATA_VOLUME = $Volume
    $env:NTM_NODE_ID = $Node
    $env:NTM_ORIGIN = "https://127.0.0.1:$Port"
    $env:NTM_BIND_ADDRESS = '127.0.0.1'
    $env:NTM_PORT = [string]$Port
    docker volume create $Volume | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "데이터 볼륨 생성 실패: $Volume" }
    $password | docker compose --project-name $Project --env-file (Join-Path $projectRoot 'examples/node.env.example') `
        -f (Join-Path $projectRoot 'examples/compose.yaml') --profile setup run --rm --no-deps -T setup | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "초기 설정 실패: $Node" }
    docker compose --project-name $Project --env-file (Join-Path $projectRoot 'examples/node.env.example') `
        -f (Join-Path $projectRoot 'examples/compose.yaml') up -d --no-build app | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "앱 시작 실패: $Node" }
}

try {
    Start-NtmDemoNode $projectA $volumeA 'demo-a' $PortA
    Start-NtmDemoNode $projectB $volumeB 'demo-b' $PortB
    Write-Host ''
    Write-Host '로컬 데모가 실행되었습니다.'
    Write-Host "A: https://127.0.0.1:$PortA"
    Write-Host "B: https://127.0.0.1:$PortB"
    Write-Host '브라우저에서 자체 서명 인증서 경고를 한 번 확인해야 합니다.'
    Write-Host '두 인스턴스는 새 합성 볼륨을 사용하며 NAS 폴더를 연결하지 않습니다.'
    Write-Host "종료: docker compose --project-name $projectA -f examples/compose.yaml down"
    Write-Host "      docker compose --project-name $projectB -f examples/compose.yaml down"
} finally {
    if ($passwordPtr -ne [IntPtr]::Zero) { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($passwordPtr) }
    $password = $null
    Remove-Item Env:NTM_IMAGE,Env:NTM_DATA_VOLUME,Env:NTM_NODE_ID,Env:NTM_ORIGIN,Env:NTM_BIND_ADDRESS,Env:NTM_PORT -ErrorAction SilentlyContinue
}

