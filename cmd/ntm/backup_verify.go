package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
)

// Bound entry counts before decoding the whole manifest. A small JSON document
// containing millions of empty objects must not allocate an unbounded slice.
func readBackupManifest(input io.Reader) (backupManifest, error) {
	var manifest backupManifest
	decoder := json.NewDecoder(input)
	decoder.DisallowUnknownFields()
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return manifest, errors.New("invalid manifest object")
	}
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return manifest, err
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return manifest, errors.New("duplicate manifest field")
		}
		seen[key] = true
		switch key {
		case "version":
			err = decoder.Decode(&manifest.Version)
		case "source_root":
			err = decoder.Decode(&manifest.SourceRoot)
		case "node_id":
			err = decoder.Decode(&manifest.NodeID)
		case "complete":
			err = decoder.Decode(&manifest.Complete)
		case "excluded", "entries":
			var start json.Token
			start, err = decoder.Token()
			if err != nil || start != json.Delim('[') {
				return manifest, errors.New("invalid manifest array")
			}
			for decoder.More() {
				if key == "excluded" {
					if len(manifest.Excluded) >= 1 {
						return manifest, errors.New("excessive exclusions")
					}
					var value string
					err = decoder.Decode(&value)
					manifest.Excluded = append(manifest.Excluded, value)
				} else {
					if len(manifest.Entries) >= backupMaximumEntries {
						return manifest, errors.New("excessive manifest entries")
					}
					var entry backupEntry
					err = decoder.Decode(&entry)
					manifest.Entries = append(manifest.Entries, entry)
				}
				if err != nil {
					return manifest, err
				}
			}
			_, err = decoder.Token()
		default:
			return manifest, errors.New("unknown manifest field")
		}
		if err != nil {
			return manifest, err
		}
	}
	if _, err = decoder.Token(); err != nil {
		return manifest, err
	}
	if err = decoder.Decode(new(any)); err != io.EOF {
		return manifest, errors.New("unexpected manifest suffix")
	}
	if len(seen) != 6 {
		return manifest, errors.New("manifest fields missing")
	}
	return manifest, nil
}

// Verification never extracts data or changes any source/destination file.
// The expected whole-file digest must be retained outside the archive: embedded
// hashes alone cannot authenticate an archive modified together with its manifest.
func verifyBackup(filename, expected string, maximum int64) (backupResult, error) {
	var result backupResult
	if !filepath.IsAbs(filename) || filepath.Clean(filename) != filename || !hexDigest(expected) || maximum <= 0 || maximum > 1<<50 {
		return result, errors.New("verification requires an absolute file, original SHA-256 and positive byte limit up to 1PiB")
	}
	if _, err := realDirectory(filepath.Dir(filename)); err != nil {
		return result, err
	}
	e, err := newExport(exportConfig{ID: "verify", Path: filepath.Dir(filename)})
	if err != nil {
		return result, err
	}
	defer e.close()
	file, err := e.openRaw(filepath.Base(filename), false)
	if err != nil {
		return result, err
	}
	defer file.Close()
	version, size, err := fileVersion(file)
	if err != nil || size < 1024 || size%512 != 0 || size > maximum+backupMaximumEntries*16384+backupMaximumManifest+1024 {
		return result, errors.New("invalid or oversized backup archive")
	}
	// archive/tar also accepts physical EOF without both terminator blocks. A
	// completed archive from our writer always ends in exactly two zero blocks.
	var terminator [1024]byte
	if _, err := file.ReadAt(terminator[:], size-1024); err != nil || terminator != [1024]byte{} {
		return result, errors.New("backup terminator missing")
	}
	digest := sha256.New()
	reader := tar.NewReader(io.TeeReader(file, digest))
	seen := make(map[string]bool)
	var actual []backupEntry
	var manifest backupManifest
	complete := false
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return result, err
		}
		if complete || seen[header.Name] {
			return result, errors.New("duplicate or excessive backup entry")
		}
		seen[header.Name] = true
		if header.Typeflag != tar.TypeDir && header.Typeflag != tar.TypeReg || header.Linkname != "" || header.Uid != 0 || header.Gid != 0 || header.Uname != "" || header.Gname != "" || len(header.Xattrs) != 0 {
			return result, errors.New("unsupported backup entry type or ownership")
		}
		for key := range header.PAXRecords {
			if key != "path" && key != "mtime" {
				return result, errors.New("unsupported backup metadata")
			}
		}
		if header.Name == backupManifestName {
			if header.Typeflag != tar.TypeReg || header.Mode != 0600 || header.Size <= 0 || header.Size > backupMaximumManifest {
				return result, errors.New("invalid backup manifest")
			}
			manifest, err = readBackupManifest(io.LimitReader(reader, backupMaximumManifest+1))
			if err != nil {
				return result, err
			}
			complete = true
			continue
		}
		if len(actual) >= backupMaximumEntries {
			return result, errors.New("excessive backup entries")
		}
		if !bytes.HasPrefix([]byte(header.Name), []byte("data/")) {
			return result, errors.New("backup entry is outside its data root")
		}
		name := header.Name[len("data/"):]
		if !validBackupPath(name) || name == "node/state/.ntm-lock" {
			return result, errors.New("unsafe backup entry path")
		}
		if parent := path.Dir(name); parent != "." && !seen["data/"+parent] {
			return result, errors.New("backup parent directory missing")
		}
		entry := backupEntry{Path: name, Directory: header.Typeflag == tar.TypeDir, Bytes: header.Size}
		if entry.Directory {
			if header.Size != 0 || header.Mode != 0700 {
				return result, errors.New("invalid backup directory")
			}
		} else {
			if header.Size < 0 || header.Size > maximum-result.Bytes || header.Mode != 0600 {
				return result, errors.New("backup byte limit or mode violation")
			}
			hash := sha256.New()
			copied, err := io.Copy(hash, reader)
			if err != nil {
				return result, err
			}
			if copied != header.Size {
				return result, io.ErrUnexpectedEOF
			}
			entry.SHA256 = hex.EncodeToString(hash.Sum(nil))
			result.Files++
			result.Bytes += copied
		}
		actual = append(actual, entry)
	}
	position, err := file.Seek(0, io.SeekCurrent)
	if err != nil || position != size {
		return result, errors.New("unexpected bytes after backup terminator")
	}
	if !complete || manifest.Version != 1 || !manifest.Complete || manifest.SourceRoot == "" || len(manifest.SourceRoot) > 4096 || !ident.MatchString(manifest.NodeID) || !equalBackupNames(manifest.Excluded, []string{"node/state/.ntm-lock"}) || len(actual) != len(manifest.Entries) {
		return result, errors.New("incomplete or invalid backup manifest")
	}
	for i := range actual {
		if actual[i] != manifest.Entries[i] {
			return result, errors.New("backup content does not match manifest")
		}
	}
	if !validManagedBackupEntries(actual) {
		return result, errors.New("required managed backup data missing or invalid")
	}
	result.ArchiveSHA256 = hex.EncodeToString(digest.Sum(nil))
	endVersion, _, err := fileVersion(file)
	meta, statErr := file.Stat()
	linked, linkErr := e.root.Lstat(filepath.Base(filename))
	if err != nil || version != endVersion || statErr != nil || linkErr != nil || !os.SameFile(meta, linked) || result.ArchiveSHA256 != expected {
		return result, errors.New("backup changed or original SHA-256 does not match")
	}
	return result, nil
}
