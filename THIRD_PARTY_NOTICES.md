# 포함한 외부 라이브러리

## @noble/hashes 2.4.0

PC 파일의 전체 SHA-256을 Web Worker에서 점진적으로 계산할 때 사용한다. 브라우저가 파일 전체를 메모리에 올리거나 실행 중 외부 CDN에 접속하지 않도록 필요한 ES 모듈 네 개를 제품에 포함했다. Go 수신 측은 별도의 표준 `crypto/sha256` 구현으로 독립 검증한다.

- 공식 소스·API: https://github.com/paulmillr/noble-hashes
- 고정 패키지: https://registry.npmjs.org/@noble/hashes/-/hashes-2.4.0.tgz
- 확인일: 2026-12-02
- 라이선스: MIT, 원문은 `cmd/ntm/web/vendor/noble-hashes/LICENSE`에 포함한다.
- npm 배포물의 SHA-512 SRI를 대조한 뒤 원본 파일을 그대로 추출했다. 별도의 서명·빌드 재현성 검증은 하지 않았다.

SRI: `sha512-X5XaVWZIBCT7HHZGm5I7ZQXDwLG+bGXuSrMQAW+7Zvl87h1kmc1ZB1VSRJcpUfoUrGQp4Fkoxm5kZ+Ms+aW+eA==`

| 파일 | SHA-256 |
|---|---|
| `sha2.js` | `471746bba6ec4c6238ca41358d1d3b40b6ff31cf3363f0b4d550c649c1a8e83b` |
| `_md.js` | `60cf3010fda89e3e4d3f0e7ff1ce249e9c467f34b4fd41b6fd6101d9f69be763` |
| `utils.js` | `037ad49adb78168b6b699598fd33f85f7877456b1d28b4d032e2a1a16807947c` |
| `_u64.js` | `b09da8c07fe8187c07649494cdb7cd0bcf13df90b506a9473d19e4d5f8c2e102` |
| `LICENSE` | `4f221aee6e072336700c408c68ab3b96a3fc09f6aebe6f48f1bd99e5ef13faec` |

같은 디렉터리의 `package.json`은 로컬 Node.js 시험에서 ES 모듈로 취급하도록 이 프로젝트가 추가한 파일이며 배포 원본에 포함된 파일이 아니다.

Go의 외부 의존성은 `go.mod`·`go.sum`에 고정한다. 이 문서는 위에서 직접 포함한 파일의 출처를 기록한다.

## github.com/minio/sha256-simd v1.0.1

큰 파일의 SHA-256 계산에서 일부 x86 CPU의 SHA 명령을 활용한다. 지원하지 않는 CPU에서는 표준 Go 구현으로 전환한다. 알고리즘과 저장된 해시 형식은 그대로이며 표준 구현과 비교하는 회귀 시험을 포함한다.

- 원본 및 라이선스 https://github.com/minio/sha256-simd
- Apache-2.0. Docker 빌드 시 연결된 모듈의 라이선스 고지를 수집한다.

## golang.org/x/text v0.44.0

2026-12-03 서버의 파일 이름 검색에 `unicode/norm`의 NFC 정규화를 사용한다. 한글 조합형/완성형 표기가 달라도 검색할 수 있도록 비교 문자열만 정규화하며 실제 경로·파일명은 바꾸지 않는다. 공식 모듈 프록시의 버전·Go 1.26 요구사항과 [공식 API 문서](https://pkg.go.dev/golang.org/x/text@v0.44.0/unicode/norm)를 확인했다. 버전과 Go 모듈 체크섬을 고정했으며 BSD-3-Clause 원문·고지는 Docker 묶음의 라이선스 수집기가 실제 링크된 모듈에서 포함한다. 별도 소스 서명 검증을 수행한 것으로 주장하지 않는다.
