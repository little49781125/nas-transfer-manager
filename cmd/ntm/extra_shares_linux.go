package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// mountinfo escapes spaces, tabs, newlines and backslashes in path fields.
func decodeMountPath(value string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '\\' {
			out.WriteByte(value[i])
			continue
		}
		if i+3 >= len(value) {
			return "", errPath
		}
		n, err := strconv.ParseUint(value[i+1:i+4], 8, 8)
		if err != nil || n != ' ' && n != '\t' && n != '\n' && n != '\\' {
			return "", errPath
		}
		out.WriteByte(byte(n))
		i += 3
	}
	return out.String(), nil
}

func checkReadOnlyMountInfo(data, wantedPath, wantedID string) error {
	found := false
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 {
			return errPath
		}
		separator := -1
		for i := 6; i < len(fields); i++ {
			if fields[i] == "-" {
				separator = i
				break
			}
		}
		if separator < 6 || len(fields) < separator+4 {
			return errPath
		}
		mountPath, err := decodeMountPath(fields[4])
		if err != nil || !filepath.IsAbs(mountPath) {
			return errPath
		}
		if strings.HasPrefix(mountPath, wantedPath+"/") {
			return errors.New("extra share contains a nested mount")
		}
		if fields[0] != wantedID {
			continue
		}
		if found || mountPath != wantedPath || separator != 6 {
			return errors.New("extra share is not an isolated private mount")
		}
		readOnly := false
		for _, option := range strings.Split(fields[5], ",") {
			if option == "ro" {
				readOnly = true
			}
			if option == "rw" {
				return errors.New("extra share mount is writable")
			}
		}
		if !readOnly {
			return errors.New("extra share mount is not read-only")
		}
		found = true
	}
	if !found {
		return errors.New("extra share is not a distinct mount")
	}
	return nil
}

func verifyReadOnlyMount(name string) error {
	if os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() || os.Geteuid() == 0 || os.Getegid() == 0 {
		return errors.New("extra shares require a non-administrator service identity")
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var capabilities [2]unix.CapUserData
	if err := unix.Capget(&header, &capabilities[0]); err != nil ||
		capabilities[0].Effective != 0 || capabilities[1].Effective != 0 ||
		capabilities[0].Permitted != 0 || capabilities[1].Permitted != 0 ||
		capabilities[0].Inheritable != 0 || capabilities[1].Inheritable != 0 {
		return errors.New("extra shares require all process capabilities to be removed")
	}
	noNewPrivileges, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0)
	if err != nil || noNewPrivileges != 1 {
		return errors.New("extra shares require no-new-privileges")
	}
	if _, err := realDirectory(name); err != nil {
		return err
	}
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(file.Fd()), &stat); err != nil || stat.Flags&unix.ST_RDONLY == 0 {
		return errors.New("extra share must be a read-only mount")
	}
	id, err := mountID(int(file.Fd()))
	if err != nil {
		return err
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil || len(data) > 4<<20 {
		return errors.New("cannot verify mount isolation")
	}
	return checkReadOnlyMountInfo(string(data), name, id)
}
