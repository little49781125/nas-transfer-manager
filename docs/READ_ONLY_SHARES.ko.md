# 새 연습 설치에 읽기 전용 폴더 연결하기

[English](READ_ONLY_SHARES.md) · [설치 안내](INSTALLATION.ko.md)

이 방법은 **새 연습 설치**에만 사용합니다. 기존 앱의 관리자 계정·인증서·서버 연결·작업 기록을 옮기거나 업데이트하지 않습니다. 기존 앱 데이터로 초기 설정을 실행하지 마세요. 연결한 폴더는 볼 수만 있고 쓰기 대상으로 사용할 수 없습니다. 일반 DSM 공유의 안전한 쓰기와 모든 공유 자동 연결은 아직 지원하지 않습니다. 명시적으로 쓰기를 허용한 공유에서는 이름 변경과 휴지통 이동·복구를 사용할 수 있습니다.

현재 소스는 PC Docker의 합성 폴더 두 개로 목록 조회 및 쓰기 거부를 시험했습니다. 아래 절차 전체와 임의 DSM 공유의 권한은 실제 NAS에서 검증하지 않았습니다. 먼저 별도의 빈 시험 공유에서 확인하세요.

## 준비

1. [설치 안내의 Docker 준비](INSTALLATION.ko.md#2-새-docker-연습-설치-준비)에 따라 이미지를 빌드합니다. Docker와 Compose가 정상 실행되어야 합니다.
2. DSM에서 읽을 권한이 있는 **전용 시험 공유 두 개의 실제 경로**를 확인합니다. 아래 `/volume1/SHARE_A`, `/volume1/SHARE_B`는 예시이므로 자신의 시험 경로로 바꾸세요. 전체 `/volume1`, `homes`, 시스템 폴더, 잠긴 암호화 공유나 사용자 운영 파일은 이 시험에 사용하지 마세요.
3. 아래의 `ntm-example-data`, `ntm-example`은 새 이름으로 정합니다. `docker volume ls`와 `docker ps -a`를 확인해 이름이 이미 있으면 사용하지 마세요. Docker 권한·접속 오류는 이름이 없다는 증거가 아닙니다. 기존 앱 컨테이너나 볼륨 이름을 재사용하지 마세요.
4. Docker의 읽기 전용 연결은 구형 커널에서 **하위 마운트까지 자동으로 읽기 전용이 아닐 수 있습니다.** 아래 옵션은 하위 마운트를 포함하지 않습니다. Docker 버전이 해당 옵션을 거부하면 중단하세요. 옵션을 빼고 계속하지 마세요. [Docker 공식 설명](https://docs.docker.com/engine/storage/bind-mounts/)

다음 예시는 `bind-recursive=disabled`를 지원하는 Docker에서만 실행합니다. DSM의 Docker 24 환경에서 쓰이는 `bind-nonrecursive`는 최신 Docker에서는 거부될 수 있습니다. 각 장비에서 지원 여부와 실제 마운트 상태를 확인해야 하며, 어느 쪽도 지원하지 않으면 이 절차로 운영 공유를 연결하지 마세요.

## 새 볼륨과 초기 설정

다음은 Bash 명령입니다. 경로에 쉼표가 있으면 이 예제를 그대로 사용하지 마세요. 비밀번호는 프로그램 전용으로 새로 정하고 DSM 비밀번호를 재사용하지 않습니다.

```bash
docker volume create --label org.ntm.purpose=readonly-preview ntm-example-data

read -r -s -p '새 프로그램 비밀번호 (12자 이상): ' ntm_password
printf '\n'
printf '%s\n' "$ntm_password" | docker run --rm -i --network none \
  --read-only --user 61042:61042 --cap-drop ALL \
  --security-opt no-new-privileges:true --memory 128m --cpu-shares 128 \
  --tmpfs /tmp:rw,noexec,nosuid,nodev,size=16m,uid=61042,gid=61042,mode=0700 \
  --mount type=volume,src=ntm-example-data,dst=/data \
  --mount type=bind,src=/volume1/SHARE_A,dst=/shares/alpha,readonly,bind-recursive=disabled \
  --mount type=bind,src=/volume1/SHARE_B,dst=/shares/beta,readonly,bind-recursive=disabled \
  ntm:local -init /data/node -node-id preview-a -listen 0.0.0.0:8443 \
  -origin https://127.0.0.1:18543 \
  -share-readonly alpha=/shares/alpha -share-readonly beta=/shares/beta
unset ntm_password
```

초기 설정이 성공했을 때만 다음으로 진행합니다. 실패했으면 생성된 데이터의 상태를 확인하고 보존하세요. 파일을 삭제하거나 기존 볼륨에 재실행하지 않습니다. 각 공유에 대해 마운트와 `-share-readonly`를 한 쌍으로 지정해야 하며, 자동으로 다른 공유가 추가되지는 않습니다.

## 실행 및 확인

동일한 새 볼륨과 **동일한 두 읽기 전용 경로**를 사용합니다. 이 예시는 해당 컴퓨터의 `127.0.0.1:18543`에만 공개합니다. NAS를 다른 장치에서 열려면 NAS의 LAN 주소와 포트를 초기 설정의 `-origin`과 실행의 `-p`에 일치시키고, 사용 가능한 포트와 네트워크 경계를 미리 확인해야 합니다.

```bash
docker run -d --name ntm-example --read-only --user 61042:61042 --cap-drop ALL \
  --security-opt no-new-privileges:true --memory 128m --cpu-shares 128 \
  --tmpfs /tmp:rw,noexec,nosuid,nodev,size=16m,uid=61042,gid=61042,mode=0700 \
  -p 127.0.0.1:18543:8443 \
  --mount type=volume,src=ntm-example-data,dst=/data \
  --mount type=bind,src=/volume1/SHARE_A,dst=/shares/alpha,readonly,bind-recursive=disabled \
  --mount type=bind,src=/volume1/SHARE_B,dst=/shares/beta,readonly,bind-recursive=disabled \
  ntm:local -config /data/node/config/node.json
```

실행 직후 `docker inspect ntm-example`에서 두 공유 마운트가 각각 `RW: false`이고 의도한 경로인지 확인합니다. 이 값만으로 하위 마운트나 DSM ACL 전체가 안전하다고 단정할 수 없습니다. 앱에서 `alpha`, `beta` 목록을 열고 쓰기 버튼이 비활성화되는지 확인합니다. 접근이 거부되면 운영 공유 ACL을 변경하거나 root·특권 컨테이너로 우회하지 말고 중단하세요. 추가 그룹이 필요한 경우 해당 그룹의 실제 접근 범위를 먼저 검토해야 합니다.

프로그램만 멈추려면 `docker stop ntm-example`을 사용합니다. 데이터 볼륨은 삭제하지 않습니다. 이 예제는 앱 설정 변경·이미지 업데이트·기존 설치 복원을 수행하지 않습니다.

## 읽기 전용으로 연결한 공유 추가하기

개발 중인 최신 소스에는 DSM 공유 탐색 설정이 없는 앱에서도 명시적 마운트를 추가하는 실행 옵션이 있습니다. 예를 들어 `-extra-readonly-share 'photos|/mnt/ntm/shares/photos|/volume1/photos'`는 순서대로 고유 ID, 컨테이너 경로, 해당 DSM 공유 경로를 뜻합니다. 공유마다 옵션을 반복하며 기존·추가 공유를 합해 최대 64개입니다. `|`는 구분자이므로 셸에서는 전체를 따옴표로 묶고, 경로 자체에 `|`가 있으면 사용할 수 없습니다. 이전 미리보기 이미지에는 이 옵션이 없을 수 있습니다. DSM 탐색 설정이 없다면 명시적으로 연결한 공유만 표시하며 DSM에 접속하지 않습니다.

이 옵션이 Docker 마운트를 만들거나 DSM ACL·저장된 앱 설정을 바꾸지는 않습니다. 사용자가 정확한 공유를 읽기 전용으로 연결해야 하며, 앱은 독립된 읽기 전용·비공유 마운트와 하위 마운트 부재, 비관리자 실행, capability 제거 및 no-new-privileges를 확인하지 못하면 시작을 거부합니다. 각 공유의 앱 내 승인도 필요합니다. 재시작할 때 같은 마운트와 옵션을 유지해야 하며, 누락하면 기존 승인 기록은 보존하되 해당 공유를 사용할 수 없는 상태로 표시합니다.

모든 공유가 자동 연결되는 기능은 아닙니다. 이 옵션은 PC Linux 컨테이너에서만 시험했고 실제 DSM Linux 4.4에서는 미검증입니다. 배포 설정을 바꾸기 전 앱을 정상 종료하고 백업을 검증하세요. 전체 볼륨·`homes`·Docker 소켓·운영 공유 쓰기 연결에는 사용하지 마세요. 일반 DSM ACL 보존 쓰기도 미완성입니다.
