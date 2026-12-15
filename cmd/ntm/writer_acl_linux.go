package main

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
	"nas-transfer-manager/internal/synoacl"
)

type synologyTrialWriter struct {
	policy     synoacl.Policy
	rootDevice uint64
	rootInode  uint64
	read       func(*os.File) (synoacl.ACL, error)
}

func newSynologyTrialWriter(root *os.File, operatorUsers, operatorGroups []uint32) (writerACLPolicy, error) {
	// This is the numeric trial identity, not a DSM login. Never infer trust
	// from whoever happens to have an allow ACE on the destination directory.
	if os.Geteuid() != 61042 || os.Getegid() != 61042 {
		return nil, errPath
	}
	groups, err := os.Getgroups()
	if err != nil {
		return nil, err
	}
	ids := []uint32{61042}
	hasWriter := false
	for _, id := range groups {
		if id != 61042 && id != 65536 {
			return nil, errPath
		}
		if id == 65536 {
			hasWriter = true
			ids = append(ids, 65536)
		}
	}
	if !hasWriter {
		return nil, errPath
	}
	p, err := synoacl.NewPolicy(61042, ids, operatorUsers, operatorGroups)
	if err != nil {
		return nil, err
	}
	var info unix.Stat_t
	if unix.Fstat(int(root.Fd()), &info) != nil {
		return nil, errPath
	}
	writer := &synologyTrialWriter{policy: p, rootDevice: uint64(info.Dev), rootInode: info.Ino, read: synoacl.ReadInherited}
	if err := writer.checkRoot(root); err != nil {
		return nil, err
	}
	return writer, nil
}

func (p *synologyTrialWriter) checkRoot(file *os.File) error {
	if file == nil {
		return errPath
	}
	var info unix.Stat_t
	if unix.Fstat(int(file.Fd()), &info) != nil || uint64(info.Dev) != p.rootDevice || info.Ino != p.rootInode {
		return errPath
	}
	return p.check(file, true)
}

func (p *synologyTrialWriter) check(file *os.File, directory bool) error {
	if file == nil || p.read == nil {
		return errPath
	}
	var before, after unix.Stat_t
	if unix.Fstat(int(file.Fd()), &before) != nil || uint64(before.Dev) != p.rootDevice || before.Uid != 61042 || before.Gid != 61042 || before.Mode&07000 != 0 ||
		(directory && before.Mode&unix.S_IFMT != unix.S_IFDIR) || (!directory && before.Mode&unix.S_IFMT != unix.S_IFREG) {
		return errPath
	}
	a, err := p.read(file)
	if err != nil {
		return err
	}
	if err := p.policy.Check(a, before.Uid, directory); err != nil {
		return err
	}
	b, err := p.read(file)
	if err != nil {
		return err
	}
	if unix.Fstat(int(file.Fd()), &after) != nil || before.Dev != after.Dev || before.Ino != after.Ino ||
		before.Mode != after.Mode || before.Uid != after.Uid || before.Gid != after.Gid || before.Ctim != after.Ctim ||
		a.Fingerprint() != b.Fingerprint() {
		return errors.New("destination ACL or ownership changed during validation")
	}
	return nil
}
