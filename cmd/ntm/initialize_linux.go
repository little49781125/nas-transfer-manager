package main

import (
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// Every traversed ancestor must exclude namespace changes by untrusted UIDs.
// Root and this service UID are trusted; sticky directories protect their children.
func validateInitializationAncestors(path string) error {
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { unix.Close(fd) }()
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i := 0; i <= len(parts); i++ {
		var info unix.Stat_t
		if unix.Fstat(fd, &info) != nil || (info.Uid != 0 && info.Uid != uint32(os.Geteuid())) || (info.Mode&0022 != 0 && info.Mode&unix.S_ISVTX == 0) {
			return errors.New("initialization ancestors permit namespace changes by other users")
		}
		if i == len(parts) || parts[i] == "" {
			break
		}
		next, err := unix.Openat(fd, parts[i], unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		unix.Close(fd)
		fd = next
	}
	return nil
}

func protectNewInitializationDirectory(_ string, file *os.File) error {
	info, err := file.Stat()
	if err != nil || !privateWriterDir(file) || !privateMode(info) {
		return errors.New("new node directory is not private")
	}
	return nil
}
