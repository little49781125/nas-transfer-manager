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

func backupDiscoveryFixture(t *testing.T) (string, config, string) {
	t.Helper()
	root, cfg := offlineManagedFixture(t)
	unmounted := filepath.Join(t.TempDir(), "not-mounted")
	trust := filepath.Join(root, "node", "config", "dsm-trust.pem")
	certificate, err := os.ReadFile(cfg.TLSCert)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trust, certificate, 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Discovery = &discoveryConfig{Origin: "https://127.0.0.1:8444", CAFile: trust, ConnectIP: "127.0.0.1",
		MountedShares: []discoveryVolume{{ID: "test-main", Path: unmounted, DSMPath: "/volume1/ntm_p0b"}}}
	return root, cfg, unmounted
}

func writeBackupDiscoveryConfig(t *testing.T, cfg config) []byte {
	t.Helper()
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.configFile, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestManagedBackupPreservesDiscoveryWithoutOpeningMissingMount(t *testing.T) {
	root, cfg, unmounted := backupDiscoveryFixture(t)
	original := writeBackupDiscoveryConfig(t, cfg)
	// Loading the app would fail with its mount absent; private backup must work.
	if _, err := loadConfig(cfg.configFile); err == nil {
		t.Fatal("app accepted an absent discovery mount")
	}
	output := filepath.Join(t.TempDir(), "backup.tar")
	if err := os.Chmod(filepath.Dir(output), 0700); err != nil {
		t.Fatal(err)
	}
	result, err := backupManaged(root, output, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyBackup(output, result.ArchiveSHA256, 4<<20); err != nil {
		t.Fatal(err)
	}
	input, err := os.Open(output)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	reader := tar.NewReader(input)
	configFound, trustFound := false, false
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == "data/node/config/node.json" {
			data, err := io.ReadAll(reader)
			if err != nil || !bytes.Equal(data, original) {
				t.Fatal("saved configuration changed", err)
			}
			configFound = true
		}
		if header.Name == "data/node/config/dsm-trust.pem" {
			trustFound = true
		}
	}
	if !configFound || !trustFound {
		t.Fatal("private discovery metadata was omitted")
	}
	if _, err := os.Stat(unmounted); !os.IsNotExist(err) {
		t.Fatal("external mount path was created or accessed as an app directory", err)
	}
	after, err := os.ReadFile(cfg.configFile)
	if err != nil || !bytes.Equal(after, original) {
		t.Fatal("source configuration changed", err)
	}
}

func TestManagedBackupDiscoveryRejectsUnsafeMetadataBeforeOutput(t *testing.T) {
	for _, scenario := range []string{"private-child", "private-parent", "external-trust", "missing-trust", "overlap", "traversal", "bad-origin", "homes"} {
		t.Run(scenario, func(t *testing.T) {
			root, cfg, unmounted := backupDiscoveryFixture(t)
			switch scenario {
			case "private-child":
				cfg.Discovery.MountedShares[0].Path = filepath.Join(root, "received")
			case "private-parent":
				cfg.Discovery.MountedShares[0].Path = filepath.Dir(root)
			case "external-trust":
				cfg.Discovery.CAFile = filepath.Join(t.TempDir(), "external.pem")
			case "missing-trust":
				if err := os.Remove(cfg.Discovery.CAFile); err != nil {
					t.Fatal(err)
				}
			case "overlap":
				cfg.Discovery.MountedShares = append(cfg.Discovery.MountedShares, discoveryVolume{ID: "test-other", Path: unmounted, DSMPath: "/volume1/other"})
			case "traversal":
				cfg.Discovery.MountedShares[0].Path += string(os.PathSeparator) + ".."
			case "bad-origin":
				cfg.Discovery.Origin = "http://127.0.0.1:8444"
			case "homes":
				cfg.Discovery.MountedShares[0].DSMPath = "/volume1/homes"
			}
			writeBackupDiscoveryConfig(t, cfg)
			output := filepath.Join(t.TempDir(), "rejected.tar")
			if _, err := backupManaged(root, output, 4<<20); err == nil {
				t.Fatal("unsafe metadata accepted")
			}
			if _, err := os.Stat(output); !os.IsNotExist(err) {
				t.Fatal("output created before metadata validation", err)
			}
		})
	}
}
