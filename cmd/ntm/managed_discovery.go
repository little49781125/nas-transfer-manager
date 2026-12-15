package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"time"
)

const managedDiscoveryMaximum = 128 << 20

type managedDiscoveryRequest struct {
	Run                          string `json:"run"`
	ExpectedConfigSHA256         string `json:"expected_config_sha256"`
	ExpectedManifestSHA256       string `json:"expected_manifest_sha256"`
	BackupArchiveReferenceSHA256 string `json:"backup_archive_reference_sha256"`
	CandidateJSON                string `json:"candidate_json"`
	TrustPEM                     string `json:"trust_pem"`
}

type managedDiscoveryResult struct {
	Run                          string `json:"run"`
	Validated                    bool   `json:"validated"`
	WritesStarted                bool   `json:"writes_started"`
	ConfigSwitched               bool   `json:"config_switched"`
	Verified                     bool   `json:"verified"`
	BeforeConfigSHA256           string `json:"before_config_sha256,omitempty"`
	AfterConfigSHA256            string `json:"after_config_sha256,omitempty"`
	BackupArchiveReferenceSHA256 string `json:"backup_archive_reference_sha256,omitempty"`
	OriginalConfigCopy           string `json:"original_config_copy,omitempty"`
	PreservedOriginalFiles       int    `json:"preserved_original_files"`
}

func managedManifestDigest(manifest backupManifest) string {
	manifest.Complete = true
	raw, _ := json.Marshal(manifest)
	return shaHex(raw)
}

func readManagedSmall(e *export, name string, limit int64) ([]byte, error) {
	f, err := e.openRaw(name, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	before, size, err := fileVersion(f)
	if err != nil || size <= 0 || size > limit {
		return nil, errors.New("invalid managed configuration file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	after, _, err := fileVersion(f)
	if err != nil || after != before || int64(len(raw)) != size {
		return nil, errSourceChanged
	}
	return raw, nil
}

// The caller must independently verify the referenced backup archive. Here we
// prove its frozen manifest still matches the stopped source, not merely trust
// an archive hash supplied as an argument. No backup bytes or secrets are output.
func configureManagedDiscovery(source string, input []byte, expectedInputSHA string, apply bool) (managedDiscoveryResult, error) {
	return configureManagedDiscoveryWithWriter(source, input, expectedInputSHA, apply, writeInitialFile)
}

func configureManagedDiscoveryWithWriter(source string, input []byte, expectedInputSHA string, apply bool, write func(*os.Root, string, []byte) error) (managedDiscoveryResult, error) {
	var result managedDiscoveryResult
	if !hexDigest(expectedInputSHA) || len(input) == 0 || len(input) > 256<<10 || shaHex(input) != expectedInputSHA {
		return result, errors.New("configuration input hash or size mismatch")
	}
	var request managedDiscoveryRequest
	if parseJSON(bytes.NewReader(input), &request) != nil || !regexp.MustCompile(`^[a-f0-9]{12}$`).MatchString(request.Run) ||
		!hexDigest(request.ExpectedConfigSHA256) || !hexDigest(request.ExpectedManifestSHA256) || !hexDigest(request.BackupArchiveReferenceSHA256) {
		return result, errors.New("invalid managed discovery request")
	}
	result.Run = request.Run
	result.BackupArchiveReferenceSHA256 = request.BackupArchiveReferenceSHA256
	if !filepath.IsAbs(source) || filepath.Clean(source) != source {
		return result, errPath
	}
	if _, err := realDirectory(source); err != nil {
		return result, err
	}
	e, err := newExport(exportConfig{ID: "managed-config", Path: source})
	if err != nil {
		return result, err
	}
	defer e.close()
	meta, err := e.dir.Stat()
	if err != nil || !privateWriterDir(e.dir) || !privateMode(meta) {
		return result, errors.New("managed source must be private to the service")
	}
	lock, err := e.openRaw("node/state/.ntm-lock", false)
	if err != nil {
		return result, errors.New("existing application lock required")
	}
	defer lock.Close()
	if err = lockExistingState(lock); err != nil {
		return result, errors.New("stop the application before preparing discovery")
	}
	if info, err := lock.Stat(); err != nil || info.Size() != 0 {
		return result, errors.New("unexpected application lock")
	}
	before, err := backupInventory(e, source, managedDiscoveryMaximum)
	if err != nil {
		return result, err
	}
	if managedManifestDigest(before) != request.ExpectedManifestSHA256 {
		return result, errors.New("managed data changed after the referenced backup")
	}
	original, err := readManagedSmall(e, "node/config/node.json", 128<<10)
	if err != nil {
		return result, err
	}
	if shaHex(original) != request.ExpectedConfigSHA256 {
		return result, errors.New("original configuration changed")
	}
	var old, next config
	if parseJSON(bytes.NewReader(original), &old) != nil || parseJSON(bytes.NewBufferString(request.CandidateJSON), &next) != nil || len(request.CandidateJSON) > 128<<10 || old.Discovery != nil || next.Discovery == nil {
		return result, errors.New("only the first discovery addition is supported")
	}
	discovery := next.Discovery
	unchanged := next
	unchanged.Discovery = nil
	if !reflect.DeepEqual(old, unchanged) {
		return result, errors.New("protected configuration fields changed")
	}
	if len(discovery.Volumes) != 0 || len(discovery.MountedShares) != 2 || discovery.CAFile != filepath.Join(source, "node", "config", "dsm-trust.pem") {
		return result, errors.New("only scoped trial shares and private trust material are supported")
	}
	wanted := map[string]string{"test-main": "/volume1/ntm_p0b", "test-probe": "/volume1/ntm_p0b_probe"}
	for _, mapping := range discovery.MountedShares {
		if wanted[mapping.ID] == "" || wanted[mapping.ID] != mapping.DSMPath || contains(source, mapping.Path) || contains(mapping.Path, source) {
			return result, errors.New("trial mapping differs from the allowed scope")
		}
		delete(wanted, mapping.ID)
	}
	if len(wanted) != 0 {
		return result, errors.New("trial share mapping missing")
	}
	// Validate actual mounted roots without first publishing a trust file.
	check := next
	checkDiscovery := *discovery
	checkDiscovery.CAFile = ""
	check.Discovery = &checkDiscovery
	if err := check.validate(); err != nil {
		return result, errors.New("candidate paths or node configuration are invalid")
	}
	if err := validateManagedDSMTrust(request.TrustPEM, discovery.Origin); err != nil {
		return result, err
	}
	if err := checkManagedDatabaseReadOnly(e, source, old); err != nil {
		return result, err
	}
	configDir, err := e.root.OpenRoot("node/config")
	if err != nil {
		return result, err
	}
	defer configDir.Close()
	configFD, err := configDir.Open(".")
	if err != nil {
		return result, err
	}
	defer configFD.Close()
	info, err := configFD.Stat()
	if err != nil || !privateWriterDir(configFD) || !privateMode(info) {
		return result, errors.New("private configuration directory required")
	}
	snapshot := "node.before-dsm-" + request.Run + ".json"
	pending := "node.dsm-" + request.Run + ".pending"
	for _, name := range []string{snapshot, pending, "dsm-trust.pem"} {
		if _, err := configDir.Lstat(name); !os.IsNotExist(err) {
			return result, errors.New("configuration artifact already exists or cannot be checked")
		}
	}
	checked, err := backupInventory(e, source, managedDiscoveryMaximum)
	if err != nil || !sameBackupInventory(before, checked) {
		return result, errSourceChanged
	}
	result.Validated = true
	result.BeforeConfigSHA256 = shaHex(original)
	result.AfterConfigSHA256 = shaHex([]byte(request.CandidateJSON))
	result.OriginalConfigCopy = snapshot
	if !apply {
		return result, nil
	}
	// Every new file is exclusive and private. Publish trust before the atomic
	// config switch, so either old or new config is self-contained after a crash.
	// On any failure preserve all artifacts; no blind rollback or deletion.
	result.WritesStarted = true
	for _, item := range []struct {
		name string
		raw  []byte
	}{{snapshot, original}, {"dsm-trust.pem", []byte(request.TrustPEM)}, {pending, []byte(request.CandidateJSON)}} {
		if err := write(configDir, item.name, item.raw); err != nil {
			return result, err
		}
	}
	if err := syncDirectory(configFD); err != nil {
		return result, err
	}
	for _, item := range []struct {
		name string
		raw  []byte
	}{{snapshot, original}, {"dsm-trust.pem", []byte(request.TrustPEM)}, {pending, []byte(request.CandidateJSON)}} {
		written, err := readManagedSmall(e, "node/config/"+item.name, 128<<10)
		if err != nil || !bytes.Equal(written, item.raw) {
			return result, errors.New("new configuration artifact did not match the reviewed bytes")
		}
	}
	if err := next.validate(); err != nil {
		return result, errors.New("candidate changed before publishing configuration")
	}
	again, err := readManagedSmall(e, "node/config/node.json", 128<<10)
	if err != nil || !bytes.Equal(again, original) {
		return result, errSourceChanged
	}
	if err := configDir.Rename(pending, "node.json"); err != nil {
		return result, err
	}
	result.ConfigSwitched = true
	if err := syncDirectory(configFD); err != nil {
		return result, err
	}
	actual, err := readManagedSmall(e, "node/config/node.json", 128<<10)
	if err != nil || string(actual) != request.CandidateJSON {
		return result, errSourceChanged
	}
	for _, entry := range before.Entries {
		if entry.Path == "node/config/node.json" || entry.Path == "node/config" {
			continue
		}
		file, err := e.openRaw(entry.Path, entry.Directory)
		if err != nil {
			return result, err
		}
		if entry.Directory {
			version, versionErr := directoryVersion(file)
			file.Close()
			if versionErr != nil || version != entry.version {
				return result, errSourceChanged
			}
			continue
		}
		version, _, versionErr := fileVersion(file)
		hash := sha256.New()
		count, copyErr := io.Copy(hash, io.LimitReader(file, entry.Bytes+1))
		afterVersion, _, afterVersionErr := fileVersion(file)
		closeErr := file.Close()
		if versionErr != nil || afterVersionErr != nil || version != entry.version || afterVersion != entry.version || copyErr != nil || closeErr != nil || count != entry.Bytes || hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
			return result, errSourceChanged
		}
		result.PreservedOriginalFiles++
	}
	copy, err := readManagedSmall(e, "node/config/"+snapshot, 128<<10)
	if err != nil || !bytes.Equal(copy, original) {
		return result, errSourceChanged
	}
	linked, err := e.openRaw("node/config", true)
	if err != nil {
		return result, errSourceChanged
	}
	linkedInfo, linkedErr := linked.Stat()
	linked.Close()
	currentRoot, rootErr := os.Stat(source)
	if linkedErr != nil || rootErr != nil || !os.SameFile(info, linkedInfo) || !os.SameFile(meta, currentRoot) {
		return result, errSourceChanged
	}
	result.Verified = true
	return result, nil
}

func validateManagedDSMTrust(trust, origin string) error {
	if len(trust) == 0 || len(trust) > 128<<10 {
		return errors.New("invalid DSM trust material")
	}
	pool := x509.NewCertPool()
	remaining := []byte(trust)
	var certs []*x509.Certificate
	for len(bytes.TrimSpace(remaining)) > 0 {
		if !bytes.HasPrefix(bytes.TrimSpace(remaining), []byte("-----BEGIN CERTIFICATE-----")) {
			return errors.New("DSM trust must contain public certificates only")
		}
		block, rest := pem.Decode(remaining)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return errors.New("DSM trust must contain public certificates only")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return errors.New("invalid DSM certificate")
		}
		pool.AddCert(cert)
		certs = append(certs, cert)
		remaining = rest
	}
	u, err := url.Parse(origin)
	if err != nil {
		return errors.New("invalid DSM origin")
	}
	for _, cert := range certs {
		if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, DNSName: u.Hostname()}); err == nil {
			return nil
		}
	}
	return errors.New("DSM certificate does not match the configured hostname, validity or trust")
}

func checkManagedDatabaseReadOnly(e *export, source string, cfg config) error {
	f, err := e.openRaw("node/state/jobs.sqlite", false)
	if err != nil {
		return err
	}
	defer f.Close()
	var header [100]byte
	if _, err := io.ReadFull(f, header[:]); err != nil || header[18] != 1 || header[19] != 1 {
		return errors.New("offline rollback-journal database required")
	}
	name := filepath.Join(source, "node", "state", "jobs.sqlite")
	if runtime.GOOS == "linux" {
		name = fmt.Sprintf("/proc/self/fd/%d", f.Fd())
	}
	path := filepath.ToSlash(name)
	if len(path) > 0 && path[0] != '/' {
		path = "/" + path
	}
	query := url.Values{"mode": {"ro"}, "immutable": {"1"}, "_pragma": {"query_only(ON)", "trusted_schema(OFF)"}}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String())
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var integrity string
	var version, app int
	if db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity) != nil || integrity != "ok" || db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version) != nil || version != databaseVersion || db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app) != nil || app != databaseAppID {
		return errors.New("database identity or integrity check failed; no migration performed")
	}
	expected := map[string]string{"jobs": "CREATE TABLE jobs(id TEXT PRIMARY KEY NOT NULL, record TEXT NOT NULL) STRICT", "settings": "CREATE TABLE settings(key TEXT PRIMARY KEY NOT NULL, value TEXT NOT NULL) STRICT", "administrator": "CREATE TABLE administrator(id INTEGER PRIMARY KEY CHECK(id=1), hash TEXT NOT NULL) STRICT"}
	rows, err := db.QueryContext(ctx, "SELECT type,name,sql FROM sqlite_schema WHERE sql IS NOT NULL")
	if err != nil {
		return err
	}
	for rows.Next() {
		var kind, name, statement string
		if rows.Scan(&kind, &name, &statement) != nil || kind != "table" || expected[name] != statement {
			rows.Close()
			return errors.New("unexpected database schema")
		}
		delete(expected, name)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(expected) != 0 {
		return errors.New("incomplete database schema")
	}
	auth := &adminAuth{}
	var credentialCount, credentialBytes int
	if db.QueryRowContext(ctx, "SELECT count(*),coalesce(max(length(CAST(hash AS BLOB))),0) FROM administrator").Scan(&credentialCount, &credentialBytes) != nil || credentialCount != 1 || credentialBytes < 1 || credentialBytes > 1024 {
		return errors.New("invalid or oversized saved administrator credential")
	}
	if err := auth.loadCredentials(db); err != nil {
		return err
	}
	var marker string
	var markerBytes int
	if db.QueryRowContext(ctx, "SELECT substr(value,1,2),length(CAST(value AS BLOB)) FROM settings WHERE key='legacy_json_imported'").Scan(&marker, &markerBytes) != nil || marker != "1" || markerBytes != 1 {
		return errors.New("unexpected database import marker")
	}
	// Reject oversized values without pulling an entire corrupt TEXT cell into
	// Go memory. Valid job records retain their exact original UTF-8 bytes.
	rows, err = db.QueryContext(ctx, "SELECT substr(id,1,65),length(CAST(id AS BLOB)),substr(CAST(record AS BLOB),1,65537),length(CAST(record AS BLOB)) FROM jobs")
	if err != nil {
		return err
	}
	defer rows.Close()
	store := &jobStore{node: &node{cfg: cfg}}
	count := 0
	for rows.Next() {
		var id string
		var record []byte
		var idBytes, recordBytes int
		if rows.Scan(&id, &idBytes, &record, &recordBytes) != nil || idBytes != 64 || recordBytes > 64<<10 || recordBytes != len(record) {
			return errors.New("cannot read saved job")
		}
		count++
		if count > 10000 {
			return errors.New("offline job inspection limit exceeded")
		}
		item, err := store.decodeSaved(id, record)
		if err != nil || item.State != "paused" && item.State != "complete" && item.State != "failed" {
			return errors.New("saved jobs must be valid and paused, complete or failed before changing configuration")
		}
	}
	return rows.Err()
}
