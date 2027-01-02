package main

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func databaseNode(t *testing.T) *node {
	t.Helper()
	root := t.TempDir()
	target := filepath.Join(root, "received")
	state := filepath.Join(root, "state")
	for _, name := range []string{target, state} {
		if err := os.Mkdir(name, 0700); err != nil {
			t.Fatal(err)
		}
	}
	e, err := newExport(exportConfig{ID: "received", Path: target, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.close)
	return &node{cfg: config{NodeID: "node-a", StateDir: state}, exports: map[string]*export{"received": e}}
}

func legacyJob() job {
	return job{Spec: jobSpec{ID: shaHex([]byte("legacy")),
		Source: sourceRef{Node: "node-a", Share: "received", Path: "source.txt"},
		Target: "node-a", Share: "received", Name: "copy.txt"},
		State: "running", Updated: time.Now()}
}

func TestSavedFolderAcceptsAggregateAboveFileLimit(t *testing.T) {
	n := databaseNode(t)
	s := &jobStore{node: n}
	item := legacyJob()
	item.Spec.Directory = true
	item.State = "paused"
	item.Meta.Size = 64<<30 + 1
	item.Meta.Version = shaHex([]byte("version"))
	item.Meta.SHA256 = shaHex([]byte("hash"))
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.decodeSaved(item.Spec.ID, raw); err != nil {
		t.Fatalf("large folder job rejected: %v", err)
	}
	item.Spec.Directory = false
	item.Meta.Size = maxFileSize + 1
	raw, _ = json.Marshal(item)
	if _, err := s.decodeSaved(item.Spec.ID, raw); err == nil {
		t.Fatal("oversized file job accepted")
	}
}

func writeLegacy(t *testing.T, n *node, item job) string {
	t.Helper()
	dir := filepath.Join(n.cfg.StateDir, item.Spec.ID)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "job.json")
	if err := os.WriteFile(name, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestSQLiteMigratesOnceAndRecoversPersistedState(t *testing.T) {
	n := databaseNode(t)
	item := legacyJob()
	name := writeLegacy(t, n, item)
	if err := os.Mkdir(filepath.Join(n.cfg.StateDir, shaHex([]byte("legacy empty orphan"))), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	got := store.list()
	if len(got) != 1 || got[0].State != "paused" || got[0].Spec != item.Spec {
		t.Fatal("legacy running job was not loaded as paused", got)
	}
	got[0].State, got[0].Done, got[0].Reason = "failed", 1024, "recorded failure"
	if err := store.save(got[0]); err != nil {
		t.Fatal(err)
	}
	store.close()
	// Retained legacy JSON is backup material, and cannot overwrite newer SQL state.
	if err := os.WriteFile(name, []byte("{broken legacy data"), 0600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(n.cfg.StateDir, shaHex([]byte("interrupted new job")))
	if err := os.Mkdir(empty, 0700); err != nil {
		t.Fatal(err)
	}
	reopened, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	saved := reopened.list()
	if len(saved) != 1 || saved[0].State != "failed" || saved[0].Done != 1024 || saved[0].Reason != "recorded failure" {
		t.Fatal("SQL record was lost or replaced", saved)
	}
	if _, err := os.Stat(name); err != nil {
		t.Fatal("legacy record was removed")
	}
}

func TestSQLiteMissingDatabaseDoesNotReimportStaleJSON(t *testing.T) {
	n := databaseNode(t)
	writeLegacy(t, n, legacyJob())
	store, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	store.close()
	file := filepath.Join(n.cfg.StateDir, "jobs.sqlite")
	if err := os.Rename(file, file+".backup"); err != nil {
		t.Fatal(err)
	}
	if store, err := openJobStore(n); err == nil {
		store.close()
		t.Fatal("silently recreated missing migrated database")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("created a replacement database")
	}
}

func TestSQLiteHistorySurvivesPermissionConfigurationChanges(t *testing.T) {
	n := databaseNode(t)
	item := legacyJob()
	item.Spec.Source.Node = "removed-peer"
	writeLegacy(t, n, item)
	store, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	store.close()
	n.exports["received"].cfg.Writable = false
	reopened, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	if len(reopened.list()) != 1 {
		t.Fatal("history was discarded when permissions changed")
	}
	if _, err := reopened.command(item.Spec.ID, "resume"); err == nil {
		t.Fatal("started a job with an unauthorized current configuration")
	}
}

func TestSQLiteRejectsForeignWALBeforeChangingJournalMode(t *testing.T) {
	n := databaseNode(t)
	file := filepath.Join(n.cfg.StateDir, "jobs.sqlite")
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE sqliteX(value TEXT); INSERT INTO sqliteX VALUES('preserve')"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if store, err := openJobStore(n); err == nil {
		store.close()
		t.Fatal("adopted a foreign SQLite database")
	}
	after, err := os.ReadFile(file)
	if err != nil || string(after) != string(before) {
		t.Fatal("foreign database was changed", err)
	}
	var mode, value string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatal("changed foreign journal mode", mode, err)
	}
	if err := db.QueryRow("SELECT value FROM sqliteX").Scan(&value); err != nil || value != "preserve" {
		t.Fatal("damaged foreign table", value, err)
	}
}

func TestSQLiteMigrationRollsBackAllRowsOnInvalidLegacy(t *testing.T) {
	n := databaseNode(t)
	first := legacyJob()
	writeLegacy(t, n, first)
	second := first
	second.Spec.ID = shaHex([]byte("broken migration"))
	name := writeLegacy(t, n, second)
	if err := os.WriteFile(name, []byte("{truncated"), 0600); err != nil {
		t.Fatal(err)
	}
	if store, err := openJobStore(n); err == nil {
		store.close()
		t.Fatal("accepted an invalid legacy record")
	}
	db, err := openJobDatabase(n.cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM jobs").Scan(&count); err != nil || count != 0 {
		t.Fatal("migration committed a subset of jobs", count, err)
	}
	db.Close()
	raw, _ := json.Marshal(second)
	if err := os.WriteFile(name, raw, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	if len(store.list()) != 2 {
		t.Fatal("retry did not import both records")
	}
}

func TestSQLiteRejectsCorruptionWithoutRecreatingDatabase(t *testing.T) {
	n := databaseNode(t)
	name := filepath.Join(n.cfg.StateDir, "jobs.sqlite")
	raw := []byte("corrupted database fixture")
	if err := os.WriteFile(name, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if store, err := openJobStore(n); err == nil {
		store.close()
		t.Fatal("accepted a corrupted database")
	}
	actual, err := os.ReadFile(name)
	if err != nil || string(actual) != string(raw) {
		t.Fatal("corrupted database was replaced", err)
	}
}
