package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDestinationReadinessIsReadOnlyAndOptIn(t *testing.T) {
	n, _ := connectionNode(t, "readiness-node")
	e := n.getExport("files")
	e.cfg.Writable = true
	if err := e.initStage(); err != nil {
		t.Fatal(err)
	}
	uri := "/api/files?node=readiness-node&share=files&path=.&page=1"
	request := func(extra string) fileList {
		t.Helper()
		w := browseRequest(n, "GET", uri+extra, "", "X-NTM-Source-Identity", n.uploadTargetIdentity(n.cfg.NodeID))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var result fileList
		if err := parseJSON(strings.NewReader(w.Body.String()), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if request("").Destination != nil {
		t.Fatal("legacy peer response unexpectedly gained a field")
	}
	if got := request("&readiness=1").Destination; got == nil || got.State != "ready" {
		t.Fatal("private destination not ready", got)
	}
	e.cfg.Writable = false
	if got := request("&readiness=1").Destination; got == nil || got.State != "read_only" {
		t.Fatal("RO export became writable", got)
	}
	e.cfg.Writable = true
	stage := filepath.Join(e.cfg.Path, stageDir)
	if err := os.Rename(stage, stage+"-preserved"); err != nil {
		t.Fatal(err)
	}
	if got := request("&readiness=1").Destination; got == nil || got.State != "staging" {
		t.Fatal("missing stage reported ready", got)
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatal("read-only readiness recreated a missing stage", err)
	}
	if err := os.Rename(stage+"-preserved", stage); err != nil {
		t.Fatal(err)
	}
	// Readiness itself must not modify the directory or create probe files.
	before, err := directoryVersion(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	request("&readiness=1")
	after, err := directoryVersion(e.dir)
	if err != nil || before != after {
		t.Fatal("readiness changed directory metadata", err)
	}
	rows, err := os.ReadDir(stage)
	if err != nil || len(rows) != 0 {
		t.Fatal("readiness created stage data", err)
	}
	for _, suffix := range []string{"&readiness=1&readiness=1", "&readiness=yes"} {
		if w := browseRequest(n, "GET", uri+suffix, "", "X-NTM-Source-Identity", ""); w.Code != 400 {
			t.Fatal("malformed option accepted", w.Code)
		}
	}
	unauthenticated := httptest.NewRecorder()
	n.handler().ServeHTTP(unauthenticated, httptest.NewRequest("GET", uri+"&readiness=1", nil))
	if unauthenticated.Code != 401 {
		t.Fatal("anonymous readiness allowed", unauthenticated.Code)
	}
}

func TestDestinationReadinessUsesPinnedPeerAndSameListedDirectory(t *testing.T) {
	front, _ := connectionNode(t, "readiness-front")
	remote, _ := connectionNode(t, "readiness-remote")
	for _, pair := range [][2]*node{{front, remote}, {remote, front}} {
		if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
	}
	e := remote.getExport("files")
	e.cfg.Writable = true
	if err := e.initStage(); err != nil {
		t.Fatal(err)
	}
	var forwarded atomic.Int32
	front.peers[remote.cfg.NodeID].Transport = uploadCountingTransport{front.peers[remote.cfg.NodeID].Transport, &forwarded}
	uri := "/api/files?node=readiness-remote&share=files&path=.&page=1&readiness=1"
	if w := browseRequest(front, "GET", uri, "", "X-NTM-Source-Identity", shaHex([]byte("stale identity"))); w.Code != 409 || forwarded.Load() != 0 {
		t.Fatal("stale identity reached peer", w.Code, forwarded.Load())
	}
	w := browseRequest(front, "GET", uri, "", "X-NTM-Source-Identity", front.uploadTargetIdentity(remote.cfg.NodeID))
	var result fileList
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Destination == nil || result.Destination.State != "ready" {
		t.Fatal("remote readiness was not forwarded", w.Code, w.Body.String())
	}
	other, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if e.destinationReadiness(context.Background(), ".", other).State == "ready" {
		t.Fatal("snapshot was not bound to its listed directory")
	}
	e.revoked.Store(true)
	if e.destinationReadiness(context.Background(), ".", e.dir).State != "unavailable" {
		t.Fatal("revoked export was ready")
	}
	e.revoked.Store(false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if e.destinationReadiness(ctx, ".", e.dir).State != "unavailable" {
		t.Fatal("cancelled check was ready")
	}
}
