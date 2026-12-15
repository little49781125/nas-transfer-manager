package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// Complete and verify the archive before emitting any secret-bearing bytes.
// Deployment may supply a bounded RAM tmpfs as TMPDIR and mount source read-only.
// The caller must separately preserve stderr, exit status and the original SHA;
// a partial stdout stream alone is never a successful backup.
func backupManagedStream(source, temporaryParent string, maximum int64, output io.Writer) (result backupResult, returnedError error) {
	if !filepath.IsAbs(source) || filepath.Clean(source) != source || !filepath.IsAbs(temporaryParent) || filepath.Clean(temporaryParent) != temporaryParent || contains(source, temporaryParent) || maximum <= 0 {
		return result, errors.New("backup stream requires an external canonical temporary directory and positive byte limit")
	}
	if _, err := realDirectory(temporaryParent); err != nil {
		return result, err
	}
	directory, err := os.MkdirTemp(temporaryParent, "ntm-backup-stream-")
	if err != nil {
		return result, err
	}
	// Only the two exact objects made by this invocation are removed. Unknown
	// entries are preserved; never recursively delete a caller's directory.
	archive := filepath.Join(directory, "archive.tar")
	defer func() {
		archiveErr := os.Remove(archive)
		directoryErr := os.Remove(directory)
		if archiveErr != nil && !os.IsNotExist(archiveErr) || directoryErr != nil {
			returnedError = errors.Join(returnedError, errors.New("backup stream temporary cleanup failed; preserve the receiving file but do not accept the backup"))
		}
	}()
	result, err = backupManaged(source, archive, maximum)
	if err != nil {
		return result, err
	}
	if _, err := verifyBackup(archive, result.ArchiveSHA256, maximum); err != nil {
		return result, err
	}
	e, err := newExport(exportConfig{ID: "backup-stream", Path: directory})
	if err != nil {
		return result, err
	}
	defer e.close()
	file, err := e.openRaw("archive.tar", false)
	if err != nil {
		return result, err
	}
	defer file.Close()
	before, err := file.Stat()
	if err != nil || !before.Mode().IsRegular() {
		return result, errors.New("backup stream archive is not a regular file")
	}
	digest := sha256.New()
	written, err := io.Copy(io.MultiWriter(output, digest), file)
	if err != nil {
		return result, err
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || written != before.Size() || hex.EncodeToString(digest.Sum(nil)) != result.ArchiveSHA256 {
		return result, errSourceChanged
	}
	return result, nil
}
