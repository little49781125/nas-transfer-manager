package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

type backupTarRecord struct {
	header  tar.Header
	content []byte
}

func TestBackupVerificationAcceptsExactEntryLimitAndRejectsOneMore(t *testing.T) {
	root, _ := offlineManagedFixture(t)
	filename := filepath.Join(t.TempDir(), "baseline.tar")
	if err := os.Chmod(filepath.Dir(filename), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := backupManaged(root, filename, 4<<20); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	for _, count := range []int{backupMaximumEntries, backupMaximumEntries + 1} {
		data := rewriteBackupFixture(t, original, func(records *[]backupTarRecord) {
			r := *records
			last := r[len(r)-1]
			var manifest backupManifest
			if err := json.Unmarshal(last.content, &manifest); err != nil {
				t.Fatal(err)
			}
			r = r[:len(r)-1]
			for len(manifest.Entries) < count {
				name := fmt.Sprintf("received/boundary-%05d", len(manifest.Entries))
				manifest.Entries = append(manifest.Entries, backupEntry{Path: name, SHA256: shaHex(nil)})
				r = append(r, backupTarRecord{header: tar.Header{Name: "data/" + name, Mode: 0600, Typeflag: tar.TypeReg, Format: tar.FormatPAX}})
			}
			last.content, _ = json.Marshal(manifest)
			*records = append(r, last)
		})
		file := filepath.Join(t.TempDir(), "boundary.tar")
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		_, err := verifyBackup(file, shaHex(data), 4<<20)
		if count == backupMaximumEntries && err != nil {
			t.Fatal("valid exact limit rejected", err)
		}
		if count > backupMaximumEntries && err == nil {
			t.Fatal("entry limit exceeded without rejection")
		}
	}
}

func rewriteBackupFixture(t *testing.T, original []byte, mutate func(*[]backupTarRecord)) []byte {
	t.Helper()
	var records []backupTarRecord
	reader := tar.NewReader(bytes.NewReader(original))
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, backupTarRecord{*header, content})
	}
	mutate(&records)
	var output bytes.Buffer
	writer := tar.NewWriter(&output)
	for _, record := range records {
		record.header.Size = int64(len(record.content))
		if err := writer.WriteHeader(&record.header); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(record.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func TestBackupVerificationRejectsDamagedIncompleteAndUnsafeArchives(t *testing.T) {
	root, _ := offlineManagedFixture(t)
	originalFile := filepath.Join(t.TempDir(), "good.tar")
	if err := os.Chmod(filepath.Dir(originalFile), 0700); err != nil {
		t.Fatal(err)
	}
	created, err := backupManaged(root, originalFile, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := verifyBackup(originalFile, created.ArchiveSHA256, 4<<20)
	if err != nil || verified != created {
		t.Fatal("valid backup verification failed", err)
	}
	original, err := os.ReadFile(originalFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"wrong-original-hash", "byte-limit", "truncated", "no-terminator", "trailing-zero-block", "trailing-data", "payload-change", "duplicate", "path-traversal", "symlink", "manifest-missing", "manifest-unknown-field", "manifest-incomplete", "manifest-duplicate-field", "manifest-excess", "parent-is-file", "missing-key"} {
		t.Run(scenario, func(t *testing.T) {
			data := bytes.Clone(original)
			maximum := int64(4 << 20)
			switch scenario {
			case "byte-limit":
				maximum = 1
			case "truncated":
				data = data[:len(data)-17]
			case "no-terminator":
				data = data[:len(data)-1024]
			case "trailing-zero-block":
				data = append(data, make([]byte, 512)...)
			case "trailing-data":
				data = append(data, bytes.Repeat([]byte{1}, 512)...)
			case "payload-change", "duplicate", "path-traversal", "symlink", "manifest-missing", "manifest-unknown-field", "manifest-incomplete", "manifest-duplicate-field", "manifest-excess", "parent-is-file", "missing-key":
				data = rewriteBackupFixture(t, data, func(records *[]backupTarRecord) {
					r := *records
					switch scenario {
					case "parent-is-file":
						last := r[len(r)-1]
						var manifest backupManifest
						json.Unmarshal(last.content, &manifest)
						r = r[:len(r)-1]
						for _, name := range []string{"received/not-a-directory", "received/not-a-directory/child"} {
							r = append(r, backupTarRecord{header: tar.Header{Name: "data/" + name, Mode: 0600, Typeflag: tar.TypeReg, Format: tar.FormatPAX}})
							manifest.Entries = append(manifest.Entries, backupEntry{Path: name, SHA256: shaHex(nil)})
						}
						last.content, _ = json.Marshal(manifest)
						r = append(r, last)
					case "manifest-duplicate-field":
						last := &r[len(r)-1]
						last.content = append([]byte("{\"version\":1,"), last.content[1:]...)
					case "manifest-excess":
						var manifest backupManifest
						json.Unmarshal(r[len(r)-1].content, &manifest)
						manifest.Entries = make([]backupEntry, backupMaximumEntries+1)
						r[len(r)-1].content, _ = json.Marshal(manifest)
					case "payload-change":
						for i := range r {
							if r[i].header.Typeflag == tar.TypeReg && len(r[i].content) > 0 {
								r[i].content[0] ^= 1
								break
							}
						}
					case "duplicate":
						r = append(r[:len(r)-1], r[0], r[len(r)-1])
					case "path-traversal":
						r[0].header.Name = "data/../escape"
					case "symlink":
						r[0].header.Typeflag = tar.TypeSymlink
						r[0].header.Linkname = "../../escape"
						r[0].content = nil
					case "manifest-missing":
						r = r[:len(r)-1]
					case "manifest-unknown-field":
						last := &r[len(r)-1]
						last.content = append(last.content[:len(last.content)-1], []byte(",\"unexpected\":true}")...)
					case "manifest-incomplete":
						var manifest backupManifest
						json.Unmarshal(r[len(r)-1].content, &manifest)
						manifest.Complete = false
						r[len(r)-1].content, _ = json.Marshal(manifest)
					case "missing-key":
						var manifest backupManifest
						json.Unmarshal(r[len(r)-1].content, &manifest)
						var entries []backupEntry
						for _, entry := range manifest.Entries {
							if entry.Path != "node/config/tls.key" {
								entries = append(entries, entry)
							}
						}
						manifest.Entries = entries
						var kept []backupTarRecord
						for _, record := range r {
							if record.header.Name != "data/node/config/tls.key" {
								kept = append(kept, record)
							}
						}
						r = kept
						r[len(r)-1].content, _ = json.Marshal(manifest)
					}
					*records = r
				})
			}
			expected := shaHex(data)
			if scenario == "wrong-original-hash" {
				expected = shaHex([]byte("another original archive"))
			}
			file := filepath.Join(t.TempDir(), "altered.tar")
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := verifyBackup(file, expected, maximum); err == nil {
				t.Fatal("unsafe archive accepted")
			}
			after, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(data, after) {
				t.Fatal("verification changed the archive")
			}
		})
	}
}
