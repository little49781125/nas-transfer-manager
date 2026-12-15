# Security reporting

This project is a developer preview. No stable security support window or external security audit is claimed. Keep it on a trusted network and use synthetic files before connecting valuable data.

Do not post a working exploit against a real NAS, credentials, private keys, public home addresses or personal file listings in an issue. Prefer GitHub's private vulnerability reporting on this repository's **Security** tab when available. If that option is unavailable, open an issue titled **Request a private security contact** without the vulnerability details so a maintainer can arrange a private channel.

Useful private reports include the source commit/version, affected route or storage operation, a synthetic reproducer, expected boundary and observed result. A proof must not modify other people's devices or files.

Important boundaries include peer certificate/identity pins, authenticated admin requests, CSRF protection, exported-root identity, mount boundaries, no-follow traversal, single-link files, private staging and no-replace publication. A checksum does not replace these controls. A permission or data-integrity failure must not be handled by granting root privileges or disabling a check.

Maintainers will acknowledge and assess reports as capacity permits. No response deadline or bounty is promised. Please coordinate publication of a fix before sharing exploitable details.
