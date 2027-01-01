# 설치 및 사용 안내

[English](INSTALLATION.md)

이 프로그램은 아직 **개발 미리보기**입니다. 이 안내로 만드는 새 설치는 연습용 폴더를 사용합니다. 기존 NAS의 모든 공유 폴더를 자동으로 연결하지 않으며, 일반 DSM 공유의 권한을 그대로 유지한 쓰기는 아직 지원하지 않습니다. 명시적으로 쓰기를 허용한 공유에서는 파일·폴더 이름 변경과 휴지통 이동·복구를 사용할 수 있습니다. 휴지통의 항목은 확인 후 수동으로 완전히 삭제할 수 있지만 자동으로 지워지지는 않습니다. 안전한 30일 자동 정리는 아직 보류되어 있습니다. 실제 운영 공유에는 적용하지 마세요.

이미 프로그램을 설치했다면 **새 설치 명령을 기존 데이터에 실행하지 마세요.** 관리자 정보, 인증서, 서버 연결과 작업 기록이 들어 있는 기존 데이터는 보존해야 합니다. 아래의 초기 설정은 새 연습용 공간에만 사용합니다.

## 1. PC에서 먼저 둘러보기

1. Windows 또는 Linux PC에 Go 1.26 이상과 최신 브라우저를 준비합니다. macOS 네이티브 실행은 아직 검증하지 않았습니다.
2. [GitHub 저장소](https://github.com/little49781125/nas-transfer-manager)에서 소스를 내려받아 해당 폴더를 엽니다.
3. Windows에서는 PowerShell을 열고 다음을 실행합니다.

   ```powershell
   .\scripts\run-local.ps1
   ```

   Linux에서는 `sh scripts/run-local.sh`를 실행합니다.
4. 화면에 표시된 **이 PC의 HTTPS 주소**와 임시 연습용 비밀번호로 로그인합니다. 자체 서명 인증서가 표시되므로 주소가 안내된 로컬 주소와 같은지 확인합니다. DSM 비밀번호를 연습용으로 재사용하지 마세요.
5. 양쪽 폴더를 열고 연습 파일을 선택한 다음 반대쪽의 **여기에 복사**를 눌러 봅니다. 아래의 복사 목록에서 진행 상황을 볼 수 있습니다. 이 연습은 실제 NAS 공유를 연결하지 않습니다.

## 2. 새 Docker 연습 설치 준비

이 절차는 Docker 명령을 실행할 수 있는 사용자를 위한 개발 미리보기입니다. NAS에서 처음 사용한다면 DSM 패키지 센터에서 장비가 지원하는 **Container Manager**를 설치하고, 터미널에서 `docker info`와 `docker compose version`이 성공하는지 먼저 확인하세요. 메뉴와 패키지 지원 여부는 DSM 버전과 모델에 따라 다를 수 있습니다. [Synology의 Container Manager 프로젝트 안내](https://kb.synology.com/ko-kr/DSM/help/ContainerManager/docker_project?version=7)를 참고하세요.

아래 명령은 소스가 있는 폴더에서 실행합니다. 기존 NAS 설치에 적용하는 업데이트 절차가 아닙니다. 오류가 나면 기존 데이터나 설정을 지워서 해결하지 말고 중단하세요.

명령을 직접 조합하기 어렵다면 `examples/node.env.example`을 `examples/node.env`로 복사하고 값을 채운 뒤 다음 도우미를 실행할 수 있습니다. 이 도우미는 **새 볼륨만** 만들며 이미 존재하는 볼륨을 사용하거나 삭제하지 않습니다.

```powershell
.\scripts\install-preview.ps1
```

Linux에서는 다음을 사용합니다.

```sh
sh scripts/install-preview.sh
```

Windows에서 Linux/amd64 설치 묶음을 만들려면 깨끗한 체크아웃에서
`scripts/build-package.ps1`를 실행하세요. 새 출력 폴더에 이미지 archive,
`compose.yaml`, 안내서와 `SHA256SUMS`를 만듭니다. 이미 있는 출력 폴더는
덮어쓰지 않습니다. `docker load` 뒤에는 `node.env.example`에 생성된 이미지
태그를 그대로 사용하세요. Docker가 archive를 읽을 때 이미지 ID를 정규화할
수 있으므로 영수증의 원본 config digest로 태그를 바꾸지 않습니다.

비밀번호는 화면에 저장하지 않고 입력받습니다. 이미지가 로컬에 없거나 볼륨 이름이 이미 사용 중이면 중단합니다.

1. 이 컴퓨터에서 새 이미지를 빌드합니다.

   ```sh
   docker build -t ntm:local .
   ```

2. `examples/node.env.example` 파일을 `examples/node.env`로 복사합니다. 편집기로 열어 다음 값을 확인합니다.
   - `NTM_IMAGE=ntm:local`
   - `NTM_DATA_VOLUME`: 기존에 사용한 적이 없는 새 이름. 예: `ntm-preview-a`
   - `NTM_NODE_ID`: 이 서버를 구분할 이름. 예: `preview-a`
   - `NTM_ORIGIN`, `NTM_BIND_ADDRESS`, `NTM_PORT`: 처음 PC에서 시험할 때는 예제의 로컬 주소와 포트를 유지합니다.
   - `NTM_NETWORK_NAME`: 여러 설치가 같은 Docker 호스트를 쓸 때 겹치지 않는 이름. 예: `ntm-preview-a-net`
   - `NTM_NETWORK_SUBNET`: LAN이나 다른 Docker 네트워크와 겹치지 않는 사설 대역. 기본값은 `172.30.0.0/28`입니다. NAS 방화벽에서 허용할 대역과 같아야 합니다.
3. 비밀번호는 이 파일에 적지 않습니다. `docker volume ls`를 확인해 사용할 이름이 이미 있으면 다른 새 이름을 고릅니다. Docker 연결이나 권한 오류가 나면 이름이 없는 것으로 판단하지 말고 중단합니다.
4. 아래의 `ntm-preview-a`를 **2번에서 정한 새 이름**으로 바꾸어 생성합니다. 실행 전에 다른 데이터가 들어 있는 이름이 아닌지 다시 확인하세요.

   ```sh
   docker volume create --label org.ntm.purpose=developer-preview ntm-preview-a
   ```

5. Bash에서 다음을 실행하고 새 프로그램 비밀번호를 입력합니다. 입력한 글자는 화면에 보이지 않습니다. DSM 비밀번호를 입력하지 마세요.

   ```bash
   read -r -s -p '새 프로그램 비밀번호 (12자 이상): ' ntm_demo_password
   printf '\n'
   printf '%s\n' "$ntm_demo_password" | docker compose --env-file examples/node.env -f examples/compose.yaml --profile setup run --rm -T setup
   unset ntm_demo_password
   ```

   이 단계가 성공했을 때만 계속합니다. 초기 설정이 기존 데이터나 비어 있지 않은 공간을 거부하면 중단하세요. 표식·설정·데이터베이스를 지우고 다시 실행하지 않습니다.
6. 프로그램을 실행합니다.

   ```sh
   docker compose --env-file examples/node.env -f examples/compose.yaml up -d app
   ```

   초기 설정에서 `provide the administrator password through redirected stdin` 오류가 나오면 비밀번호가 컨테이너에 전달되지 않은 것입니다. `docker run`으로 setup을 직접 실행하지 말고, 위 5번처럼 `printf ... | docker compose ... run --rm -T setup` 명령을 그대로 사용하세요. `-T`는 화면용 TTY만 끄며 파이프로 비밀번호를 전달할 수 있습니다. 비밀번호를 명령 줄이나 파일에 적지 마세요.

7. `NTM_ORIGIN`에 적은 주소로 접속해 앞에서 만든 **프로그램 비밀번호**로 로그인합니다. 예제 설치에는 연습용 읽기 폴더와 저장 폴더만 있습니다. 사용을 멈출 때는 다음 명령으로 앱만 중지하고 데이터는 보존합니다.

   ```sh
   docker compose --env-file examples/node.env -f examples/compose.yaml stop app
   ```

`down --volumes`, 기존 볼륨 삭제, 데이터 초기화나 복원은 업데이트 방법이 아닙니다.

## 3. 두 서버 연결하기

서로 다른 두 장비에서 **각각 새로운 데이터 볼륨과 서로 다른 서버 이름**으로 설치해야 합니다. 두 장비에서 접속 가능한 각자의 HTTPS 주소와 포트를 `NTM_ORIGIN`에, 해당 장비의 LAN 주소를 `NTM_BIND_ADDRESS`에 설정합니다. `127.0.0.1`은 다른 NAS에서 접근할 수 있는 주소가 아닙니다. 포트가 다른 프로그램과 겹치지 않는지 확인하고 신뢰할 수 있는 네트워크에서만 사용하세요.

두 내부 LAN 주소에 같은 포트를 공개하려면 `examples/compose.multilan.yaml`을 추가로 사용합니다. `NTM_PRIMARY_BIND_ADDRESS`와 `NTM_SECONDARY_BIND_ADDRESS`를 같은 NAS의 두 주소로 정한 뒤 `compose.yaml`과 이 파일을 함께 지정하세요. 두 번째 주소가 실제로 열려 있지 않으면 자동으로 속도가 올라가지 않습니다.

전송용 RAM 상한은 새 노드 초기화 때 `-transfer-buffer-mib 16..4096`으로 정합니다. 기본값은 1024MiB(1GiB)이지만 실제로 그만큼 예약하지는 않습니다. 4GiB로 올릴 때는 Docker 컨테이너 메모리 제한도 4GiB보다 높게(앱과 Go 실행 공간을 남겨) 직접 올려야 합니다. 새 Compose 예시는 컨테이너 1GiB·Go 메모리 768MiB로 시작하며, 기존 컨테이너의 제한은 자동으로 바꾸지 않습니다. NAS의 남은 메모리와 다른 서비스 사용량을 먼저 확인하세요.

1. 첫 번째 서버에 로그인하고 **서버 연결 → 연결 정보 복사**를 누릅니다.
2. 두 번째 서버에서 **서버 연결 → 연결 정보 붙여넣기**를 누릅니다.
3. 두 화면의 인증서 확인값 전체가 같은지 별도의 신뢰할 수 있는 방법으로 비교합니다. 같을 때만 확인란을 선택하고 **서버 등록**을 누릅니다.
4. 두 번째 서버의 연결 정보를 복사해 첫 번째 서버에 등록합니다. 양방향 등록이 끝나면 각 서버의 폴더 목록이 열리는지 확인합니다.

Docker 전용 네트워크를 만들 때는 기존 방화벽에서 허용한 주소 범위를 명시하고 실제 할당 범위를 확인하세요. NAS 본체에서 접속되더라도 앱 컨테이너에서는 차단될 수 있습니다. 양방향 서버 상태 확인을 사용하세요. 예상한 서버의 인증서 확인값을 별도로 확인한 후 진행하세요. 개인 키, 데이터베이스와 백업은 연결 정보로 주고받지 않습니다. 연결이 안 되면 주소·인증서·네트워크 경로를 확인하고 방화벽을 통째로 끄지 마세요.

## 4. 실제 공유 폴더와 기존 설치

예제에는 실제 공유 폴더가 연결되지 않습니다. 현재 버전은 연결하지 않은 모든 DSM 공유를 자동으로 열거나, 일반 DSM ACL을 보존하면서 안전하게 쓰는 기능이 완성되지 않았습니다. 먼저 전용 시험 공유와 읽기 전용 접근으로 확인해야 합니다. [Synology 권한 제한](SYNOLOGY.md)은 영어로 제공됩니다.

새 연습 설치에서 폴더를 명시적으로 읽기 전용 연결하는 방법은 [읽기 전용 공유 안내](READ_ONLY_SHARES.ko.md)를 참고하세요. 기존 NAS 설치를 업데이트하는 절차는 아닙니다.

운영 공유의 ACL을 임의로 없애거나, root 권한·전체 볼륨 쓰기·Docker 소켓 연결로 우회하지 마세요. Docker의 읽기 전용 마운트도 하위 마운트에 대해 커널 버전별 차이가 있으므로 단순히 읽기 전용 옵션만으로 전체 격리를 보장하지 않습니다. [Docker 공식 설명](https://docs.docker.com/engine/storage/bind-mounts/)을 참고하세요.

기존 설치의 업데이트 전에는 작업을 일시정지하고 앱을 정상 종료한 뒤 **일관된 비공개 백업을 만들고 검증**해야 합니다. 초기 설치 명령을 다시 실행하지 마세요. 자동 업데이트·복구·마이그레이션은 아직 지원하지 않습니다. 문제가 있으면 파일을 삭제하거나 덮어쓰지 말고 [GitHub 이슈](https://github.com/little49781125/nas-transfer-manager/issues)에 증상을 알려 주세요. 비밀번호, 인증서 개인 키와 개인 파일명은 올리지 마세요.

