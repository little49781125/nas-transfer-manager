package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPathsAndDestinationCollision(t *testing.T) {
	for _, path := range []string{"../secret", "/etc/passwd", "dir/../../secret", ".ntm-stage/a", "a\\b", "a:b"} {
		if validPath(path) {
			t.Fatalf("unsafe path accepted: %q", path)
		}
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	export, err := newExport(exportConfig{ID: "test", Path: root, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer export.close()
	id := shaHex([]byte("local-test"))
	stage, dir, err := export.openStage(id)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	defer dir.Close()
	if _, err := stage.WriteString("new file"); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(root, "existing.txt")
	if err := os.WriteFile(final, []byte("preserve this"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := export.linkStage(export.dir, stage, id, "existing.txt"); err == nil {
		t.Fatal("overwrote existing destination")
	}
	content, err := os.ReadFile(final)
	if err != nil || string(content) != "preserve this" {
		t.Fatal("existing destination was damaged")
	}
	if err := export.linkStage(export.dir, stage, id, "new.txt"); err != nil {
		t.Fatal(err)
	}
	if same, err := export.targetExists(stage, "new.txt"); !same || err != nil {
		t.Fatal("publication recovery did not identify its own final inode", err)
	}
}

func TestPublishedFileRecoveryDoesNotNeedSource(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	target, err := newExport(exportConfig{ID: "received", Path: root, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer target.close()
	id := shaHex([]byte("recovery"))
	state := t.TempDir()
	if err := os.Mkdir(filepath.Join(state, id), 0700); err != nil {
		t.Fatal(err)
	}
	item := job{Spec: jobSpec{ID: id, Share: "received", Name: "final.bin",
		Source: sourceRef{Node: "missing", Share: "source", Path: "gone.bin"}},
		Meta: fileMeta{Size: 7, Version: strings.Repeat("a", 64), SHA256: shaHex([]byte("recover"))}}
	stage, dir, err := target.openStage(id)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := os.Create(filepath.Join(state, id, "chunks"))
	if err != nil {
		t.Fatal(err)
	}
	if err := persistChunk(stage, checkpoint, []byte("recover"), 0); err != nil {
		t.Fatal(err)
	}
	checkpoint.Close()
	if err := target.linkStage(target.dir, stage, id, "final.bin"); err != nil {
		t.Fatal(err)
	}
	dir.Close()
	stage.Close()
	store := &jobStore{dir: state, node: &node{exports: map[string]*export{"received": target}}}
	if err := store.copy(context.Background(), &item); err != nil {
		t.Fatal(err)
	}
	if item.Done != item.Meta.Size || item.ReceivedSHA256 != item.Meta.SHA256 {
		t.Fatal("published copy was not recovered")
	}
	// A metadata-aware published recovery verifies without repairing the final inode.
	stamp := time.Unix(1700000000, 123456700).UTC()
	final := filepath.Join(root, "final.bin")
	if err := os.Chtimes(final, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	item.Meta.Modified = stamp
	if err := store.copy(context.Background(), &item); err != nil {
		t.Fatal(err)
	}
	changed := stamp.Add(time.Second)
	if err := os.Chtimes(final, changed, changed); err != nil {
		t.Fatal(err)
	}
	if err := store.copy(context.Background(), &item); err == nil {
		t.Fatal("accepted changed published timestamp")
	}
	if item.ReceivedSHA256 != "" {
		t.Fatal("a failed published recovery reused an earlier checksum receipt")
	}
	actual, err := os.Stat(final)
	if err != nil || !actual.ModTime().Equal(changed) {
		t.Fatal("repaired published metadata without authorization", err)
	}
}

func TestNodeSessionsHaveDistinctCookieNames(t *testing.T) {
	hash, err := passwordHash([]byte("local fixture password"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := newAuth(hash, "demo-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := newAuth(hash, "demo-b")
	if err != nil {
		t.Fatal(err)
	}
	if a.sessionCookie("first", 10).Name == b.sessionCookie("second", 10).Name {
		t.Fatal("local nodes overwrite each other's session cookies")
	}
}

func TestDurableChunkCheckpointRejectsDamage(t *testing.T) {
	root := t.TempDir()
	stage, err := os.Create(filepath.Join(root, "stage"))
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	checkpoint, err := os.Create(filepath.Join(root, "chunks"))
	if err != nil {
		t.Fatal(err)
	}
	defer checkpoint.Close()
	data := make([]byte, chunkSize)
	data[123] = 71
	if err := persistChunk(stage, checkpoint, data, 0); err != nil {
		t.Fatal(err)
	}
	got, err := committedBytes(context.Background(), checkpoint, stage, 2*chunkSize)
	if err != nil || got != chunkSize {
		t.Fatal(got, err)
	}
	if _, err := stage.WriteAt([]byte("changed"), 17); err != nil {
		t.Fatal(err)
	}
	if _, err := committedBytes(context.Background(), checkpoint, stage, 2*chunkSize); err == nil {
		t.Fatal("resumed with a corrupted durable chunk")
	}
	if err := checkpoint.Truncate(31); err != nil {
		t.Fatal(err)
	}
	if _, err := committedBytes(context.Background(), checkpoint, stage, 2*chunkSize); err == nil {
		t.Fatal("accepted partial checkpoint record")
	}
}

func TestDurableChunkBatchCheckpointResumesAtBatchBoundary(t *testing.T) {
	root := t.TempDir()
	stage, err := os.Create(filepath.Join(root, "stage"))
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	checkpoint, err := os.Create(filepath.Join(root, "chunks"))
	if err != nil {
		t.Fatal(err)
	}
	defer checkpoint.Close()
	first := make([]byte, chunkSize)
	first[11] = 1
	second := make([]byte, chunkSize)
	second[22] = 2
	if err := persistChunks(stage, checkpoint, [][]byte{first, second}, 0); err != nil {
		t.Fatal(err)
	}
	got, err := committedBytes(context.Background(), checkpoint, stage, 3*chunkSize)
	if err != nil || got != 2*chunkSize {
		t.Fatalf("batch was not committed as two chunks: %d, %v", got, err)
	}
	if _, err := stage.Stat(); err != nil {
		t.Fatal(err)
	}
	// A later partial checkpoint is not accepted as a committed third chunk.
	if _, err := committedBytes(context.Background(), checkpoint, stage, 3*chunkSize+1); err != nil {
		t.Fatal(err)
	}
}

func TestSubfolderPublicationProtectsExistingNamesAndRejectsReplacement(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "archive"), 0700); err != nil {
		t.Fatal(err)
	}
	e, err := newExport(exportConfig{ID: "test", Path: root, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	target, id, err := e.targetDirectory("archive", "")
	if err != nil {
		t.Fatal(err)
	}
	target.Close()
	if err := os.Rename(filepath.Join(root, "archive"), filepath.Join(root, "old-archive")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "archive"), 0700); err != nil {
		t.Fatal(err)
	}
	if dir, _, err := e.targetDirectory("archive", id); err == nil {
		dir.Close()
		t.Fatal("accepted a replacement destination folder")
	}
	target, _, err = e.targetDirectory("archive", "")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	jobID := shaHex([]byte("subfolder-test"))
	stage, stageDir, err := e.openStage(jobID)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	defer stageDir.Close()
	if _, err := stage.WriteString("nested payload"); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(root, "archive", "existing.txt")
	if err := os.WriteFile(final, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := e.linkStage(target, stage, jobID, "archive/existing.txt"); err == nil {
		t.Fatal("replaced a nested existing file")
	}
	if err := e.linkStage(target, stage, jobID, "archive/new.txt"); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(root, "archive", "new.txt"))
	if err != nil || string(content) != "nested payload" {
		t.Fatal("nested publication failed", err)
	}
	content, err = os.ReadFile(final)
	if err != nil || string(content) != "keep" {
		t.Fatal("nested existing file was changed", err)
	}
}
