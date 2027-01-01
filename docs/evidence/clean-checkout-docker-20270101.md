# Clean checkout Docker rehearsal — 2027-01-01

A fresh clone of the public `codex/ui-navigation` branch was built without
pulling a new base image:

- image tag: `ntm:clean-checkout-9c053f5`;
- image ID: `sha256:a2a0532ea700738a3c977c28655d392994817fd25219e1a3ceb334c761e98762`;
- Compose smoke run: `77def7158ee4`;
- `NAS_connections=0`.

The public Compose path passed with a synthetic 4,194,321-byte file, pause and
resume at 1,048,576 bytes, matching independent SHA-256 values, preserved
mtime, existing-target `409`, and a receipt surviving restart. Test resources
were cleaned up.

This is a clean local Docker rehearsal, not a Synology installation or a
physical-NAS performance result.
