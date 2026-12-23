package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fileOpsExport(t *testing.T) (*export, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	e, err := newExport(exportConfig{ID: "received", Path: root, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.close)
	return e, root
}

func TestFileOpsRenameNoReplaceAndRemove(t *testing.T) {
	e, root := fileOpsExport(t)
	if err := os.WriteFile(filepath.Join(root, "old.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "taken.txt"), []byte("destination"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.renamePath("old.txt", "taken.txt"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("rename replaced an existing name: %v", err)
	}
	if _, err := e.renamePath("old.txt", "new.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "old.txt")); !os.IsNotExist(err) {
		t.Fatal("old name remains", err)
	}
	if content, err := os.ReadFile(filepath.Join(root, "new.txt")); err != nil || string(content) != "keep" {
		t.Fatal("renamed content changed", err)
	}
	removed, err := e.removePath("new.txt")
	if err != nil || removed.TrashID == "" {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "new.txt")); !os.IsNotExist(err) {
		t.Fatal("removed file remains", err)
	}
	if content, err := os.ReadFile(filepath.Join(root, "taken.txt")); err != nil || string(content) != "destination" {
		t.Fatal("existing destination changed", err)
	}
	if _, err := e.restorePath(removed.TrashID); err != nil {
		t.Fatal("restore failed", err)
	}
	if content, err := os.ReadFile(filepath.Join(root, "new.txt")); err != nil || string(content) != "keep" {
		t.Fatal("restored content changed", err)
	}
}

func TestFileOpsRejectSymlinkAndStage(t *testing.T) {
	e, root := fileOpsExport(t)
	if err := os.WriteFile(filepath.Join(root, "keep.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "keep.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := e.removePath("link.txt"); !errors.Is(err, errPath) {
		t.Fatalf("symlink deletion was accepted: %v", err)
	}
	if _, err := e.renamePath("link.txt", "other.txt"); !errors.Is(err, errPath) {
		t.Fatalf("symlink rename was accepted: %v", err)
	}
	if _, err := e.renamePath(stageDir, "other"); !errors.Is(err, errPath) {
		t.Fatalf("stage rename was accepted: %v", err)
	}
}

func TestFileOpsTrashExpiry(t *testing.T) {
	e, root := fileOpsExport(t)
	if err := os.WriteFile(filepath.Join(root, "old.txt"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	removed, err := e.removePath("old.txt")
	if err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(root, trashDir, removed.TrashID+".json")
	raw, err := os.ReadFile(meta)
	if err != nil {
		t.Fatal(err)
	}
	var record trashRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record.DeletedAt = time.Now().UTC().Add(-trashRetention - time.Hour)
	raw, _ = json.Marshal(record)
	if err := os.WriteFile(meta, raw, 0600); err != nil {
		t.Fatal(err)
	}
	rows, err := e.listTrash()
	if err != nil || len(rows) != 0 {
		t.Fatalf("expired trash remains: rows=%d err=%v", len(rows), err)
	}
	if _, err := os.Stat(filepath.Join(root, trashDir, removed.TrashID+".item")); !os.IsNotExist(err) {
		t.Fatal("expired trash item remains")
	}
}

func TestFileOpsTrashExpiryDirectory(t *testing.T) {
	e, root := fileOpsExport(t)
	if err := os.Mkdir(filepath.Join(root, "old-dir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "old-dir", "nested.txt"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	removed, err := e.removePath("old-dir")
	if err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(root, trashDir, removed.TrashID+".json")
	raw, err := os.ReadFile(meta)
	if err != nil {
		t.Fatal(err)
	}
	var record trashRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record.DeletedAt = time.Now().UTC().Add(-trashRetention - time.Hour)
	raw, _ = json.Marshal(record)
	if err := os.WriteFile(meta, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if rows, err := e.listTrash(); err != nil || len(rows) != 0 {
		t.Fatalf("expired directory trash remains: rows=%d err=%v", len(rows), err)
	}
	if _, err := os.Stat(filepath.Join(root, trashDir, removed.TrashID+".item")); !os.IsNotExist(err) {
		t.Fatal("expired directory trash remains")
	}
}

