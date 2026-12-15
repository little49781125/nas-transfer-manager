package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func managedDiscoveryFixture(t *testing.T) (string, config, managedDiscoveryRequest) {
	t.Helper()
	root, cfg := offlineManagedFixture(t)
	original, err := os.ReadFile(cfg.configFile)
	if err != nil {
		t.Fatal(err)
	}
	trust, err := os.ReadFile(cfg.TLSCert)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	main, probe := filepath.Join(base, "main"), filepath.Join(base, "probe")
	for _, path := range []string{main, probe} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	next := cfg
	next.Discovery = &discoveryConfig{Origin: "https://127.0.0.1:8444", CAFile: filepath.Join(root, "node", "config", "dsm-trust.pem"), ConnectIP: "127.0.0.1", MountedShares: []discoveryVolume{{ID: "test-main", Path: main, DSMPath: "/volume1/ntm_p0b"}, {ID: "test-probe", Path: probe, DSMPath: "/volume1/ntm_p0b_probe"}}}
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "before.tar")
	if err := os.Chmod(filepath.Dir(archive), 0700); err != nil {
		t.Fatal(err)
	}
	backup, err := backupManaged(root, archive, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyBackup(archive, backup.ArchiveSHA256, 4<<20); err != nil {
		t.Fatal(err)
	}
	e, err := newExport(exportConfig{ID: "snapshot", Path: root})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	manifest, err := backupInventory(e, root, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	return root, cfg, managedDiscoveryRequest{Run: "b0123456789a", ExpectedConfigSHA256: shaHex(original), ExpectedManifestSHA256: managedManifestDigest(manifest), BackupArchiveReferenceSHA256: backup.ArchiveSHA256, CandidateJSON: string(raw), TrustPEM: string(trust)}
}

func managedDiscoveryBytes(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if d.Name() == ".ntm-lock" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, _ := filepath.Rel(root, path)
		out[filepath.ToSlash(name)] = shaHex(raw)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func managedDiscoveryCall(root string, request managedDiscoveryRequest, apply bool) (managedDiscoveryResult, error) {
	raw, _ := json.Marshal(request)
	return configureManagedDiscovery(root, raw, shaHex(raw), apply)
}

func TestManagedDiscoveryDryRunThenApplyPreservesDatabaseIdentityAndFiles(t *testing.T) {
	root, cfg, request := managedDiscoveryFixture(t)
	before := managedDiscoveryBytes(t, root)
	result, err := managedDiscoveryCall(root, request, false)
	if err != nil || !result.Validated || result.WritesStarted || result.ConfigSwitched || result.Verified {
		t.Fatal(result, err)
	}
	if !reflectStringsEqual(before, managedDiscoveryBytes(t, root)) {
		t.Fatal("read-only validation wrote source data")
	}
	result, err = managedDiscoveryCall(root, request, true)
	if err != nil || !result.Validated || !result.WritesStarted || !result.ConfigSwitched || !result.Verified {
		t.Fatal(result, err)
	}
	after := managedDiscoveryBytes(t, root)
	for path, hash := range before {
		if path != "node/config/node.json" && after[path] != hash {
			t.Fatal("original content changed", path)
		}
	}
	if len(after) != len(before)+2 || after["node/config/"+result.OriginalConfigCopy] != request.ExpectedConfigSHA256 || after["node/config/node.json"] != shaHex([]byte(request.CandidateJSON)) {
		t.Fatal("unexpected configuration artifacts")
	}
	loaded, err := loadConfig(cfg.configFile)
	if err != nil || loaded.Discovery == nil {
		t.Fatal(err)
	}
	n, err := openNode(loaded)
	if err != nil {
		t.Fatal(err)
	}
	n.close()
}

func reflectStringsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func TestManagedDiscoveryRejectsUnsafeInputBeforeAnyWrite(t *testing.T) {
	for _, scenario := range []string{"stale-backup", "changed-config", "protected-export", "wrong-hostname", "private-key", "pem-junk", "trailing-junk", "wrong-share", "live-app", "extra-table", "long-administrator", "long-job"} {
		t.Run(scenario, func(t *testing.T) {
			root, cfg, request := managedDiscoveryFixture(t)
			switch scenario {
			case "stale-backup":
				request.ExpectedManifestSHA256 = shaHex([]byte("wrong"))
			case "changed-config":
				request.ExpectedConfigSHA256 = shaHex([]byte("wrong"))
			case "protected-export":
				var next config
				json.Unmarshal([]byte(request.CandidateJSON), &next)
				next.Exports[0].Writable = true
				raw, _ := json.Marshal(next)
				request.CandidateJSON = string(raw)
			case "wrong-hostname":
				var next config
				json.Unmarshal([]byte(request.CandidateJSON), &next)
				next.Discovery.Origin = "https://127.0.0.2:8444"
				raw, _ := json.Marshal(next)
				request.CandidateJSON = string(raw)
			case "private-key":
				request.TrustPEM = "-----BEGIN PRIVATE KEY-----\nZXhhbXBsZQ==\n-----END PRIVATE KEY-----\n"
			case "pem-junk":
				request.TrustPEM = "unexpected prefix\n" + request.TrustPEM
			case "trailing-junk":
				request.TrustPEM += "unexpected suffix\n"
			case "wrong-share":
				var next config
				json.Unmarshal([]byte(request.CandidateJSON), &next)
				next.Discovery.MountedShares[0].DSMPath = "/volume1/homes"
				raw, _ := json.Marshal(next)
				request.CandidateJSON = string(raw)
			case "live-app":
				n, err := openNode(cfg)
				if err != nil {
					t.Fatal(err)
				}
				defer n.close()
			case "extra-table", "long-administrator", "long-job":
				db, err := sql.Open("sqlite", filepath.Join(cfg.StateDir, "jobs.sqlite"))
				if err != nil {
					t.Fatal(err)
				}
				if scenario == "extra-table" {
					_, err = db.Exec("CREATE TABLE unexpected(value TEXT)")
				}
				if scenario == "long-administrator" {
					_, err = db.Exec("UPDATE administrator SET hash=?", strings.Repeat("x", 1<<20))
				}
				if scenario == "long-job" {
					_, err = db.Exec("INSERT INTO jobs(id,record) VALUES(?,?)", strings.Repeat("a", 64), strings.Repeat("x", 1<<20))
				}
				db.Close()
				if err != nil {
					t.Fatal(err)
				}
				e, err := newExport(exportConfig{ID: "changed", Path: root})
				if err != nil {
					t.Fatal(err)
				}
				manifest, err := backupInventory(e, root, 4<<20)
				e.close()
				if err != nil {
					t.Fatal(err)
				}
				request.ExpectedManifestSHA256 = managedManifestDigest(manifest)
			}
			before := managedDiscoveryBytes(t, root)
			result, err := managedDiscoveryCall(root, request, true)
			if err == nil || result.WritesStarted || !reflectStringsEqual(before, managedDiscoveryBytes(t, root)) {
				t.Fatal("rejected input wrote data", result, err)
			}
		})
	}
}

func TestManagedDiscoveryWriteFailureKeepsOriginalAndOwnedArtifacts(t *testing.T) {
	root, cfg, request := managedDiscoveryFixture(t)
	before := managedDiscoveryBytes(t, root)
	raw, _ := json.Marshal(request)
	calls := 0
	result, err := configureManagedDiscoveryWithWriter(root, raw, shaHex(raw), true, func(dir *os.Root, name string, data []byte) error {
		calls++
		if calls == 2 {
			return errors.New("synthetic write failure")
		}
		return writeInitialFile(dir, name, data)
	})
	if err == nil || !result.WritesStarted || result.ConfigSwitched || result.Verified {
		t.Fatal(result, err)
	}
	after := managedDiscoveryBytes(t, root)
	for path, hash := range before {
		if after[path] != hash {
			t.Fatal("original changed after interrupted addition", path)
		}
	}
	if len(after) != len(before)+1 || after["node/config/"+result.OriginalConfigCopy] != request.ExpectedConfigSHA256 {
		t.Fatal("owned snapshot was not retained")
	}
	original, _ := os.ReadFile(cfg.configFile)
	if shaHex(original) != request.ExpectedConfigSHA256 {
		t.Fatal("original configuration lost")
	}
	if _, err := loadConfig(cfg.configFile); err != nil {
		t.Fatal("original app config cannot open after interrupted change", err)
	}
}
