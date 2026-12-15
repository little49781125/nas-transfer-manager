package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestQueuedCopiesUseRegistrationOrderAndIgnorePausedUploads(t *testing.T) {
	base := time.Unix(1700000000, 0)
	s := &jobStore{items: map[string]job{
		"later":  {State: "queued", Updated: base.Add(time.Second)},
		"first":  {State: "queued", Updated: base},
		"paused": {State: "paused", Updated: base.Add(-time.Hour)},
		"upload": {Spec: jobSpec{Upload: true}, State: "queued", Updated: base.Add(-time.Hour)},
	}}
	if got := s.nextQueuedLocked(); got != "first" {
		t.Fatal("not FIFO", got)
	}
	item := s.items["first"]
	item.State = "running"
	s.items["first"] = item
	if got := s.nextQueuedLocked(); got != "later" {
		t.Fatal("paused/upload work entered the queue", got)
	}
}

func TestInvalidQueuedCopyDoesNotStallFollowingValidCopy(t *testing.T) {
	n := databaseNode(t)
	store, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	n.jobs = store
	defer store.close()
	root := n.getExport("received").cfg.Path
	if err := os.WriteFile(filepath.Join(root, "source.txt"), []byte("FIFO synthetic source"), 0600); err != nil {
		t.Fatal(err)
	}
	parent, identity, err := n.getExport("received").targetDirectory(".", "")
	if err != nil {
		t.Fatal(err)
	}
	parent.Close()
	first := legacyJob()
	first.Spec.ID = shaHex([]byte("unavailable first"))
	first.Spec.Source.Node = "removed-peer"
	first.State = "queued"
	first.TargetIdentity = identity
	first.Updated = time.Unix(1700000000, 0)
	second := legacyJob()
	second.Spec.ID = shaHex([]byte("valid second"))
	second.Spec.Name = "queue-copy.txt"
	second.State = "queued"
	second.TargetIdentity = identity
	second.Updated = first.Updated.Add(time.Second)
	if err := os.Mkdir(filepath.Join(store.dir, second.Spec.ID), 0700); err != nil {
		t.Fatal(err)
	}
	for _, item := range []job{first, second} {
		if err := store.save(item); err != nil {
			t.Fatal(err)
		}
		store.items[item.Spec.ID] = item
	}
	store.mu.Lock()
	store.advanceQueueLocked()
	store.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for {
		store.mu.Lock()
		state := store.items[second.Spec.ID].State
		reason := store.items[second.Spec.ID].Reason
		store.mu.Unlock()
		if state == "complete" {
			break
		}
		if state == "failed" || time.Now().After(deadline) {
			t.Fatal("valid queued copy did not finish", state, reason)
		}
		time.Sleep(time.Millisecond)
	}
	store.mu.Lock()
	failed := store.items[first.Spec.ID]
	store.mu.Unlock()
	if failed.State != "failed" || failed.Reason == "" {
		t.Fatal("unavailable item was not recorded")
	}
	actual, err := os.ReadFile(filepath.Join(root, "queue-copy.txt"))
	if err != nil || string(actual) != "FIFO synthetic source" {
		t.Fatal("queued copy content", err)
	}
}

func TestCopyPinnedTargetRejectsChangedRegistrationWithoutForwarding(t *testing.T) {
	a, _ := connectionNode(t, "copy-a")
	b, _ := connectionNode(t, "copy-b")
	if status, err := a.registerPeer(peerRegistration{b.identity, b.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	oldPin := a.uploadTargetIdentity(b.cfg.NodeID)
	var calls atomic.Int32
	a.peerMu.Lock()
	a.peers[b.cfg.NodeID].Transport = uploadCountingTransport{a.peers[b.cfg.NodeID].Transport, &calls}
	changed := a.peerInfo[b.cfg.NodeID]
	changed.Fingerprint = strings.Repeat("f", 64)
	a.peerInfo[b.cfg.NodeID] = changed
	a.peerMu.Unlock()
	body, err := json.Marshal(jobSpec{Source: sourceRef{Node: a.cfg.NodeID, Share: "files", Path: "chosen.txt"}, Target: b.cfg.NodeID, Share: "files"})
	if err != nil {
		t.Fatal(err)
	}
	session := passwordSession(a.auth, "copy-test")
	r := httptest.NewRequest("POST", "/api/jobs", bytes.NewReader(body))
	for _, cookie := range session.Cookies() {
		r.AddCookie(cookie)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", a.cfg.Origin)
	r.Header.Set("X-NTM-Target-Identity", oldPin)
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, r)
	if w.Code != 409 || calls.Load() != 0 {
		t.Fatal("stale target copy was forwarded", w.Code, calls.Load())
	}
}
