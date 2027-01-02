# Local clean-install verification — 84da7f9

Run: `2019904641f9`  
Image: `sha256:7064b0c1409e4cb9a5e53c2cebf243aee136dbb38191ec490345be96371e1f4a`  
Environment: disposable Docker Compose Linux node on the development PC. `NAS_connections=0`.

The repository Compose installation passed with a synthetic 4,194,321-byte file:

- pause at and resume from 1,048,576 bytes;
- sender and receiver SHA-256 matched;
- modification time was preserved;
- existing target returned `409` without overwrite;
- completed receipt survived restart;
- all test resources were cleaned up.

This verifies the local package path only. It is not a DSM installation or an ACL/physical-NAS test.
