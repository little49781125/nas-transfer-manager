package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func managedFixture(t *testing.T) string {
	t.Helper()
	input := initializationFixture(t)
	root := filepath.Join(filepath.Dir(input.Directory), "managed")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestManagedInitializationCreatesPrivateUsableNodeAndPreservesReuse(t *testing.T) {
	root := managedFixture(t)
	password := []byte("synthetic managed administrator password")
	result, err := initializeManaged(root, "managed-a", "127.0.0.1:8443", "https://127.0.0.1:8443", password)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(result)
	if err != nil || bytes.Contains(raw, password) {
		t.Fatal("private password in public setup result")
	}
	cfg, err := loadConfig(result.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Exports) != 2 || cfg.Exports[0].ID != "fixtures" || cfg.Exports[0].Writable || cfg.Exports[1].ID != "received" || !cfg.Exports[1].Writable {
		t.Fatal("unexpected managed shares")
	}
	for _, marker := range []string{managedMarker, filepath.Join("node", "config", initializingMarker)} {
		if _, err := os.Stat(filepath.Join(root, marker)); !os.IsNotExist(err) {
			t.Fatal("incomplete marker remained", marker, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, managedReceipt)); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(result.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := initializeManaged(root, "other", "127.0.0.1:8444", "https://127.0.0.1:8444", password); err == nil {
		t.Fatal("reinitialized existing data")
	}
	after, err := os.ReadFile(result.ConfigPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("existing configuration changed")
	}
	n, err := openNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer n.close()
	entries, err := n.getExport("fixtures").list(".")
	if err != nil || len(entries.Entries) != 1 || entries.Entries[0].Name != "hello-managed-a.txt" {
		t.Fatal("managed source was not browsable", err)
	}
}

func TestManagedInitializationRejectsExistingDataAndInvalidInputBeforeWrites(t *testing.T) {
	for _, scenario := range []string{"existing", "marker", "short-password", "invalid-origin", "invalid-listen"} {
		t.Run(scenario, func(t *testing.T) {
			root := managedFixture(t)
			origin, listen := "https://127.0.0.1:8443", "127.0.0.1:8443"
			password := []byte("synthetic managed test password")
			if scenario == "short-password" {
				password = []byte("short")
			}
			if scenario == "invalid-origin" {
				origin = "http://127.0.0.1:8443"
			}
			if scenario == "invalid-listen" {
				listen = "not-an-address"
			}
			name := "keep.txt"
			if scenario == "marker" {
				name = managedMarker
			}
			if scenario == "existing" || scenario == "marker" {
				if err := os.WriteFile(filepath.Join(root, name), []byte("preserve this existing synthetic data"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := initializeManaged(root, "managed-a", listen, origin, password); err == nil {
				t.Fatal("accepted invalid setup")
			}
			after, err := os.ReadDir(root)
			if err != nil || len(after) != len(before) {
				t.Fatal("invalid setup changed directory", err)
			}
			if len(before) != 0 {
				content, err := os.ReadFile(filepath.Join(root, name))
				if err != nil || string(content) != "preserve this existing synthetic data" {
					t.Fatal("existing data changed", err)
				}
			}
		})
	}
}

func TestPendingInitializationCannotStartBeforePublication(t *testing.T) {
	input := initializationFixture(t)
	result, err := initializeNodePending(input, []byte("synthetic pending setup password"), true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(result.ConfigPath); err == nil {
		t.Fatal("started an unpublished configuration")
	}
}
