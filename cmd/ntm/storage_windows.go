package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// The native Windows runner is for loopback development using private fixtures.
func (e *export) openRaw(path string, dir bool) (*os.File, error) {
	var prefix string
	for _, part := range strings.Split(path, "/") {
		if prefix != "" {
			prefix += "/"
		}
		prefix += part
		info, err := e.root.Lstat(prefix)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, errPath
		}
		if len(e.blocked) != 0 && info.IsDir() {
			check, err := e.root.Open(prefix)
			if err != nil {
				return nil, err
			}
			allowed := e.allowedFile(check)
			check.Close()
			if !allowed {
				return nil, errPath
			}
		}
	}
	f, err := e.root.Open(path)
	if err != nil {
		return nil, err
	}
	var actual, root windows.ByHandleFileInformation
	info, err := f.Stat()
	if err != nil || windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &actual) != nil ||
		windows.GetFileInformationByHandle(windows.Handle(e.dir.Fd()), &root) != nil ||
		actual.VolumeSerialNumber != root.VolumeSerialNumber || actual.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		dir && !info.IsDir() || !dir && (!info.Mode().IsRegular() || actual.NumberOfLinks != 1) {
		f.Close()
		return nil, errPath
	}
	return f, nil
}

func privateWriterDir(_ *os.File) bool { return true }
func privateMode(_ os.FileInfo) bool   { return true }
func syncDirectory(_ *os.File) error   { return nil }

func fileVersion(file *os.File) (string, int64, error) {
	var actual windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &actual); err != nil {
		return "", 0, err
	}
	if actual.NumberOfLinks != 1 {
		return "", 0, errSourceChanged
	}
	size := int64(actual.FileSizeHigh)<<32 | int64(actual.FileSizeLow)
	return fmt.Sprintf("%d/%d/%d/%d/%d", actual.VolumeSerialNumber, actual.FileIndexHigh, actual.FileIndexLow,
		size, actual.LastWriteTime.Nanoseconds()), size, nil
}

func linkCount(file *os.File) (uint64, error) {
	var actual windows.ByHandleFileInformation
	err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &actual)
	return uint64(actual.NumberOfLinks), err
}

func directoryIdentity(file *os.File) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d/%d/%d", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
}

func directoryVersion(file *os.File) (string, error) {
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info) != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return "", errPath
	}
	return shaHex([]byte(fmt.Sprintf("%d/%d/%d/%d/%d", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow, info.CreationTime.Nanoseconds(), info.LastWriteTime.Nanoseconds()))), nil
}

func (e *export) mkdirChild(_ *os.File, name string) error {
	return e.root.Mkdir(name, 0700)
}

func (e *export) renameNoReplace(_ *os.File, _, _ string, oldPath, newPath string) error {
	return e.moveNoReplace(nil, nil, "", "", oldPath, newPath)
}

func (e *export) moveNoReplace(_, _ *os.File, _, _ string, oldPath, newPath string) error {
	// MoveFile refuses an existing destination. The native Windows runner is
	// intended for private local fixtures; Linux uses directory-relative renameat2.
	from, err := windows.UTF16PtrFromString(filepath.Join(e.cfg.Path, filepath.FromSlash(oldPath)))
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(filepath.Join(e.cfg.Path, filepath.FromSlash(newPath)))
	if err != nil {
		return err
	}
	return windows.MoveFile(from, to)
}
func (e *export) openStageFile(_ *os.File, id string, create bool) (*os.File, error) {
	name := stageName(id)
	if info, err := e.root.Lstat(name); err == nil && !info.Mode().IsRegular() || err != nil && !os.IsNotExist(err) {
		return nil, errPath
	}
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	file, err := e.root.OpenFile(name, flags, 0600)
	if err != nil {
		return nil, err
	}
	links, err := linkCount(file)
	if err != nil || links < 1 || links > 2 {
		file.Close()
		return nil, errPath
	}
	return file, nil
}

func (e *export) linkStage(_ *os.File, _ *os.File, id, name string) error {
	err := e.root.Link(stageName(id), name)
	if os.IsExist(err) {
		return errConflict
	}
	return err
}

func (e *export) finalMatches(stage *os.File, name string) (bool, bool, error) {
	staged, err := stage.Stat()
	if err != nil {
		return false, false, err
	}
	final, err := e.root.Lstat(name)
	if os.IsNotExist(err) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return true, final.Mode().IsRegular() && os.SameFile(final, staged), nil
}

func (e *export) unlinkStage(_ *os.File, stage *os.File, id string) error {
	held, err := stage.Stat()
	if err != nil {
		return err
	}
	current, err := e.root.Lstat(stageName(id))
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(held, current) {
		return errConflict
	}
	if err := stage.Close(); err != nil {
		return err
	}
	return e.root.Remove(stageName(id))
}

func lockState(name string) (*os.File, error) {
	file, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &windows.Overlapped{}); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func lockExistingState(file *os.File) error {
	return windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &windows.Overlapped{})
}
