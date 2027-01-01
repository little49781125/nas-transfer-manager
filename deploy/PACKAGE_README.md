# NAS Transfer Manager — 사설 MVP 설치 묶음

이 묶음은 같은 Linux/amd64 프로그램을 두 Docker 호스트에 설치하는 로컬 개발 배포물이다. 한국어 웹 GUI, 관리자 로그인, 상호 인증, 파일·폴더 복사, 중단·재개, SHA-256, 작업 기록과 복사 속도 제한을 포함한다. 작업 기록은 서버별 최근100개 안에서 이름·상태로 필터하며 표시된 복사만 일괄 제어한다. 각 노드의 앱 전용 공간만 사용한다. 기존 NAS 공유의 연결·ACL, 미디어 미리보기·휴지통, 자동 업데이트/롤백은 제공하지 않는다.

이 묶음은 새로 만든 Docker 이미지 archive다. Docker가 archive를 불러올 때 내부 config를 정규화해 `package.json`의 원본 `image_id`와 다른 로컬 ID를 만들 수 있으므로, `node.env.example`의 생성된 **고정 태그**를 사용한다. `package.json`의 `runtime_verified=false`는 패키지 자체의 실행 증거가 없는 상태를 뜻하므로, 운영 remu·ramu에서의 반입/생성/시작은 이 파일만으로 승인되지 않으며 별도 실행 범위를 따른다. 기존 설치·복구 RUN의 이미지나 데이터 공간을 아래 신규 설치 예시로 대체하지 않는다.

## 포함 파일

- `ntm-app-linux-amd64.tar`: 서비스용 Docker archive. OS·패키지 관리자·쉘·Docker 소켓은 없다.
- `ntm-smoke-linux-amd64.tar`: 별도 기능 진단 이미지. 앱 대신 실행하지 않는다.
- `compose.yaml`, `node.env.example`: 앱 전용 named volume 하나를 쓰는 초기화/실행 예시.
- `package.json`, `SHA256SUMS`: 고정 이미지 ID와 파일 해시. `node.env.example`의 이미지 ID는 이 묶음에 맞춰 생성했다.
- `licenses/`, `THIRD_PARTY_NOTICES.md`: 포함 코드의 라이선스와 고지.

## 신규 Docker 호스트에서 준비

Docker Engine·Compose v2·관리 권한이 필요하다. 기존 앱/데이터가 없는 **새 전용 설치**에만 다음 예시를 적용한다. DSM 관리자 계정이나 호스트 프로그램을 설치하는 절차는 아니다. UID/GID 61042의 기존 계정·그룹·프로세스 충돌과 자원/포트/저장소 상태를 먼저 확인한다. 오류를 해결하려고 privileged, host network, root 사용자, capability나 호스트 mount를 추가하지 않는다.

아래는 Linux의 Bash 관리 터미널 예시다. Docker 관리 권한을 먼저 준비하며 앱 비밀번호 입력 파이프에 `sudo -S`를 섞지 않는다.

```sh
sha256sum -c SHA256SUMS
docker load -i ntm-app-linux-amd64.tar
cp -n node.env.example node.env
```

`node.env`에서 다음을 정한다. 비밀번호는 넣지 않는다.

- `NTM_IMAGE`: `node.env.example`에 있는 archive 전용 고정 태그를 유지한다. `docker load`가 출력한 태그가 같은지 확인하고 다른 이미지를 사용하지 않는다.
- `NTM_DATA_VOLUME`: 기존에 없는 새 전용 volume 이름으로 바꾼다. 예시의 `REPLACE_WITH_NEW_ID`를 고유 값으로 교체한다.
- `NTM_NODE_ID`: 노드마다 다른 이름. 예: `local-a`, `local-b`.
- `NTM_ORIGIN`, `NTM_BIND_ADDRESS`, `NTM_PORT`: 한 호스트에서 확인할 때 기본 loopback HTTPS를 쓸 수 있다. 두 NAS를 연결하려면 두 컨테이너와 브라우저에서 도달할 수 있는 각 NAS의 서로 다른 LAN 주소/HTTPS 포트를 사용해야 한다. 다른 컨테이너의 `127.0.0.1`은 NAS를 가리키지 않는다.

아래 `ntm-local-a` 프로젝트 이름과 volume 예시는 **사용 중이지 않은 이름**이어야 한다. 이름을 바꾸면 모든 후속 명령에 같은 값을 쓴다. 기존 리소스 조회가 권한/연결 오류로 실패한 경우 이를 ‘없음’으로 간주하지 않는다.

```sh
docker volume inspect ntm_local_a_REPLACE_WITH_NEW_ID
# 위 조회가 정확히 "no such volume"인 경우에만 신규 생성:
docker volume create --label org.ntm.purpose=managed-app-v1 --label org.ntm.install=REPLACE_WITH_NEW_ID ntm_local_a_REPLACE_WITH_NEW_ID
docker compose -p ntm-local-a --env-file node.env --profile setup config
```

## 새 빈 공간을 한 번만 초기화

setup은 네트워크/포트 없이 UID/GID 61042로 실행한다. Docker의 빈 named volume copy-up이 이미지의 `/data` 소유권·0700을 유지해야 하며 맞지 않으면 앱이 중단한다. chown·ACL 변경으로 자동 해결하지 않는다. 관리 암호는 UTF-8 12~1,024바이트이고 Argon2id 해시로만 저장한다. 다음 숨김 입력은 Bash용이며 암호를 명령 인자·파일·로그에 넣지 않는다.

```bash
(
  set +x
  IFS= read -r -s -p '새 앱 관리자 비밀번호: ' ntmSetupPassword || exit 1
  printf '\n'
  IFS= read -r -s -p '비밀번호 다시 입력: ' ntmSetupConfirmation || exit 1
  printf '\n'
  if [[ "$ntmSetupPassword" != "$ntmSetupConfirmation" ]]; then
    unset ntmSetupPassword ntmSetupConfirmation
    printf '비밀번호가 일치하지 않습니다.\n' >&2
    exit 1
  fi
  printf '%s\n' "$ntmSetupPassword" |
    docker compose -p ntm-local-a --env-file node.env run --rm -T --no-deps setup
  ntmSetupStatus=${PIPESTATUS[1]}
  unset ntmSetupPassword ntmSetupConfirmation
  exit "$ntmSetupStatus"
)
```

종료 코드 0과 공개 초기화 결과를 확인한다. 설정·인증키·상태 DB, 읽기 전용 합성 예제 `fixtures`, 수신용 `received`가 앱 volume 안에 준비된다. 기존 파일이나 초기화 표식이 있으면 재사용하지 않고 중단한다. 실패 흔적을 지우거나 setup을 반복해 덮어쓰지 않는다. 사용자 공유·homes·전체 볼륨은 연결하지 않는다.

## 앱 사용과 두 노드 연결

```sh
docker compose -p ntm-local-a --env-file node.env up -d app
docker compose -p ntm-local-a --env-file node.env ps
```

기본 예시는 `https://127.0.0.1:8543`이다. origin용 자체 서명 인증서를 생성하므로 브라우저에서 인증서 신뢰 확인이 필요하다. 인증서 검증을 전역으로 끄는 절차나 자동 공인 인증서 발급/갱신은 제공하지 않는다.

다른 호스트에도 **같은 앱 이미지**를 설치하되 노드 ID·전용 volume·LAN origin·프로젝트 이름을 구분한다. 같은 관리자 암호를 각각 선택할 수 있지만 자동 암호 동기화는 없다. 양쪽 웹 GUI의 **서버 연결**에서 공개 등록 정보를 교환하고, 서버 ID·주소·인증서 지문을 서로 대조해 각 노드에서 등록한다. 비밀번호나 개인키를 교환하지 않는다.

파일 전송 화면의 원본을 첫 노드 `fixtures`, 대상을 상대 노드 `received`로 선택해 합성 예제를 복사한다. 작업 기록의 검증 완료와 SHA-256을 확인한다. 대형 합성 파일은 PC 업로드로 전용 공간에 추가할 수 있다. 복사 전 **새 복사 속도**에서 제한을 선택하고 중단/이어받기 버튼을 사용할 수 있다. 속도 설정은 작업에 보존되며 전체 NIC나 CPU 사용률의 엄격한 제한이 아니다. 파일 내용은 노드끼리 직접 전달한다.

GUI는 파일 목록을 조회한 서버 정보를 복사·검색·다운로드·폴더 생성·업로드에도 고정한다. 목록을 본 뒤 서버 등록이 바뀌면 작업을 다른 서버로 넘기지 않고 거부하므로 목록을 다시 확인한다. 복사에는 선택 당시의 원본 정보도 작업에 저장한다. 이 정보는 파일의 내용/수정 시각 snapshot을 뜻하지 않는다. API에서 같은 보장이 필요하면 목록/검색의 `X-NTM-Source-Identity`, 폴더 생성의 `X-NTM-Target-Identity`, 다운로드의 `source_identity`, 복사 body의 `expected_source_identity`를 같은 조회 값으로 전달한다. 생략한 기존 명시적 API 요청은 현재 등록을 대상으로 하는 이전 의미를 유지한다.

기존 대상은 덮어쓰지 않는다. 원본을 삭제하는 이동 기능은 없다. 전송이 실패하면 이유를 확인하며 손상된 부분 파일/상태를 자동 삭제해 수리하지 않는다. 현재 원본 파일당 64GiB, 폴더당 512개 항목/깊이 32/합계 64GiB, 수신 노드당 복사 1개다. 작업 중단/재개 API를 직접 쓰는 클라이언트는 목록 조회와 같은 `X-NTM-Target-Identity`를 전달해야 한다. 양쪽 앱 버전을 동일하게 유지한다.

## 중지·보존·업데이트

```sh
docker compose -p ntm-local-a --env-file node.env stop app
```

같은 설정·데이터로 재시작할 때는 `up -d app`만 사용하고 setup을 반복하지 않는다. `restart: no`이므로 NAS 재부팅 뒤 자동 시작 정책은 별도로 검토해야 한다. 강제 종료 후의 작업은 자동 재실행하지 않고 일시정지 상태에서 사용자가 재개한다.

프로젝트를 해제할 때의 `docker compose ... down`은 external 앱 volume을 삭제하지 않는다. 앱 volume·이미지를 지우는 명령은 이 안내에 포함하지 않는다. 업데이트 전에 앱을 중지하고 설정·키·작업 상태·수신 파일과 체크포인트가 들어 있는 **전용 volume 전체를 같은 시점으로 백업**한다. 비밀번호 변경과 새 필드가 저장된 DB는 이전 바이너리에서 거부될 수 있다. 자동 백업·롤백과 기존 설치의 origin 변경은 아직 지원하지 않는다.

메모리/swap은 256MiB, tmpfs는 16MiB다. CPU shares·GOMAXPROCS·GOMEMLIMIT·nproc는 전체 CPU 사용률/RSS/컨테이너 PIDs의 엄격한 상한이 아니다. volume 총량 quota도 없다. 운영 영향·저장소 경보·원치 않은 권한이 발견되면 후속 작업을 중단하고 기존 데이터를 보존한다.
