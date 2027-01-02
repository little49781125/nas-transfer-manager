package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"nas-transfer-manager/internal/synoacl"
)

const trialACLBlob = "010000000a000000cf37000006000000650000000100000006000000cf3700000600000002040000010000000a000000cf370000060000000000010001000000"

func trialWriterFixture(t *testing.T) (string, *os.File, *synologyTrialWriter) {
	t.Helper()
	if os.Geteuid() != 61042 || os.Getegid() != 61042 {
		t.Skip("requires disposable Linux numeric trial identity")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	fd, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fd.Close() })
	var meta unix.Stat_t
	if err := unix.Fstat(int(fd.Fd()), &meta); err != nil {
		t.Fatal(err)
	}
	policy, err := synoacl.NewPolicy(61042, []uint32{61042, 65536}, []uint32{1026}, []uint32{101, 65536})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := hex.DecodeString(trialACLBlob)
	acl, err := synoacl.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	writer := &synologyTrialWriter{policy: policy, rootDevice: uint64(meta.Dev), rootInode: meta.Ino,
		read: func(*os.File) (synoacl.ACL, error) { return acl, nil }}
	return root, fd, writer
}

func TestSynologyWriterHeldFDIdentityAndReadErrors(t *testing.T) {
	root, fd, p := trialWriterFixture(t)
	if err := p.checkRoot(fd); err != nil {
		t.Fatal(err)
	}
	other, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if p.checkRoot(other) == nil {
		t.Fatal("different root inode accepted")
	}
	if err := os.Chmod(root, 0777); err != nil {
		t.Fatal(err)
	}
	if privateWriterDir(fd) {
		t.Fatal("default POSIX protection weakened")
	}
	if err := p.checkRoot(fd); err != nil {
		t.Fatal("explicit complete ACL policy rejected", err)
	}
	read := p.read
	p.read = func(*os.File) (synoacl.ACL, error) { return synoacl.ACL{}, unix.EACCES }
	if err := p.checkRoot(fd); !errors.Is(err, unix.EACCES) {
		t.Fatal("failed ACL read converted to permission", err)
	}
	p.read = read
	if _, err := synoacl.ReadInherited(fd); err == nil {
		t.Fatal("local Linux fixture unexpectedly has Synology kernel ACL")
	}
}

func TestSynologyWriterRejectsACLAndMetadataRaces(t *testing.T) {
	root, fd, p := trialWriterFixture(t)
	original := p.read
	calls := 0
	p.read = func(f *os.File) (synoacl.ACL, error) {
		calls++
		if calls == 2 {
			if err := os.Chmod(root, 0755); err != nil {
				t.Fatal(err)
			}
		}
		return original(f)
	}
	if p.checkRoot(fd) == nil {
		t.Fatal("permission metadata race accepted")
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	calls = 0
	p.read = func(f *os.File) (synoacl.ACL, error) {
		calls++
		data, _ := hex.DecodeString(trialACLBlob)
		if calls == 2 {
			data[8] ^= 1
		}
		return synoacl.Parse(data)
	}
	if p.checkRoot(fd) == nil {
		t.Fatal("ACL field race accepted")
	}
	p.read = func(f *os.File) (synoacl.ACL, error) {
		data, _ := hex.DecodeString(trialACLBlob)
		data[16] = 100
		return synoacl.Parse(data)
	}
	if p.checkRoot(fd) == nil {
		t.Fatal("untrusted users group accepted")
	}
}

func TestSynologyWriterStorageCommitAndExistingTargetProtection(t *testing.T) {
	root, _, p := trialWriterFixture(t)
	if err := os.Chmod(root, 0777); err != nil {
		t.Fatal(err)
	}
	e, err := newExport(exportConfig{ID: trialCopyID, Path: root, Writable: true, writerACL: p})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	id := strings.Repeat("a", 64)
	staged, dir, err := e.openStage(id)
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Close()
	defer dir.Close()
	data := bytes.Repeat([]byte("synthetic ACL transfer"), 5000)
	if _, err := staged.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := staged.Sync(); err != nil {
		t.Fatal(err)
	}
	parent, _, err := e.targetDirectory(".", "")
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	if err := e.linkStage(parent, staged, id, "copied.bin"); err != nil {
		t.Fatal(err)
	}
	if err := e.linkStage(parent, staged, id, "copied.bin"); !errors.Is(err, errConflict) {
		t.Fatal("existing target was not protected", err)
	}
	if err := e.removeStageAlias(id, "copied.bin"); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(filepath.Join(root, "copied.bin"))
	if err != nil || !bytes.Equal(actual, data) {
		t.Fatal("published bytes differ", err)
	}
	readback, err := e.readFile("copied.bin")
	if err != nil {
		t.Fatal(err)
	}
	readback.Close()
	if _, err := os.Stat(filepath.Join(root, stageName(id))); !os.IsNotExist(err) {
		t.Fatal("staging link not removed", err)
	}
}

func TestSynologyWriterCannotBeSelectedByConfigOrAnotherExport(t *testing.T) {
	root, _, p := trialWriterFixture(t)
	for _, id := range []string{"received", "fixtures"} {
		if e, err := newExport(exportConfig{ID: id, Path: root, Writable: true, writerACL: p}); err == nil {
			e.close()
			t.Fatal("ACL pilot policy leaked to another export")
		}
	}
	value := exportConfig{ID: trialCopyID, Path: root, Writable: true, writerACL: p}
	raw, err := json.Marshal(value)
	if err != nil || strings.Contains(string(raw), "writerACL") {
		t.Fatal("private policy serialized", err)
	}
	for _, key := range []string{"writerACL", "writer_acl"} {
		if err := parseJSON(strings.NewReader(`{"id":"trial-copy","path":"/tmp","writable":true,"`+key+`":{}}`), new(exportConfig)); err == nil {
			t.Fatal("HTTP/JSON could select a privileged writer policy")
		}
	}
}
