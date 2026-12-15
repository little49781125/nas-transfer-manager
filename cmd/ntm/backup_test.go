package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func offlineManagedFixture(t *testing.T) (string, config) {
	t.Helper()
	root := managedFixture(t)
	created, err := initializeManaged(root, "backup-a", "127.0.0.1:8443", "https://127.0.0.1:8443", []byte("synthetic backup administrator password"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(created.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	n, err := openNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	n.close()
	return root, cfg
}

func TestManagedBackupCopiesPrivateDataAndManifestWithoutChangingSource(t *testing.T) {
	root, _ := offlineManagedFixture(t)
	output := filepath.Join(t.TempDir(), "backup.tar")
	if err := os.Chmod(filepath.Dir(output), 0700); err != nil {
		t.Fatal(err)
	}
	// Checkpoints and stage bytes belong in the same backup, including hidden files.
	if err := os.WriteFile(filepath.Join(root, "received", stageDir, "synthetic.bin"), bytes.Repeat([]byte{42}, 1<<20), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := newExport(exportConfig{ID: "backup", Path: root})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	before, err := backupInventory(e, root, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	result, err := backupManaged(root, output, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	after, err := backupInventory(e, root, 4<<20)
	if err != nil || !sameBackupInventory(before, after) {
		t.Fatal("source changed", err)
	}
	raw, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if shaHex(raw) != result.ArchiveSHA256 {
		t.Fatal("archive checksum mismatch")
	}
	reader := tar.NewReader(bytes.NewReader(raw))
	seen := map[string]bool{}
	var manifest backupManifest
	var total int64
	var count int
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if seen[header.Name] {
			t.Fatal("duplicate entry")
		}
		seen[header.Name] = true
		content, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == backupManifestName {
			if err := json.Unmarshal(content, &manifest); err != nil {
				t.Fatal(err)
			}
			if _, err := reader.Next(); err != io.EOF {
				t.Fatal("manifest is not final")
			}
			break
		}
		if header.Typeflag == tar.TypeDir {
			continue
		}
		count++
		total += header.Size
		original, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(header.Name[len("data/"):])))
		if err != nil || !bytes.Equal(content, original) {
			t.Fatal("backup content mismatch", err)
		}
	}
	if !manifest.Complete || manifest.Version != 1 || manifest.NodeID != "backup-a" || seen["data/node/state/.ntm-lock"] || count != result.Files || total != result.Bytes {
		t.Fatal("invalid backup result")
	}
	if !sameBackupInventory(before, manifest) { // versions are intentionally private implementation details.
		if len(before.Entries) != len(manifest.Entries) {
			t.Fatal("manifest entries missing")
		}
		for i, entry := range before.Entries {
			other := manifest.Entries[i]
			if entry.Path != other.Path || entry.Directory != other.Directory || entry.Bytes != other.Bytes || entry.SHA256 != other.SHA256 {
				t.Fatal("manifest mismatch")
			}
		}
	}
}

func TestManagedBackupRefusesLiveAppAndPreservesExistingOutput(t *testing.T) {
	root, cfg := offlineManagedFixture(t)
	n, err := openNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "existing.tar")
	sentinel := []byte("existing backup must survive")
	if err := os.WriteFile(output, sentinel, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := backupManaged(root, output, 4<<20); err == nil {
		t.Fatal("live app backed up")
	}
	n.close()
	if _, err := backupManaged(root, output, 4<<20); err == nil {
		t.Fatal("existing backup overwritten")
	}
	actual, err := os.ReadFile(output)
	if err != nil || !bytes.Equal(actual, sentinel) {
		t.Fatal("existing output changed")
	}
}

func TestManagedBackupRejectsUnsafeOrIncompleteInputsBeforeOutput(t *testing.T) {
	for _, scenario := range []string{"limit", "internal-output", "journal", "incomplete", "extra-root", "external-share", "unknown-schema", "hardlink", "missing-key", "missing-database-marker"} {
		t.Run(scenario, func(t *testing.T) {
			root, cfg := offlineManagedFixture(t)
			output := filepath.Join(t.TempDir(), "backup.tar")
			maximum := int64(4 << 20)
			switch scenario {
			case "missing-key":
				if err := os.Remove(filepath.Join(root, "node/config/tls.key")); err != nil {
					t.Fatal(err)
				}
			case "missing-database-marker":
				if err := os.Remove(filepath.Join(root, "node/state/jobs.sqlite.required")); err != nil {
					t.Fatal(err)
				}
			case "limit":
				maximum = 1
			case "internal-output":
				output = filepath.Join(root, "backup.tar")
			case "journal":
				if err := os.WriteFile(filepath.Join(root, "node/state/jobs.sqlite-journal"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "incomplete":
				if err := os.WriteFile(filepath.Join(root, managedMarker), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "extra-root":
				if err := os.WriteFile(filepath.Join(root, "unexpected"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "external-share":
				cfg.Exports[0].Path = t.TempDir()
				raw, _ := json.Marshal(cfg)
				if err := os.WriteFile(cfg.configFile, raw, 0600); err != nil {
					t.Fatal(err)
				}
			case "unknown-schema":
				file, err := os.OpenFile(filepath.Join(root, "node/state/jobs.sqlite"), os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = file.WriteAt([]byte{0, 0, 0, 99}, 60)
				file.Close()
				if err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(filepath.Join(root, "node/config/tls.key"), filepath.Join(root, "received/link")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := backupManaged(root, output, maximum); err == nil {
				t.Fatal("unsafe backup accepted")
			}
			if _, err := os.Stat(output); !os.IsNotExist(err) {
				t.Fatal("output created before input rejection", err)
			}
		})
	}
}
