package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFolderCreationPreservesExistingAndRejectsEscape(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	e, err := newExport(exportConfig{ID: "received", Path: root, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	created, err := e.createFolder(".", "new")
	if err != nil || created.Path != "new" {
		t.Fatal("folder was not created", created, err)
	}
	if _, err := e.createFolder("new", "nested"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.createFolder(".", "new"); !os.IsExist(err) {
		t.Fatal("existing directory not preserved", err)
	}
	file := filepath.Join(root, "new", "existing.txt")
	if err := os.WriteFile(file, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.createFolder("new", "existing.txt"); !os.IsExist(err) {
		t.Fatal("file collision not rejected", err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "preserve" {
		t.Fatal("existing file changed", err)
	}
	for _, test := range [][2]string{{"../outside", "bad"}, {".", "../bad"}, {".", ".ntm-stage"}, {".", "a/b"}} {
		if _, err := e.createFolder(test[0], test[1]); !errors.Is(err, errPath) {
			t.Fatal("unsafe path accepted", test, err)
		}
	}
	// Each input is valid, but the combined path must be rejected before mkdir.
	longParent := strings.Repeat("a/", 2047) + "a"
	if !validPath(longParent) {
		t.Fatal("invalid boundary fixture")
	}
	if _, err := e.createFolder(longParent, "b"); !errors.Is(err, errPath) {
		t.Fatal("combined path limit not checked", err)
	}
	e.cfg.Writable = false
	if _, err := e.createFolder(".", "blocked"); !errors.Is(err, errPath) {
		t.Fatal("readonly share accepted", err)
	}
	if _, err := os.Stat(filepath.Join(root, "blocked")); !os.IsNotExist(err) {
		t.Fatal("readonly share was changed", err)
	}
}
