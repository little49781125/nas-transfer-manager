package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type backupCleanupInterferenceWriter struct{ parent string }

func (writer backupCleanupInterferenceWriter) Write(data []byte) (int, error) {
	entries, err := os.ReadDir(writer.parent)
	if err != nil || len(entries) != 1 {
		return 0, errors.New("synthetic temporary directory missing")
	}
	if err := os.WriteFile(filepath.Join(writer.parent, entries[0].Name(), "unexpected"), []byte("synthetic retained object"), 0600); err != nil {
		return 0, err
	}
	return len(data), nil
}

func TestManagedBackupStreamCleanupFailureIsNotSuccessOrRecursiveRemoval(t *testing.T) {
	root, _ := offlineManagedFixture(t)
	temporary := t.TempDir()
	_, err := backupManagedStream(root, temporary, 1<<20, backupCleanupInterferenceWriter{temporary})
	if err == nil {
		t.Fatal("cleanup failure reported success")
	}
	entries, readErr := os.ReadDir(temporary)
	if readErr != nil || len(entries) != 1 {
		t.Fatal("unknown directory removed", readErr)
	}
	retained := filepath.Join(temporary, entries[0].Name(), "unexpected")
	if _, readErr := os.Stat(retained); readErr != nil {
		t.Fatal("unknown entry removed", readErr)
	}
}

func TestManagedBackupStreamIsArchiveOnlyAndPreservesSource(t *testing.T) {
	root, _ := offlineManagedFixture(t)
	e, err := newExport(exportConfig{ID: "source", Path: root})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	before, err := backupInventory(e, root, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	temporary := t.TempDir()
	var output bytes.Buffer
	result, err := backupManagedStream(root, temporary, 1<<20, &output)
	if err != nil {
		t.Fatal(err)
	}
	if shaHex(output.Bytes()) != result.ArchiveSHA256 {
		t.Fatal("stdout is not the exact archive")
	}
	archive := filepath.Join(t.TempDir(), "received.tar")
	if err := os.WriteFile(archive, output.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyBackup(archive, result.ArchiveSHA256, 1<<20); err != nil {
		t.Fatal(err)
	}
	after, err := backupInventory(e, root, 1<<20)
	if err != nil || !sameBackupInventory(before, after) {
		t.Fatal("source changed", err)
	}
	entries, err := os.ReadDir(temporary)
	if err != nil || len(entries) != 0 {
		t.Fatal("temporary archive remains", err)
	}
}

type interruptedBackupWriter struct{}

func (interruptedBackupWriter) Write([]byte) (int, error) {
	return 0, errors.New("synthetic interrupted stream")
}

func TestManagedBackupStreamRejectsInterruptionAndRunningSource(t *testing.T) {
	root, cfg := offlineManagedFixture(t)
	temporary := t.TempDir()
	if _, err := backupManagedStream(root, temporary, 1<<20, interruptedBackupWriter{}); err == nil {
		t.Fatal("interrupted output accepted")
	}
	entries, err := os.ReadDir(temporary)
	if err != nil || len(entries) != 0 {
		t.Fatal("failed stream temporary objects remain", err)
	}
	node, err := openNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer node.close()
	var output bytes.Buffer
	if _, err := backupManagedStream(root, temporary, 1<<20, &output); err == nil || output.Len() != 0 {
		t.Fatal("running source emitted backup")
	}
}

func TestManagedBackupStreamRejectsSourceTemporaryDirectoryBeforeWrites(t *testing.T) {
	root, _ := offlineManagedFixture(t)
	var output bytes.Buffer
	if _, err := backupManagedStream(root, root, 1<<20, &output); err == nil || output.Len() != 0 {
		t.Fatal("source temporary space accepted")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if len(entry.Name()) >= len("ntm-backup-stream-") && entry.Name()[:len("ntm-backup-stream-")] == "ntm-backup-stream-" {
			t.Fatal("temporary directory created in source")
		}
	}
}
