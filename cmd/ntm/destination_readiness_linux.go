package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func directoryWriteAccess(file *os.File) error {
	// flags=0 uses the actual faccessat syscall on Linux4.4. In particular,
	// do not use old-kernel AT_EACCESS emulation which may inspect POSIX bits
	// without consulting the filesystem ACL. Our real/effective IDs must match.
	if file == nil || os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return os.ErrPermission
	}
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(file.Fd()), &stat); err != nil {
		return err
	}
	if stat.Flags&unix.ST_RDONLY != 0 {
		return errReadOnlyDirectory
	}
	return unix.Faccessat(int(file.Fd()), ".", unix.W_OK|unix.X_OK, 0)
}
