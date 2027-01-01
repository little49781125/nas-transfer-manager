package main

import (
	"fmt"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

func mountID(fd int) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			return strings.TrimSpace(value), nil
		}
	}
	return "", errPath
}

func sameMount(fd int, expected string) bool {
	got, err := mountID(fd)
	return err == nil && got != "" && got == expected
}

func (e *export) openRaw(path string, dir bool) (*os.File, error) {
	mount, err := mountID(int(e.dir.Fd()))
	if err != nil {
		return nil, err
	}
	parent, err := unix.Openat(int(e.dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if path == "." && dir {
		return os.NewFile(uintptr(parent), path), nil
	}
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if !dir && i == len(parts)-1 {
			f, err := openRegular(parent, part, mount)
			unix.Close(parent)
			return f, err
		}
		next, err := unix.Openat(parent, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(parent)
		if err != nil {
			return nil, err
		}
		if !sameMount(next, mount) {
			unix.Close(next)
			return nil, errPath
		}
		if len(e.blocked) != 0 {
			var meta unix.Stat_t
			if unix.Fstat(next, &meta) != nil || e.blocked[fmt.Sprintf("%d/%d", meta.Dev, meta.Ino)] {
				unix.Close(next)
				return nil, errPath
			}
		}
		parent = next
	}
	return os.NewFile(uintptr(parent), path), nil
}

func openRegular(parent int, name, mount string) (*os.File, error) {
	handle, err := unix.Openat(parent, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(handle)
	var meta unix.Stat_t
	if unix.Fstat(handle, &meta) != nil || meta.Mode&unix.S_IFMT != unix.S_IFREG || meta.Nlink != 1 || !sameMount(handle, mount) {
		return nil, errPath
	}
	file, err := os.Open(fmt.Sprintf("/proc/self/fd/%d", handle))
	if err != nil {
		return nil, err
	}
	var actual unix.Stat_t
	if unix.Fstat(int(file.Fd()), &actual) != nil || !sameMount(int(file.Fd()), mount) ||
		actual.Ino != meta.Ino || actual.Dev != meta.Dev || actual.Nlink != 1 {
		file.Close()
		return nil, errPath
	}
	return file, nil
}

func privateWriterDir(file *os.File) bool {
	var info unix.Stat_t
	return unix.Fstat(int(file.Fd()), &info) == nil && info.Uid == uint32(os.Geteuid()) && info.Mode&0022 == 0
}

func privateMode(info os.FileInfo) bool { return info.Mode().Perm()&0077 == 0 }
func syncDirectory(file *os.File) error { return file.Sync() }

func fileVersion(file *os.File) (string, int64, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &st); err != nil {
		return "", 0, err
	}
	if st.Nlink != 1 {
		return "", 0, errSourceChanged
	}
	return fmt.Sprintf("%d/%d/%d/%d/%d/%d/%d", st.Dev, st.Ino, st.Size, st.Mtim.Sec, st.Mtim.Nsec, st.Ctim.Sec, st.Ctim.Nsec), st.Size, nil
}

func linkCount(file *os.File) (uint64, error) {
	var st unix.Stat_t
	err := unix.Fstat(int(file.Fd()), &st)
	return uint64(st.Nlink), err
}

func (e *export) openStageFile(dir *os.File, id string, create bool) (*os.File, error) {
	flags := unix.O_RDWR | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	if create {
		flags |= unix.O_CREAT
	}
	fd, err := unix.Openat(int(dir.Fd()), id+".bin",
		flags, 0600)
	if err != nil {
		return nil, err
	}
	var info unix.Stat_t
	mount, err := mountID(int(dir.Fd()))
	if err != nil || !sameMount(fd, mount) || unix.Fstat(fd, &info) != nil ||
		info.Mode&unix.S_IFMT != unix.S_IFREG || info.Uid != uint32(os.Geteuid()) ||
		info.Nlink < 1 || info.Nlink > 2 {
		unix.Close(fd)
		return nil, errPath
	}
	file := os.NewFile(uintptr(fd), stageName(id))
	if !e.privateStageFile(file) {
		file.Close()
		return nil, errPath
	}
	return file, nil
}

func (e *export) linkStage(destination *os.File, stage *os.File, _ string, name string) error {
	if !e.privateWriterDirectory(destination) {
		return errPath
	}
	err := unix.Linkat(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", stage.Fd()),
		int(destination.Fd()), path.Base(name), unix.AT_SYMLINK_FOLLOW)
	if os.IsExist(err) {
		return errConflict
	}
	return err
}

func (e *export) finalMatches(stage *os.File, name string) (bool, bool, error) {
	parent, err := e.open(path.Dir(name), true)
	if err != nil {
		return false, false, err
	}
	defer parent.Close()
	var final, staged unix.Stat_t
	err = unix.Fstatat(int(parent.Fd()), path.Base(name), &final, unix.AT_SYMLINK_NOFOLLOW)
	if os.IsNotExist(err) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if err := unix.Fstat(int(stage.Fd()), &staged); err != nil {
		return false, false, err
	}
	return true, final.Mode&unix.S_IFMT == unix.S_IFREG && final.Ino == staged.Ino && final.Dev == staged.Dev, nil
}

func (e *export) unlinkStage(dir, stage *os.File, id string) error {
	var current, held unix.Stat_t
	if unix.Fstat(int(stage.Fd()), &held) != nil ||
		unix.Fstatat(int(dir.Fd()), id+".bin", &current, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		current.Dev != held.Dev || current.Ino != held.Ino || current.Mode&unix.S_IFMT != unix.S_IFREG ||
		held.Nlink != 2 {
		return errConflict
	}
	return unix.Unlinkat(int(dir.Fd()), id+".bin", 0)
}

func directoryIdentity(file *os.File) (string, error) {
	var info unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &info); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d/%d", info.Dev, info.Ino), nil
}

func directoryVersion(file *os.File) (string, error) {
	var st unix.Stat_t
	if unix.Fstat(int(file.Fd()), &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return "", errPath
	}
	return shaHex([]byte(fmt.Sprintf("%d/%d/%d/%d/%d/%d", st.Dev, st.Ino, st.Mtim.Sec, st.Mtim.Nsec, st.Ctim.Sec, st.Ctim.Nsec))), nil
}

func (e *export) mkdirChild(parent *os.File, name string) error {
	return unix.Mkdirat(int(parent.Fd()), path.Base(name), 0700)
}

// renameNoReplace is the kernel-enforced no-overwrite primitive used by
// user-visible rename, trash move and restore. The caller has already checked
// the objects through the export root; RENAME_NOREPLACE closes the final
// check-versus-use window for the destination name.
func renameNoReplace(root *os.Root, oldName, newName string) error {
	oldParent, err := root.Open(path.Dir(oldName))
	if err != nil {
		return err
	}
	defer oldParent.Close()
	newParent, err := root.Open(path.Dir(newName))
	if err != nil {
		return err
	}
	defer newParent.Close()
	return unix.Renameat2(int(oldParent.Fd()), path.Base(oldName), int(newParent.Fd()), path.Base(newName), unix.RENAME_NOREPLACE)
}

func lockState(name string) (*os.File, error) {
	fd, err := unix.Open(name, unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_CREAT|unix.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func lockExistingState(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
