# Release policy

Open-source development and contributions happen on GitHub. Publishing the source does not imply that an installable build is stable. No automatic NAS deployment, registry publication or release upload runs from a pull request.

Before a versioned developer preview:

1. A clean checkout builds on the documented Go version, native Linux/Windows tests and vet pass, and the actual Dockerfile builds.
2. A fresh installation using only public instructions can log in, browse and pair two disposable nodes.
3. Actual direct copies in both directions pass independent SHA-256, partial-file resume, restart persistence, modification times and destination collision checks.
4. Actual browser selection/copy/progress/verification/logout work; narrow-screen layout is checked.
5. Earlier job records/config/identity remain readable without silent initialization or migration. A backup has been independently verified before any real app upgrade.
6. Public artifacts contain no personal data, raw NAS evidence, addresses, credentials, private keys or access tokens. Include project/dependency licenses and SHA-256 checksums for downloadable artifacts.
7. CI results are observed on the exact source commit. Known limits and unrun hardware cases appear in release notes.

Until these pass, keep the release **Unreleased**. A future `0.1.0-alpha` must be labeled a developer preview with explicit Synology ACL restrictions. A stable release requires broader real-world installation/recovery evidence and a reviewed support/update story.

The latest CI evidence for the current development head is recorded in
[`docs/evidence/github-ci-8904e0e-20270101.md`](evidence/github-ci-8904e0e-20270101.md).

Maintain one issue per substantial task, reference issues from PRs, and close a task only after its stated acceptance checks pass. Do not create fictitious community contributions, ratings or usage claims. Preserve a clear changelog and invite specific, testable contributions.
