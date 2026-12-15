package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestModificationTimeUsesOpenFileHandle(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "original")
	file, err := openMetadataTestFile(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Write([]byte("synthetic held file")); err != nil {
		t.Fatal(err)
	}
	held := filepath.Join(dir, "held")
	if err := os.Rename(name, held); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("preserve replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	expected := time.Unix(1700000000, 123456700).UTC()
	if err := preserveModificationTime(file, expected); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("changed a replacement path")
	}
	if err := verifyModificationTime(file, expected); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	actual, err := os.Stat(held)
	if err != nil || !actual.ModTime().Equal(expected) {
		t.Fatal("timestamp changed after handle close", err)
	}
	if err := preserveModificationTime(file, expected); err == nil {
		t.Fatal("accepted a closed handle")
	}
	if err := preserveModificationTime(file, time.Time{}); err == nil {
		t.Fatal("accepted missing source time")
	}
}

func TestResumeMetadataRequiresContentAndKnownModificationTime(t *testing.T) {
	meta := fileMeta{Size: 3, Version: shaHex([]byte("version")), SHA256: shaHex([]byte("abc")), Modified: time.Unix(1700000000, 123456700).UTC()}
	legacy := meta
	legacy.Modified = time.Time{}
	if !matchesResumeMeta(legacy, meta) {
		t.Fatal("could not upgrade legacy metadata")
	}
	changed := meta
	changed.Modified = changed.Modified.Add(time.Second)
	if matchesResumeMeta(meta, changed) {
		t.Fatal("ignored changed modification time")
	}
	changed = meta
	changed.Version = shaHex([]byte("other version"))
	if matchesResumeMeta(legacy, changed) {
		t.Fatal("ignored legacy source identity change")
	}
	changed = meta
	changed.SHA256 = shaHex([]byte("xyz"))
	if matchesResumeMeta(legacy, changed) {
		t.Fatal("ignored legacy content change")
	}
}
