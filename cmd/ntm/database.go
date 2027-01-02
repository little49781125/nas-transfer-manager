package main

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const databaseAppID = 0x4e544d31

// Version 2 stores the authoritative administrator credential. Older binaries
// reject its header instead of silently reverting to the initial hash file.
const databaseVersion = 2

func openJobDatabase(dir string) (*sql.DB, error) {
	name := filepath.Join(dir, "jobs.sqlite")
	marker := filepath.Join(dir, "jobs.sqlite.required")
	markerRaw, markerErr := os.ReadFile(marker)
	if markerErr == nil && string(markerRaw) != "NTM SQLite state v1\n" {
		return nil, errors.New("invalid database state marker")
	}
	if markerErr != nil && !os.IsNotExist(markerErr) {
		return nil, markerErr
	}
	_, statErr := os.Lstat(name)
	fresh := os.IsNotExist(statErr)
	if fresh && markerErr == nil {
		return nil, errors.New("required job database is missing; restore a verified backup")
	}
	if statErr != nil && !fresh {
		return nil, statErr
	}
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		info, err := os.Lstat(name + suffix)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return nil, errors.New("invalid database storage object")
		}
		file, err := os.Open(name + suffix)
		if err != nil {
			return nil, err
		}
		links, err := linkCount(file)
		file.Close()
		if err != nil || links != 1 {
			return nil, errors.New("database storage must have a single link")
		}
	}
	if !fresh {
		// Identify our existing database before SQLite can recover or change a journal.
		file, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		var header [100]byte
		_, err = io.ReadFull(file, header[:])
		file.Close()
		if err != nil || string(header[:16]) != "SQLite format 3\x00" ||
			binary.BigEndian.Uint32(header[68:72]) != databaseAppID ||
			(binary.BigEndian.Uint32(header[60:64]) != 1 && binary.BigEndian.Uint32(header[60:64]) != databaseVersion) {
			return nil, errors.New("unrecognized, empty or unsupported job database; preserve it for recovery")
		}
	}
	if os.IsNotExist(markerErr) {
		markerFile, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		_, writeErr := markerFile.WriteString("NTM SQLite state v1\n")
		syncErr := markerFile.Sync()
		closeErr := markerFile.Close()
		if err := errors.Join(writeErr, syncErr, closeErr, syncPath(dir)); err != nil {
			return nil, err
		}
	}
	flags := os.O_RDWR
	if fresh {
		flags |= os.O_CREATE | os.O_EXCL
	}
	file, err := os.OpenFile(name, flags, 0600)
	if err != nil {
		return nil, err
	}
	file.Close()
	path := filepath.ToSlash(name)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	query := url.Values{"_pragma": {"busy_timeout(5000)", "trusted_schema(OFF)", "synchronous(FULL)"}}
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	fail := func(err error) (*sql.DB, error) { db.Close(); return nil, err }
	var journal string
	if err := db.QueryRow("PRAGMA journal_mode=DELETE").Scan(&journal); err != nil || journal != "delete" {
		return fail(errors.New("cannot enforce job database rollback journal mode"))
	}
	var integrity string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		return fail(errors.New("job database integrity check failed; preserve the database and restore a verified backup"))
	}
	var app, version int
	if err := db.QueryRow("PRAGMA application_id").Scan(&app); err != nil {
		return fail(err)
	}
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fail(err)
	}
	if fresh && app == 0 && version == 0 {
		var tables int
		if err := db.QueryRow("SELECT count(*) FROM sqlite_schema").Scan(&tables); err != nil || tables != 0 {
			return fail(errors.New("unrecognized job database"))
		}
		tx, err := db.Begin()
		if err != nil {
			return fail(err)
		}
		for _, statement := range []string{
			"CREATE TABLE jobs(id TEXT PRIMARY KEY NOT NULL, record TEXT NOT NULL) STRICT",
			"CREATE TABLE settings(key TEXT PRIMARY KEY NOT NULL, value TEXT NOT NULL) STRICT",
			"PRAGMA application_id=1314147633", "PRAGMA user_version=1",
		} {
			if _, err := tx.Exec(statement); err != nil {
				tx.Rollback()
				return fail(err)
			}
		}
		if err := tx.Commit(); err != nil {
			return fail(err)
		}
	} else if app != databaseAppID || version != 1 && version != databaseVersion {
		return fail(errors.New("unsupported job database version"))
	}
	if err := syncPath(dir); err != nil {
		return fail(err)
	}
	return db, nil
}

func (s *jobStore) decodeSaved(id string, raw []byte) (job, error) {
	var item job
	if len(raw) > 64<<10 || parseJSON(bytes.NewReader(raw), &item) != nil {
		return job{}, errors.New("invalid saved job")
	}
	limit := maxFileSize
	// Folder progress records store the aggregate size, not one file's size.
	if item.Spec.Directory {
		limit = maxTreeBytes
	}
	if item.Spec.ID != id || !savedSpec(item.Spec, s.node.cfg.NodeID) ||
		item.SourceIdentity != "" && !hexDigest(item.SourceIdentity) ||
		item.Spec.ExpectedSourceIdentity != "" && item.Spec.Source.Node != s.node.cfg.NodeID && item.Spec.ExpectedSourceIdentity != item.SourceIdentity ||
		item.Meta.Version != "" && (item.Meta.Size < 0 || item.Meta.Size > limit ||
			!hexDigest(item.Meta.Version) || !hexDigest(item.Meta.SHA256)) {
		return job{}, errors.New("invalid saved job")
	}
	if p := item.PendingSource; p != nil && (item.Spec.Upload || item.Spec.Directory ||
		item.Meta.Version != "" || item.State == "complete" || item.ReceivedSHA256 != "" ||
		p.Size < 0 || p.Size > maxFileSize || !hexDigest(p.Version) || p.SHA256 != "" ||
		p.Modified.IsZero() || item.Done < 0 || item.Done > p.Size) {
		return job{}, errors.New("invalid pending source snapshot")
	}
	if item.Spec.Directory && (item.Tree != nil && !validTreeSummary(item.Tree) || item.State == "complete" && (item.Tree == nil || item.Tree.ManifestSHA256 == "" || item.Tree.Verified != item.Tree.Files)) || !item.Spec.Directory && item.Tree != nil {
		return job{}, errors.New("invalid saved folder summary")
	}
	if item.Spec.Upload && (item.Meta.Version == "" || !validUploadTime(item.Meta.Modified) || item.Meta.Version != uploadVersion(item.Spec.Name, item.Meta.Size, item.Meta.SHA256, item.Meta.Modified) || item.SourceIdentity != "" || item.Done < 0 || item.Done > item.Meta.Size || item.TargetIdentity == "" || !item.UploadReady && (item.Done != 0 || item.State == "complete")) || !item.Spec.Upload && item.UploadReady {
		return job{}, errors.New("invalid saved upload")
	}
	if item.Spec.Upload && (item.State != "paused" && item.State != "receiving" && item.State != "complete" && item.State != "failed" || item.State == "complete" && item.Done != item.Meta.Size || !item.UploadReady && item.State == "receiving") {
		return job{}, errors.New("invalid upload state")
	}
	if item.Spec.Upload && !hexDigest(item.ReceiverIdentity) || !item.Spec.Upload && item.ReceiverIdentity != "" {
		return job{}, errors.New("invalid upload receiver identity")
	}
	if !validReceivedChecksum(item, item.State == "complete") {
		return job{}, errors.New("invalid received file checksum")
	}
	switch item.State {
	case "queued", "running", "reconnecting", "paused", "failed", "complete":
	case "receiving":
		if !item.Spec.Upload {
			return job{}, errors.New("invalid receiving job")
		}
	default:
		return job{}, errors.New("invalid saved job state")
	}
	return item, nil
}

// Empty legacy COPY receipts remain readable without changing their records.
// An upload completion has always required the receiver hash. A nonempty hash
// belongs to a complete-length regular file, never a folder aggregate. Failed
// full-file mismatches may be retained as evidence, but cannot claim completion.
func validReceivedChecksum(item job, completed bool) bool {
	if item.ReceivedSHA256 == "" {
		return !item.Spec.Upload || !completed
	}
	return !item.Spec.Directory && hexDigest(item.ReceivedSHA256) &&
		hexDigest(item.Meta.Version) && hexDigest(item.Meta.SHA256) && item.Meta.Size >= 0 && item.Done == item.Meta.Size &&
		(!completed || item.ReceivedSHA256 == item.Meta.SHA256)
}

func (s *jobStore) importLegacy() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var marker string
	err = tx.QueryRow("SELECT value FROM settings WHERE key='legacy_json_imported'").Scan(&marker)
	if err == nil {
		if marker != "1" {
			return errors.New("invalid migration marker")
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	names, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, entry := range names {
		id := entry.Name()
		if !hexDigest(id) {
			continue
		}
		if !entry.IsDir() {
			return errors.New("invalid legacy job directory")
		}
		file, err := os.Open(filepath.Join(s.dir, id, "job.json"))
		if os.IsNotExist(err) {
			entries, listErr := os.ReadDir(filepath.Join(s.dir, id))
			if listErr == nil && len(entries) == 0 {
				continue // Preserve a proven empty, never-initialized legacy directory.
			}
		}
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(io.LimitReader(file, (64<<10)+1))
		file.Close()
		if err != nil {
			return err
		}
		if _, err := s.decodeSaved(id, raw); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO jobs(id, record) VALUES(?, ?)", id, string(raw)); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("INSERT INTO settings(key, value) VALUES('legacy_json_imported','1')"); err != nil {
		return err
	}
	return tx.Commit()
}
