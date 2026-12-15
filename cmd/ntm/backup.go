package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const backupManifestName = "NTM-BACKUP-MANIFEST.json"
const backupMaximumEntries = 20000
const backupMaximumManifest = 16 << 20

func validBackupPath(name string) bool {
	return len(name) <= 4096 && fs.ValidPath(name) && name != "." && !strings.ContainsAny(name, "\\:\x00") && strings.Count(name, "/") < 64
}

func validManagedBackupEntries(entries []backupEntry) bool {
	required := map[string]bool{managedReceipt: false, "fixtures": true, "received": true, "node": true, "node/config": true, "node/state": true,
		"node/config/node.json": false, "node/config/tls.pem": false, "node/config/tls.key": false, "node/config/admin.hash": false,
		"node/state/jobs.sqlite": false, "node/state/jobs.sqlite.required": false}
	seen := make(map[string]bool)
	directories := map[string]bool{".": true}
	for _, entry := range entries {
		if seen[entry.Path] || !validBackupPath(entry.Path) {
			return false
		}
		seen[entry.Path] = true
		if !directories[path.Dir(entry.Path)] {
			return false
		}
		directories[entry.Path] = entry.Directory
		top := strings.SplitN(entry.Path, "/", 2)[0]
		if top != managedReceipt && top != "fixtures" && top != "received" && top != "node" {
			return false
		}
		if entry.Path == "node/state/.ntm-lock" || entry.Path == "node/config/"+initializingMarker || entry.Path == "node/state/jobs.sqlite-journal" || entry.Path == "node/state/jobs.sqlite-wal" || entry.Path == "node/state/jobs.sqlite-shm" {
			return false
		}
		if directory, ok := required[entry.Path]; ok && directory != entry.Directory {
			return false
		}
		if entry.Directory && (entry.Bytes != 0 || entry.SHA256 != "") || !entry.Directory && (entry.Bytes < 0 || !hexDigest(entry.SHA256)) {
			return false
		}
		if entry.Path == "node/state/jobs.sqlite.required" && entry.SHA256 != shaHex([]byte("NTM SQLite state v1\n")) {
			return false
		}
	}
	for name := range required {
		if !seen[name] {
			return false
		}
	}
	return true
}

type backupEntry struct {
	Path      string `json:"path"`
	Directory bool   `json:"directory"`
	Bytes     int64  `json:"bytes"`
	SHA256    string `json:"sha256,omitempty"`
	version   string
}

type backupManifest struct {
	Version    int           `json:"version"`
	SourceRoot string        `json:"source_root"`
	NodeID     string        `json:"node_id"`
	Complete   bool          `json:"complete"`
	Excluded   []string      `json:"excluded"`
	Entries    []backupEntry `json:"entries"`
}

type backupResult struct {
	Files         int    `json:"files"`
	Bytes         int64  `json:"bytes"`
	ArchiveSHA256 string `json:"archive_sha256"`
}

// This is an offline backup of an application-owned managed directory only.
// The shared state lock prevents a cooperating app from starting during it.
// No source bytes, ACLs, ownership or configuration are changed. An incomplete
// output is preserved on error, without a complete manifest; never auto-restore it.
func backupManaged(source, destination string, maximum int64) (backupResult, error) {
	var result backupResult
	if !filepath.IsAbs(source) || !filepath.IsAbs(destination) || filepath.Clean(source) != source || filepath.Clean(destination) != destination || maximum <= 0 || contains(source, destination) {
		return result, errors.New("backup requires canonical absolute source and new external output, with a positive byte limit")
	}
	if _, err := realDirectory(source); err != nil {
		return result, err
	}
	e, err := newExport(exportConfig{ID: "backup", Path: source})
	if err != nil {
		return result, err
	}
	defer e.close()
	info, err := e.dir.Stat()
	if err != nil || !privateWriterDir(e.dir) || !privateMode(info) {
		return result, errors.New("backup source must be a service-owned private directory")
	}
	lock, err := e.openRaw("node/state/.ntm-lock", false)
	if err != nil {
		return result, errors.New("backup requires an existing state lock from a previously started app")
	}
	defer lock.Close()
	if err := lockExistingState(lock); err != nil {
		return result, errors.New("application is running or its offline lock cannot be acquired")
	}
	if info, err := lock.Stat(); err != nil || info.Size() != 0 {
		return result, errors.New("unexpected state lock")
	}
	manifest, err := backupInventory(e, source, maximum)
	if err != nil {
		return result, err
	}
	parentPath := filepath.Dir(destination)
	if _, err := realDirectory(parentPath); err != nil {
		return result, err
	}
	parent, err := os.OpenRoot(parentPath)
	if err != nil {
		return result, err
	}
	defer parent.Close()
	pfd, err := parent.Open(".")
	if err != nil {
		return result, err
	}
	defer pfd.Close()
	pinfo, err := pfd.Stat()
	if err != nil || !privateWriterDir(pfd) || !privateMode(pinfo) {
		return result, errors.New("backup output directory must be private to the service; archive contains secrets")
	}
	output, err := parent.OpenFile(filepath.Base(destination), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return result, err
	}
	defer output.Close()
	archiveHash := sha256.New()
	writer := tar.NewWriter(io.MultiWriter(output, archiveHash))
	// Errors deliberately do not close the tar writer or add a completion marker.
	for _, entry := range manifest.Entries {
		file, err := e.openRaw(entry.Path, entry.Directory)
		if err != nil {
			return result, err
		}
		meta, err := file.Stat()
		if err != nil {
			file.Close()
			return result, err
		}
		header := &tar.Header{Name: "data/" + entry.Path, Mode: 0600, Size: entry.Bytes, Typeflag: tar.TypeReg, ModTime: meta.ModTime(), Format: tar.FormatPAX}
		if entry.Directory {
			header.Typeflag = tar.TypeDir
			header.Mode = 0700
			header.Size = 0
		}
		err = writer.WriteHeader(header)
		if err == nil && !entry.Directory {
			digest := sha256.New()
			var copied int64
			copied, err = io.CopyN(io.MultiWriter(writer, digest), file, entry.Bytes)
			if err == nil && (copied != entry.Bytes || hex.EncodeToString(digest.Sum(nil)) != entry.SHA256) {
				err = errSourceChanged
			}
			result.Files++
			result.Bytes += copied
		}
		file.Close()
		if err != nil {
			return result, err
		}
	}
	// Re-open/re-hash everything under the held root before marking completion.
	checked, err := backupInventory(e, source, maximum)
	if err != nil {
		return result, err
	}
	if !sameBackupInventory(manifest, checked) {
		return result, errSourceChanged
	}
	currentLock, err := e.openRaw("node/state/.ntm-lock", false)
	if err != nil {
		return result, errSourceChanged
	}
	heldLockInfo, heldLockErr := lock.Stat()
	currentLockInfo, currentLockErr := currentLock.Stat()
	currentLock.Close()
	if heldLockErr != nil || currentLockErr != nil || !os.SameFile(heldLockInfo, currentLockInfo) || currentLockInfo.Size() != 0 {
		return result, errSourceChanged
	}
	current, err := os.Lstat(source)
	if err != nil || !os.SameFile(info, current) {
		return result, errSourceChanged
	}
	currentParent, parentErr := os.Lstat(parentPath)
	written, writtenErr := output.Stat()
	linked, linkedErr := parent.Lstat(filepath.Base(destination))
	links, linkErr := linkCount(output)
	if parentErr != nil || !os.SameFile(pinfo, currentParent) || writtenErr != nil || linkedErr != nil || !os.SameFile(written, linked) || linkErr != nil || links != 1 {
		return result, errSourceChanged
	}
	manifest.Complete = true
	raw, err := json.Marshal(manifest)
	if err != nil {
		return result, err
	}
	if len(raw) > backupMaximumManifest {
		return result, errors.New("backup manifest limit exceeded")
	}
	if err = writer.WriteHeader(&tar.Header{Name: backupManifestName, Mode: 0600, Size: int64(len(raw)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
		return result, err
	}
	if _, err = writer.Write(raw); err != nil {
		return result, err
	}
	if err = writer.Close(); err != nil {
		return result, err
	}
	if err = output.Sync(); err != nil {
		return result, err
	}
	if err = output.Close(); err != nil {
		return result, err
	}
	if err = syncDirectory(pfd); err != nil {
		return result, err
	}
	result.ArchiveSHA256 = hex.EncodeToString(archiveHash.Sum(nil))
	return result, nil
}

func sameBackupInventory(a, b backupManifest) bool {
	if a.SourceRoot != b.SourceRoot || a.NodeID != b.NodeID || len(a.Entries) != len(b.Entries) {
		return false
	}
	for i := range a.Entries {
		if a.Entries[i] != b.Entries[i] {
			return false
		}
	}
	return true
}

func backupInventory(e *export, root string, maximum int64) (backupManifest, error) {
	manifest := backupManifest{Version: 1, SourceRoot: root, Excluded: []string{"node/state/.ntm-lock"}}
	var bytesTotal int64
	var walk func(string, int) error
	walk = func(name string, depth int) error {
		if depth > 64 || len(manifest.Entries) >= backupMaximumEntries {
			return errors.New("backup tree limit exceeded")
		}
		if name != "." && !validBackupPath(name) {
			return errors.New("unsupported backup path")
		}
		if name == "node/state/.ntm-lock" {
			return nil
		}
		if name == managedMarker || name == "node/config/"+initializingMarker || name == "node/state/jobs.sqlite-journal" || name == "node/state/jobs.sqlite-wal" || name == "node/state/jobs.sqlite-shm" {
			return errors.New("incomplete initialization or database journal requires recovery before backup")
		}
		meta, err := e.root.Lstat(name)
		if err != nil {
			return err
		}
		if !meta.IsDir() && !meta.Mode().IsRegular() {
			return errPath
		}
		file, err := e.openRaw(name, meta.IsDir())
		if err != nil {
			return err
		}
		defer file.Close()
		actual, err := file.Stat()
		if err != nil || !os.SameFile(meta, actual) {
			return errSourceChanged
		}
		entry := backupEntry{Path: name, Directory: meta.IsDir()}
		if meta.IsDir() {
			if !privateWriterDir(file) || !privateMode(meta) {
				return errors.New("backup directories must remain private to the service")
			}
			entry.version, err = directoryVersion(file)
			if err != nil {
				return err
			}
			if name != "." {
				manifest.Entries = append(manifest.Entries, entry)
			}
			var names []string
			for {
				rows, readErr := file.Readdirnames(64)
				names = append(names, rows...)
				if len(names) > backupMaximumEntries {
					return errors.New("backup directory limit exceeded")
				}
				if errors.Is(readErr, io.EOF) {
					break
				}
				if readErr != nil {
					return readErr
				}
			}
			sort.Strings(names)
			if name == "." && !equalBackupNames(names, []string{managedReceipt, "fixtures", "node", "received"}) {
				return errors.New("backup accepts a completed private managed layout only")
			}
			for _, child := range names {
				if err := walk(path.Join(name, child), depth+1); err != nil {
					return err
				}
			}
			current, err := directoryVersion(file)
			if err != nil || current != entry.version {
				return errSourceChanged
			}
			return nil
		}
		entry.version, entry.Bytes, err = fileVersion(file)
		if err != nil {
			return err
		}
		if entry.Bytes < 0 || entry.Bytes > maximum-bytesTotal {
			return errors.New("backup byte limit exceeded")
		}
		bytesTotal += entry.Bytes
		digest := sha256.New()
		copied, err := io.Copy(digest, io.LimitReader(file, entry.Bytes+1))
		if err != nil {
			return err
		}
		if copied != entry.Bytes {
			return errSourceChanged
		}
		entry.SHA256 = hex.EncodeToString(digest.Sum(nil))
		version, _, err := fileVersion(file)
		if err != nil || version != entry.version {
			return errSourceChanged
		}
		manifest.Entries = append(manifest.Entries, entry)
		return nil
	}
	if err := walk(".", 0); err != nil {
		return manifest, err
	}
	// Validate only private local paths; never open exports named by a saved config.
	configFile, err := e.openRaw("node/config/node.json", false)
	if err != nil {
		return manifest, err
	}
	var cfg config
	err = parseJSON(io.LimitReader(configFile, 128<<10), &cfg)
	configFile.Close()
	if err != nil {
		return manifest, err
	}
	base := filepath.Join(root, "node", "config")
	if !ident.MatchString(cfg.NodeID) || cfg.StateDir != filepath.Join(root, "node", "state") || cfg.AdminHashFile != filepath.Join(base, "admin.hash") || cfg.TLSCert != filepath.Join(base, "tls.pem") || cfg.TLSKey != filepath.Join(base, "tls.key") || cfg.PeerCA != cfg.TLSCert || len(cfg.Exports) != 2 || cfg.Exports[0] != (exportConfig{ID: "fixtures", Path: filepath.Join(root, "fixtures")}) || cfg.Exports[1] != (exportConfig{ID: "received", Path: filepath.Join(root, "received"), Writable: true}) {
		return manifest, errors.New("backup requires the private managed configuration without additional host shares")
	}
	if cfg.Discovery != nil {
		// Discovery is a catalog of external mounts, never a backup source.
		// Do not call cfg.validate/loadConfig: they inspect referenced paths.
		if err := cfg.Discovery.validateMetadata(cfg); err != nil {
			return manifest, err
		}
		for _, mapping := range append(append([]discoveryVolume{}, cfg.Discovery.Volumes...), cfg.Discovery.MountedShares...) {
			if contains(root, mapping.Path) || contains(mapping.Path, root) {
				return manifest, errors.New("backup discovery mounts must be outside private app data")
			}
		}
		if ca := cfg.Discovery.CAFile; ca != "" {
			if ca != filepath.Join(base, "dsm-trust.pem") {
				return manifest, errors.New("backup requires DSM trust material inside private configuration")
			}
			found := false
			for _, entry := range manifest.Entries {
				if entry.Path == "node/config/dsm-trust.pem" && !entry.Directory && entry.Bytes > 0 && entry.Bytes <= 128<<10 {
					found = true
				}
			}
			if !found {
				return manifest, errors.New("backup DSM trust material missing or invalid")
			}
		}
	}
	database, err := e.openRaw("node/state/jobs.sqlite", false)
	if err != nil {
		return manifest, err
	}
	var header [100]byte
	_, err = io.ReadFull(database, header[:])
	database.Close()
	if err != nil || !bytes.Equal(header[:16], []byte("SQLite format 3\x00")) || binary.BigEndian.Uint32(header[68:72]) != databaseAppID || binary.BigEndian.Uint32(header[60:64]) != databaseVersion {
		return manifest, errors.New("backup requires a recognized current database; no recovery or migration is performed")
	}
	manifest.NodeID = cfg.NodeID
	if !validManagedBackupEntries(manifest.Entries) {
		return manifest, errors.New("required managed backup data is missing or invalid")
	}
	return manifest, nil
}

func equalBackupNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
