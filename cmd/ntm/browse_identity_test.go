package main

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func browseRequest(n *node, method, uri, body, header, pin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, uri, strings.NewReader(body))
	r.Header.Set("Origin", n.cfg.Origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(header, pin)
	passwordSession(n.auth, "browse-session")
	r.AddCookie(n.auth.sessionCookie("browse-session", 0))
	w := httptest.NewRecorder()
	n.handler().ServeHTTP(w, r)
	return w
}

func TestBrowsingActionsRejectChangedListedNode(t *testing.T) {
	front, _ := connectionNode(t, "front")
	original, _ := connectionNode(t, "files-node")
	replacement, _ := connectionNode(t, "files-node")
	for _, n := range []*node{original, replacement} {
		if status, err := n.registerPeer(peerRegistration{front.identity, front.identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
		n.getExport("files").cfg.Writable = true
		if err := os.WriteFile(filepath.Join(n.getExport("files").cfg.Path, "selected.txt"), []byte("synthetic file"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if status, err := front.registerPeer(peerRegistration{original.identity, original.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	listed := front.uploadTargetIdentity("files-node")
	if status, err := front.removePeer("files-node", original.identity.Fingerprint, original.cfg.Origin); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := front.registerPeer(peerRegistration{replacement.identity, replacement.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	var forwarded atomic.Int32
	front.peers["files-node"].Transport = uploadCountingTransport{front.peers["files-node"].Transport, &forwarded}
	for _, input := range [][4]string{
		{"GET", "/api/files?node=files-node&share=files&path=.", "", "X-NTM-Source-Identity"},
		{"GET", "/api/search?node=files-node&share=files&path=.&query=selected", "", "X-NTM-Source-Identity"},
		{"GET", "/api/download?node=files-node&share=files&path=selected.txt&source_identity=" + listed, "", "X-NTM-Source-Identity"},
		{"POST", "/api/folders", `{"node":"files-node","share":"files","path":".","name":"wrong-target"}`, "X-NTM-Target-Identity"},
	} {
		w := browseRequest(front, input[0], input[1], input[2], input[3], listed)
		if w.Code != 409 || forwarded.Load() != 0 {
			t.Error("listed node changed but request forwarded", input[1], w.Code, forwarded.Load())
		}
	}
	if _, err := os.Stat(filepath.Join(replacement.getExport("files").cfg.Path, "wrong-target")); !os.IsNotExist(err) {
		t.Error("folder created on replacement", err)
	}
}

func TestBrowsingAcceptsCurrentNodeAndRejectsStaleLocalIdentity(t *testing.T) {
	front, _ := connectionNode(t, "front")
	remote, _ := connectionNode(t, "remote")
	for _, pair := range [][2]*node{{front, remote}, {remote, front}} {
		if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
	}
	remote.getExport("files").cfg.Writable = true
	if err := os.WriteFile(filepath.Join(remote.getExport("files").cfg.Path, "selected.txt"), []byte("verified selected file"), 0600); err != nil {
		t.Fatal(err)
	}
	pin := front.uploadTargetIdentity("remote")
	for _, uri := range []string{"/api/files?node=remote&share=files&path=.", "/api/search?node=remote&share=files&path=.&query=selected", "/api/download?node=remote&share=files&path=selected.txt&source_identity=" + pin} {
		if w := browseRequest(front, "GET", uri, "", "X-NTM-Source-Identity", pin); w.Code != 200 {
			t.Fatal("correct node rejected", uri, w.Code, w.Body.String())
		}
	}
	if w := browseRequest(front, "POST", "/api/folders", `{"node":"remote","share":"files","path":".","name":"pinned-folder"}`, "X-NTM-Target-Identity", pin); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(remote.getExport("files").cfg.Path, "pinned-folder")); err != nil {
		t.Fatal(err)
	}
	if w := browseRequest(front, "GET", "/api/files?node=remote&share=files&path=.", "", "X-NTM-Source-Identity", ""); w.Code != 200 {
		t.Fatal("legacy explicit list request rejected", w.Code)
	}
	if w := browseRequest(front, "GET", "/api/files?node=front&share=files&path=.", "", "X-NTM-Source-Identity", pin); w.Code != 409 {
		t.Fatal("another node pin accepted locally", w.Code)
	}
}

func TestCopyRejectsChangedListedSourceBeforeAnyStateWrite(t *testing.T) {
	receiver, _ := connectionNode(t, "receiver")
	original, _ := connectionNode(t, "source")
	replacement, _ := connectionNode(t, "source")
	if status, err := receiver.registerPeer(peerRegistration{original.identity, original.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	listed := receiver.sourceIdentity("source")
	if status, err := receiver.removePeer("source", original.identity.Fingerprint, original.cfg.Origin); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := receiver.registerPeer(peerRegistration{replacement.identity, replacement.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	receiver.getExport("files").cfg.Writable = true
	before, err := os.ReadDir(receiver.jobs.dir)
	if err != nil {
		t.Fatal(err)
	}
	spec := jobSpec{ID: shaHex([]byte("listed-source-copy")), Source: sourceRef{Node: "source", Share: "files", Path: "selected.txt"}, Target: "receiver", Share: "files", Name: "copy.txt", ExpectedSourceIdentity: listed}
	if _, err := receiver.jobs.submit(spec); !errors.Is(err, errPeerIdentity) {
		t.Fatal("changed source was accepted", err)
	}
	after, err := os.ReadDir(receiver.jobs.dir)
	if err != nil || len(after) != len(before) || len(receiver.jobs.items) != 0 {
		t.Fatal("rejected copy wrote job state", err)
	}
	if _, err := os.Stat(filepath.Join(receiver.getExport("files").cfg.Path, "copy.txt")); !os.IsNotExist(err) {
		t.Fatal("rejected copy wrote destination", err)
	}
}

func TestListedSourceExpectationIsPersistedImmutableAndInherited(t *testing.T) {
	n, item := treeFixture(t)
	item.Spec.ExpectedSourceIdentity = n.uploadTargetIdentity(n.cfg.NodeID)
	n.jobs.active = "held-without-worker"
	queued, err := n.jobs.submit(item.Spec)
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := n.jobs.db.QueryRow("SELECT record FROM jobs WHERE id=?", item.Spec.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	loaded, err := n.jobs.decodeSaved(item.Spec.ID, []byte(raw))
	if err != nil || loaded.Spec.ExpectedSourceIdentity != item.Spec.ExpectedSourceIdentity {
		t.Fatal("lost persisted expectation", err)
	}
	if childTreeSpec(item.Spec, "nested/file").ExpectedSourceIdentity != item.Spec.ExpectedSourceIdentity {
		t.Fatal("folder child lost expected source")
	}
	changed := item.Spec
	changed.ExpectedSourceIdentity = shaHex([]byte("different source"))
	if _, err := n.jobs.submit(changed); err == nil {
		t.Fatal("same ID changed its source expectation")
	}
	queued.Spec.Source.Node = "remote"
	queued.SourceIdentity = shaHex([]byte("inconsistent saved source"))
	encoded, _ := json.Marshal(queued)
	if _, err := n.jobs.decodeSaved(queued.Spec.ID, encoded); err == nil {
		t.Fatal("saved source disagreement accepted")
	}
}
