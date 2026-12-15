package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCopyReceiverChecksumPersistsWithoutChangingLegacyHistory(t *testing.T) {
	n := databaseNode(t)
	data := append(make([]byte, (1<<20)+17), []byte("distinct synthetic tail")...)
	if err := os.WriteFile(filepath.Join(n.exports["received"].cfg.Path, "source.bin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	spec := jobSpec{ID: shaHex([]byte("independent receiver checksum")), Target: n.cfg.NodeID, Share: "received", Name: "copy.bin",
		Source: sourceRef{Node: n.cfg.NodeID, Share: "received", Path: "source.bin"}}
	if _, err := s.submit(spec); err != nil {
		s.close()
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	var completed job
	for time.Now().Before(deadline) {
		for _, item := range s.list() {
			if item.Spec.ID == spec.ID && (item.State == "complete" || item.State == "failed") {
				completed = item
			}
		}
		if completed.State != "" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if completed.State != "complete" || completed.ReceivedSHA256 != shaHex(data) || completed.ReceivedSHA256 != completed.Meta.SHA256 {
		s.close()
		t.Fatal("receiver did not retain its actual complete-file checksum", completed.State, completed.Reason)
	}
	legacy := completed
	legacy.Spec.ID, legacy.Spec.Name, legacy.ReceivedSHA256 = shaHex([]byte("legacy completed receipt")), "old-copy.bin", ""
	if err := s.save(legacy); err != nil {
		s.close()
		t.Fatal(err)
	}
	rawBefore := map[string]string{}
	for _, id := range []string{spec.ID, legacy.Spec.ID} {
		var value string
		if err := s.db.QueryRow("SELECT record FROM jobs WHERE id=?", id).Scan(&value); err != nil {
			s.close()
			t.Fatal(err)
		}
		rawBefore[id] = value
	}
	s.close()
	s, err = openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if s.items[spec.ID].ReceivedSHA256 != shaHex(data) || s.items[legacy.Spec.ID].ReceivedSHA256 != "" {
		t.Fatal("receiver checksum was lost or invented for an old record")
	}
	for id, before := range rawBefore {
		var after string
		if err := s.db.QueryRow("SELECT record FROM jobs WHERE id=?", id).Scan(&after); err != nil || before != after {
			t.Fatal("startup rewrote completed history", err)
		}
	}
	actual, err := os.ReadFile(filepath.Join(n.exports["received"].cfg.Path, "copy.bin"))
	if err != nil || shaHex(actual) != completed.ReceivedSHA256 {
		t.Fatal("receipt differs from independently read destination", err)
	}
}

func TestSavedReceiverChecksumCannotClaimUnverifiedCompletion(t *testing.T) {
	n := databaseNode(t)
	s := &jobStore{node: n}
	item := legacyJob()
	item.State = "complete"
	item.Meta = fileMeta{Version: shaHex([]byte("version")), SHA256: shaHex([]byte("source")), Size: 23}
	item.Done, item.ReceivedSHA256 = item.Meta.Size, item.Meta.SHA256
	decode := func(value job) error {
		raw, _ := json.Marshal(value)
		_, err := s.decodeSaved(value.Spec.ID, raw)
		return err
	}
	if err := decode(item); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"mismatch", "partial", "folder", "unknown_source", "invalid"} {
		bad := item
		switch change {
		case "mismatch":
			bad.ReceivedSHA256 = shaHex([]byte("different destination"))
		case "partial":
			bad.Done--
		case "folder":
			bad.Spec.Directory = true
		case "unknown_source":
			bad.Meta.Version = ""
		case "invalid":
			bad.ReceivedSHA256 = "not a SHA256"
		}
		if err := decode(bad); err == nil {
			t.Fatal("accepted invalid completion receipt", change)
		}
	}
	item.State, item.ReceivedSHA256 = "failed", shaHex([]byte("mismatched full destination"))
	if err := decode(item); err != nil {
		t.Fatal("lost a failed full-file mismatch diagnostic", err)
	}
	item.State, item.ReceivedSHA256 = "complete", ""
	if err := decode(item); err != nil {
		t.Fatal("legacy copy history was rejected", err)
	}
}
