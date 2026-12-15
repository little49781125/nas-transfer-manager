package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDestinationReadinessRejectsUnsafeAncestorsStageAndCurrentAccess(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	e, err := newExport(exportConfig{ID: "received", Path: root, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	if _, err := e.createFolder(".", "child"); err != nil {
		t.Fatal(err)
	}
	child, err := e.open("child", true)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	if e.destinationReadiness(context.Background(), "child", child).State != "ready" {
		t.Fatal("private child was not ready")
	}
	if err := os.Chmod(filepath.Join(root, "child"), 0777); err != nil {
		t.Fatal(err)
	}
	if e.destinationReadiness(context.Background(), "child", child).State != "permissions" {
		t.Fatal("broadly writable child was ready")
	}
	if _, err := e.createFolder("child", "must-not-exist"); !errors.Is(err, errPath) {
		t.Fatal("earlier snapshot authorized later unsafe write", err)
	}
	if err := os.Chmod(filepath.Join(root, "child"), 0500); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 && e.destinationReadiness(context.Background(), "child", child).State != "permissions" {
		t.Fatal("kernel-denied write reported ready")
	}
	if err := os.Chmod(filepath.Join(root, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, stageDir), 0777); err != nil {
		t.Fatal(err)
	}
	if e.destinationReadiness(context.Background(), "child", child).State != "staging" {
		t.Fatal("unsafe private staging reported ready")
	}
}

func TestDirectoryWriteAccessRejectsReadOnlyFilesystem(t *testing.T) {
	root, err := os.Open("/")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var info unix.Statfs_t
	if err := unix.Fstatfs(int(root.Fd()), &info); err != nil {
		t.Fatal(err)
	}
	if info.Flags&unix.ST_RDONLY == 0 {
		t.Skip("requires the disposable read-only Linux container root filesystem")
	}
	if !errors.Is(directoryWriteAccess(root), errReadOnlyDirectory) {
		t.Fatal("RO mount was not distinguished from writable storage")
	}
}
