# NAS Transfer Manager

**두 NAS의 폴더를 한 화면에서 열고, 파일을 선택해 안전하게 복사하세요.**

[English](README.md) · [설치](docs/INSTALLATION.md) · [개발 계획](docs/ROADMAP.md) · [기여하기](CONTRIBUTING.md)

같은 웹앱을 두 NAS에 설치하는 파일 관리자입니다. 어느 NAS에 접속해도 양쪽 폴더를 탐색하고 복사를 시작할 수 있습니다. 파일 데이터는 NAS끼리 직접 주고받습니다.

**현재는 개발 미리보기입니다.** 기본 복사 기능은 동작하지만 임의 Synology 공유의 ACL을 유지한 쓰기, 쉬운 최초 설치, 영문 UI는 개발 중입니다. 정식 배포판으로 소개하지 않습니다. 사진·영상 미리보기, 압축, 휴지통, 자동 이동·원본 삭제는 아직 없습니다.

텍스트 파일 하나를 선택한 뒤 **텍스트 미리보기**를 누르면 다운로드 없이 앞부분 64 KiB를 확인할 수 있습니다. UTF-8과 BOM이 있는 UTF-16을 지원합니다.

## 다운로드

[v0.1.0-alpha 개발 프리뷰](https://github.com/little49781125/nas-transfer-manager/releases/tag/v0.1.0-alpha)에서 Linux amd64 Docker 이미지와 체크섬을 받을 수 있습니다. Go 없이 PC에서 먼저 시험하려면 ZIP의 체크섬을 확인하고, 압축을 푼 뒤 `START-HERE.ko.md`를 여세요.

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

터미널에 표시된 로컬 HTTPS 주소로 접속하고 자동 생성된 연습용 비밀번호로 로그인하세요. 로컬 전용 자체 서명 인증서를 사용하므로 표시된 loopback 주소인지 먼저 확인합니다. DSM 비밀번호를 연습용으로 사용하지 마세요. macOS의 네이티브 실행은 지원을 검증하지 않았습니다.

1. 왼쪽에서 폴더 이름을 눌러 엽니다. 파일 행이나 체크박스로 복사할 파일을 선택합니다.
2. 오른쪽에서 다른 NAS와 저장할 폴더를 선택합니다.
3. **여기에 복사**를 누릅니다. 화면 아래에서 진행률과 속도를 확인합니다.
4. 중단한 작업은 **이어받기**로 계속합니다. 완료한 작업의 **파일 확인 결과 자세히 보기**에서 원본과 수신 측 SHA-256을 확인합니다.

파일·폴더 복사, 다중 선택, 검색·정렬, 속도 제한, PC 업로드·다운로드, 작업 기록, 중단·재개, 재시작 후 복구가 구현돼 있습니다. 기존 대상 파일은 자동으로 덮어쓰지 않습니다.

선택한 저장 폴더의 권한과 안전 조건을 확인하지 못하면 복사·업로드·새 폴더 버튼이 꺼지고 이유가 표시됩니다. 저장 여부를 알려 주지 않는 이전 버전 서버는 탐색만 가능하므로 양쪽 앱의 버전을 맞춰 주세요.

## 실제 NAS에 연결하기 전

Docker에 연결하고 앱에서 허용한 폴더만 표시됩니다. 연결하지 않은 모든 공유를 자동으로 볼 수 있는 것은 아닙니다. 쓰기 대상과 내부 임시 저장소는 소유권·권한·디렉터리 식별·마운트 경계·링크 검사를 통과해야 합니다. 읽을 수 있다고 쓰기도 안전한 것은 아닙니다.

Synology ACL 때문에 POSIX 권한이 다르게 보일 수 있습니다. 오류를 없애려고 기존 ACL을 제거하거나 root 실행·전체 볼륨 연결·보호 검사 해제를 하지 마세요. 실제 공유 연결은 [설치 안내](docs/INSTALLATION.md)와 [Synology 제한](docs/SYNOLOGY.md)을 먼저 확인하세요.

## 함께 만들어요

영문 UI, 접근성, 설치 간소화, ACL 보존 접근, 재현 가능한 오류 보고 등 다양한 기여를 환영합니다. 이슈·PR·개발 계획·배포 이력은 GitHub에서 관리합니다. 개발 환경이나 NAS 접속 권한을 제공할 필요는 없습니다.

[기여 안내](CONTRIBUTING.md) · [버그/기능 제안](https://github.com/little49781125/nas-transfer-manager/issues/new/choose) · [보안 제보](SECURITY.md)

프로젝트 코드는 Apache-2.0입니다. 외부 라이브러리는 각자의 라이선스를 따릅니다. Synology의 공식 제품이 아닙니다.
