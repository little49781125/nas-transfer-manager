# Contributing

Thank you for helping make direct NAS copying easier and safer. English and Korean issues and pull requests are welcome. You do not need access to a real NAS to contribute.

## Where work happens

- GitHub Issues: bugs, feature requests and reproducible compatibility reports.
- Pull requests: code, documentation, translations and review.
- [Roadmap](docs/ROADMAP.md): priorities and release gates. A planned feature is not a support claim.
- [Release policy](docs/RELEASE_POLICY.md): which checks must pass before a release.

For a substantial change, describe the user-visible problem in an issue before implementing a new architecture. Small fixes can go straight to a PR. Good first contributions include installation clarity, keyboard navigation, English UI groundwork and synthetic-data regression cases.

## Development

Use Go1.26+, Git and, for browser integration tests, Python3.10+, Node.js24+ and Chrome. Build and test:

```sh
go test ./...
go vet ./...
go build ./cmd/ntm
```

Use `scripts/run-local.sh` on Linux or `scripts/run-local.ps1` on Windows for two disposable demo nodes. See [testing](docs/TESTING.md) for actual browser tests and platform limits.

## Pull request checklist

- Explain the problem and resulting behavior; link its issue when applicable.
- Use small commits and include tests for integrity, permissions or recovery changes.
- State what you actually ran. Distinguish mocks, native processes, Linux Docker and physical NAS tests.
- Preserve existing config, certificates, administrator credentials, peer identities and saved jobs. Do not silently initialize or migrate an existing directory.
- Never replace an existing destination, auto-delete a source or weaken directory/link/mount/private-stage checks to make a test pass.
- Do not add host agents, Docker socket access, privileged containers or host-network defaults.
- Include no passwords, tokens, private keys, real NAS addresses, personal filenames or private deployment/evidence records.
- Keep dependency licenses and generated distribution notices intact.

Default CI is read-only with respect to external services. It must not access a contributor's NAS, deploy an app, upload an image or run code with repository write tokens for a fork PR.

Contributions are accepted under the project's Apache-2.0 license. Do not submit code you cannot license or copy a proprietary ACL implementation. Protocol descriptions and independently implemented parsers must cite their sources and limits.

한국어 이슈와 PR도 환영합니다. 실제 사용자 파일이나 NAS 계정은 보내지 말고, 합성 파일을 이용한 재현 방법을 적어 주세요. 실행하지 않은 시험은 미검증으로 표시합니다.
