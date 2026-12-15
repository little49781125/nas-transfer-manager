package main

import (
	"os"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func setFileModificationTime(file *os.File, modified time.Time) error {
	// Linux's futimens ABI is utimensat(fd, NULL, times, 0), available before
	// Linux 4.4. AT_EMPTY_PATH for utimensat requires 5.8 and is not used here.
	times := [2]unix.Timespec{{Nsec: unix.UTIME_OMIT}, {Sec: modified.Unix(), Nsec: int64(modified.Nanosecond())}}
	_, _, errno := unix.Syscall6(unix.SYS_UTIMENSAT, file.Fd(), 0, uintptr(unsafe.Pointer(&times[0])), 0, 0, 0)
	runtime.KeepAlive(file)
	if errno != 0 {
		return errno
	}
	return nil
}
