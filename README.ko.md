# NAS Transfer Manager

**두 NAS의 폴더를 한 화면에서 열고, 파일을 선택해 안전하게 복사하세요.**

[English](README.md) · [기능 상태](docs/FEATURE_STATUS.ko.md) · [설치](docs/INSTALLATION.ko.md) · [개발 계획](docs/ROADMAP.md) · [기여하기](CONTRIBUTING.md)

같은 웹앱을 두 NAS에 설치하는 파일 관리자입니다. 어느 NAS에 접속해도 양쪽 폴더를 탐색하고 복사를 시작할 수 있습니다. 파일 데이터는 NAS끼리 직접 주고받습니다.

**현재는 개발 미리보기입니다.** 기본 복사 기능과 명시적으로 쓰기를 허용한 공유의 파일·폴더 이름 변경 및 휴지통 이동·복구가 동작합니다. 새 Docker 볼륨을 사용하는 간단한 설치 도우미가 포함되어 있지만, 기존 설치의 자동 업데이트와 임의 Synology 공유의 ACL을 유지한 쓰기는 아직 지원하지 않습니다. 정식 배포판으로 소개하지 않습니다. 휴지통을 열어도 파일은 영구 삭제하지 않습니다. 30일 자동 정리는 안전한 삭제 절차 검증 후 제공할 예정입니다. 파일 미리보기와 압축·압축 해제는 현재 개발 범위에서 제외했습니다.

## 다운로드

[v0.1.0-alpha 개발 프리뷰](https://github.com/little49781125/nas-transfer-manager/releases/tag/v0.1.0-alpha)에서 Linux amd64 Docker 이미지와 체크섬을 받을 수 있습니다. Go 없이 PC에서 먼저 시험하려면 ZIP의 체크섬을 확인하고, 압축을 푼 뒤 `START-HERE.ko.md`를 여세요.

이 프리뷰에는 사진·영상·PDF·텍스트 미리보기와 압축 기능이 포함되지 않습니다. 파일 탐색과 복사에 필요한 화면을 우선 제공합니다.

## 사용해 보기

Go1.26 이상이 설치된 Windows 또는 Linux PC에서 시험할 수 있습니다. 실제 NAS 파일을 연결하기 전에 합성 파일로 만든 두 로컬 NAS를 먼저 확인하세요.

```sh
git clone https://github.com/little49781125/nas-transfer-manager.git
cd nas-transfer-manager
```

Windows PowerShell:

```powershell
.\scripts\run-local.ps1
```

Linux:

```sh
sh scripts/run-local.sh
```

Go를 설치하지 않고 Docker Desktop만 사용할 때는 다음을 실행하세요. 비밀번호는 화면에 저장하지 않고 한 번만 입력합니다.

```powershell
docker build -t ntm:local-ui-trash .
.\scripts\run-local-docker.ps1
```

새 합성 볼륨 두 개가 만들어지고 `18543`, `18544` 포트에 각각 실행됩니다. 이 데모는 NAS 폴더를 연결하지 않습니다.

터미널에 표시된 로컬 HTTPS 주소로 접속하고 자동 생성된 연습용 비밀번호로 로그인하세요. 로컬 전용 자체 서명 인증서를 사용하므로 표시된 loopback 주소인지 먼저 확인합니다. DSM 비밀번호를 연습용으로 사용하지 마세요. macOS의 네이티브 실행은 지원을 검증하지 않았습니다.

1. 양쪽에서 서버와 폴더를 선택합니다.
2. 한쪽에서 복사할 파일·폴더를 선택합니다.
3. 반대쪽의 **여기에 복사**를 누르거나 선택한 항목을 반대쪽으로 끌어 놓습니다. 화면 아래에서 진행률과 속도를 확인합니다.
4. 중단한 작업은 **이어받기**로 계속합니다. 완료한 작업의 **파일 확인 결과 자세히 보기**에서 원본과 수신 측 SHA-256을 확인합니다.

파일·폴더 복사, 다중 선택, 검색·정렬, 속도 제한, PC 업로드·다운로드, 작업 기록, 중단·재개, 재시작 후 복구가 구현돼 있습니다. 복사 화면의 현재 속도는 파일 사용자에게 익숙한 `MB/s`로 표시하며, 기존 대상 파일은 자동으로 덮어쓰지 않습니다.

두 번째 내부 LAN 주소를 사용할 수 있으면 처음 설치 전에 `NTM_ORIGIN_ALTERNATES`에 사설 IP 주소를 쉼표로 적을 수 있습니다. 큰 파일 청크를 여러 주소로 나누는 방식이며 SMB 본딩이나 2Gbps 보장은 아닙니다. 공인 IP와 DNS 이름은 거부합니다.

대용량 전송용 RAM 예산은 기본 1GiB이고 `NTM_TRANSFER_BUFFER_MIB`로 16MiB~4GiB 범위에서 바꿀 수 있습니다. 이 값은 RAM을 미리 예약하는 값이 아니며, NAS의 남은 메모리와 Docker 제한을 먼저 확인해야 합니다.

선택한 저장 폴더의 권한과 안전 조건을 확인하지 못하면 복사·업로드·새 폴더 버튼이 꺼지고 이유가 표시됩니다. 저장 여부를 알려 주지 않는 이전 버전 서버는 탐색만 가능하므로 양쪽 앱의 버전을 맞춰 주세요.

## 실제 NAS에 연결하기 전

Docker에 연결하고 앱에서 허용한 폴더만 표시됩니다. 연결하지 않은 모든 공유를 자동으로 볼 수 있는 것은 아닙니다. 쓰기 대상과 내부 임시 저장소는 소유권·권한·디렉터리 식별·마운트 경계·링크 검사를 통과해야 합니다. 읽을 수 있다고 쓰기도 안전한 것은 아닙니다.

Synology ACL 때문에 POSIX 권한이 다르게 보일 수 있습니다. 오류를 없애려고 기존 ACL을 제거하거나 root 실행·전체 볼륨 연결·보호 검사 해제를 하지 마세요. 실제 공유 연결은 [설치 안내](docs/INSTALLATION.ko.md)와 [Synology 제한](docs/SYNOLOGY.md)을 먼저 확인하세요.

## 함께 만들어요

영문 UI, 접근성, 설치 간소화, ACL 보존 접근, 재현 가능한 오류 보고 등 다양한 기여를 환영합니다. 이슈·PR·개발 계획·배포 이력은 GitHub에서 관리합니다. 개발 환경이나 NAS 접속 권한을 제공할 필요는 없습니다.

[기여 안내](CONTRIBUTING.md) · [버그/기능 제안](https://github.com/little49781125/nas-transfer-manager/issues/new/choose) · [보안 제보](SECURITY.md)

프로젝트 코드는 Apache-2.0입니다. 외부 라이브러리는 각자의 라이선스를 따릅니다. Synology의 공식 제품이 아닙니다.

