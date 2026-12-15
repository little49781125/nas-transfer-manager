package main

import (
	"errors"
	"fmt"
	"os"
	"time"
)

// Older saved jobs have no modification time. Their content and source identity
// must still match before the next source metadata response can fill it in.
func matchesResumeMeta(saved, current fileMeta) bool {
	return saved.Size == current.Size && saved.Version == current.Version && saved.SHA256 == current.SHA256 &&
		(saved.Modified.IsZero() || saved.Modified.Equal(current.Modified))
}

func verifyModificationTime(file *os.File, expected time.Time) error {
	if expected.IsZero() { // Legacy completion recovery does not claim timestamp preservation.
		return nil
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.ModTime().Equal(expected) {
		return errors.New("destination modification time does not match the source; preserve partial results")
	}
	return nil
}

// Only the still-private staged inode may be changed. Callers never repair an
// already published destination's timestamps automatically.
func preserveModificationTime(file *os.File, expected time.Time) error {
	if expected.IsZero() {
		return errors.New("source modification time is missing")
	}
	if err := setFileModificationTime(file, expected); err != nil {
		return fmt.Errorf("cannot preserve source modification time: %w", err)
	}
	if err := file.Sync(); err != nil {
		return err
	}
	return verifyModificationTime(file, expected)
}
