package main

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// Reserve only the next window in the private stage. KEEP_SIZE ensures that
// even an abrupt shutdown cannot turn unwritten space into apparent progress.
func reserveStageWindow(stage *os.File, offset, length int64) error {
	err := unix.Fallocate(int(stage.Fd()), unix.FALLOC_FL_KEEP_SIZE, offset, length)
	if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOSYS) {
		return nil
	}
	return err
}
