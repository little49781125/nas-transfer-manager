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
	if _, err := e.removePath(stageDir + "/keep.txt"); !errors.Is(err, errPath) {
		t.Fatalf("nested stage deletion was accepted: %v", err)
	}
	if _, err := e.renamePath("keep.txt", stageDir); !errors.Is(err, errPath) {
		t.Fatalf("rename into stage was accepted: %v", err)
	}
}

func TestFileOpsTrashListingNeverDeletesExpiredItems(t *testing.T) {
	e, root := fileOpsExport(t)
	if err := os.Mkdir(filepath.Join(root, "old-dir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "old-dir", "nested.txt"), []byte("keep"), 0600); err != nil {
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
	raw, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meta, raw, 0600); err != nil {
		t.Fatal(err)
	}
	rows, err := e.listTrash()
	if err != nil || len(rows) != 1 {
		t.Fatalf("listing: %v, %v", rows, err)
	}
	if _, err := e.restorePath(removed.TrashID); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(root, "old-dir", "nested.txt")); err != nil || string(raw) != "keep" {
		t.Fatal("content changed", err)
	}
}

func TestFileOpsCleanupExpiredTrashRemovesOnlyVerifiedItems(t *testing.T) {
	e, root := fileOpsExport(t)
	if err := os.WriteFile(filepath.Join(root, "expired.txt"), []byte("discard"), 0600); err != nil {
		t.Fatal(err)
	}
	removed, err := e.removePath("expired.txt")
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
	raw, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meta, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := e.cleanupExpiredTrash(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, trashDir, removed.TrashID+".item")); !os.IsNotExist(err) {
		t.Fatalf("expired item remains: %v", err)
	}
	if _, err := os.Stat(meta); !os.IsNotExist(err) {
		t.Fatalf("expired metadata remains: %v", err)
	}
}

func TestFileOpsCleanupExpiredTrashPreservesMalformedRecord(t *testing.T) {
	e, root := fileOpsExport(t)
	if err := os.Mkdir(filepath.Join(root, trashDir), 0700); err != nil {
		t.Fatal(err)
	}
	const id = "0123456789abcdef0123456789abcdef"
	meta := filepath.Join(root, trashDir, id+".json")
	if err := os.WriteFile(meta, []byte(`{"id":"`+id+`","deleted_at":"not-a-time"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := e.cleanupExpiredTrash(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(meta); err != nil {
		t.Fatalf("malformed record was removed: %v", err)
	}
}

func TestAutomaticPurgeRechecksRetention(t *testing.T) {
	e, root := fileOpsExport(t)
	if err := os.WriteFile(filepath.Join(root, "recent.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	removed, err := e.removePath("recent.txt")
	if err != nil {
		t.Fatal(err)
	}
	e.mutationMu.Lock()
	_, err = e.purgeTrashLocked(removed.TrashID, time.Now().UTC().Add(-trashRetention))
	e.mutationMu.Unlock()
	if !errors.Is(err, errPath) {
		t.Fatalf("recent item accepted for automatic purge: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, trashDir, removed.TrashID+".item")); err != nil {
		t.Fatal("recent item was removed", err)
	}
}

func TestFileOpsPurgeTrashRemovesOnlyVerifiedItem(t *testing.T) {
	e, root := fileOpsExport(t)
	if err := os.WriteFile(filepath.Join(root, "gone.txt"), []byte("discard"), 0600); err != nil {
		t.Fatal(err)
	}
	removed, err := e.removePath("gone.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.purgeTrash(removed.TrashID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, trashDir, removed.TrashID+".item")); !os.IsNotExist(err) {
		t.Fatalf("trash item remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, trashDir, removed.TrashID+".json")); !os.IsNotExist(err) {
		t.Fatalf("trash metadata remains: %v", err)
	}
}

func TestFileOpsPurgeTrashRejectsTamperedIdentity(t *testing.T) {
	e, root := fileOpsExport(t)
	if err := os.WriteFile(filepath.Join(root, "keep.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	removed, err := e.removePath("keep.txt")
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
	record.ObjectID = "tampered"
	raw, _ = json.Marshal(record)
	if err := os.WriteFile(meta, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.purgeTrash(removed.TrashID); !errors.Is(err, errPath) {
		t.Fatalf("purge accepted tampered record: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, trashDir, removed.TrashID+".item")); err != nil {
		t.Fatal("tampered item was removed", err)
	}
}

func TestFileOpsTrashRejectsTamperedRecord(t *testing.T) {
	e, root := fileOpsExport(t)
	if err := os.WriteFile(filepath.Join(root, "old.txt"), []byte("keep"), 0600); err != nil {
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
	record.ObjectID = "wrong"
	raw, _ = json.Marshal(record)
	if err := os.WriteFile(meta, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.restorePath(removed.TrashID); !errors.Is(err, errPath) {
		t.Fatalf("accepted tampered record: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, trashDir, removed.TrashID+".item")); err != nil {
		t.Fatal("item lost", err)
	}
	if rows, err := e.listTrash(); err != nil || len(rows) != 0 {
		t.Fatalf("tampered listing: %v, %v", rows, err)
	}
}
