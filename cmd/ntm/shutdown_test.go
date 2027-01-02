package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestStoppingPeerRemainsABoundedReconnectableFailure(t *testing.T) {
	receiver, _ := connectionNode(t, "receiver")
	source, _ := connectionNode(t, "source")
	for _, pair := range [][2]*node{{receiver, source}, {source, receiver}} {
		if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
	}
	source.beginShutdown()
	ref := sourceRef{Node: "source", Share: "files", Path: "shutdown.bin"}
	identity := receiver.sourceIdentity("source")
	_, metaErr := receiver.sourceMeta(context.Background(), ref, identity)
	_, chunkErr := receiver.sourceChunk(context.Background(), ref, fileMeta{Size: chunkSize, Version: shaHex([]byte("version"))}, 0, identity)
	_, treeErr := receiver.sourceTree(context.Background(), ref, identity)
	for _, err := range []error{metaErr, chunkErr, treeErr} {
		if !errors.Is(err, errPeerUnavailable) {
			t.Fatal("graceful peer shutdown became a terminal transfer error", err)
		}
	}
	response, err := receiver.requestPinned(context.Background(), "source", "GET", "/peer/jobs", nil, nil, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 503 || response.Header.Get("Retry-After") != "2" {
		t.Fatal("missing transient shutdown response")
	}
}

func TestShutdownDrainsPendingStatesAtomicallyAndRejectsNewAPIRequests(t *testing.T) {
	s, ids := copyBatchFixture(t)
	n := s.node
	n.beginShutdown()
	for _, route := range []string{"/api/nodes", "/api/jobs", "/peer/jobs", "/api/login"} {
		request := httptest.NewRequest("POST", route, nil)
		response := httptest.NewRecorder()
		n.handler().ServeHTTP(response, request)
		if response.Code != 503 {
			t.Fatal("request admitted during shutdown", route, response.Code)
		}
	}
	if err := s.drain(); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids[:3] {
		var raw string
		if err := s.db.QueryRow("SELECT record FROM jobs WHERE id=?", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var item job
		if json.Unmarshal([]byte(raw), &item) != nil || item.State != "paused" || s.items[id].State != "paused" {
			t.Fatal("pending state not persisted")
		}
	}
	if s.items[ids[3]].State != "complete" {
		t.Fatal("completion changed")
	}
	if _, err := s.command(ids[0], "resume"); err == nil {
		t.Fatal("shutdown store accepted a resume")
	}
	if err := s.drain(); err != nil {
		t.Fatal("repeat drain is not idempotent", err)
	}
}

func TestShutdownPendingStateFailurePreservesDatabaseAndDoesNotRestartWork(t *testing.T) {
	s, ids := copyBatchFixture(t)
	if _, err := s.db.Exec("CREATE TRIGGER reject_shutdown BEFORE UPDATE ON jobs WHEN NEW.id='" + ids[1] + "' BEGIN SELECT RAISE(ABORT, 'synthetic shutdown failure'); END"); err != nil {
		t.Fatal(err)
	}
	if err := s.drain(); err == nil || !s.closed {
		t.Fatal("shutdown save failure was hidden", err)
	}
	for _, id := range ids[:2] {
		var raw string
		if err := s.db.QueryRow("SELECT record FROM jobs WHERE id=?", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var item job
		if json.Unmarshal([]byte(raw), &item) != nil || item.State != "queued" || s.items[id].State != "queued" {
			t.Fatal("partial shutdown transaction was applied")
		}
	}
}

func TestShutdownPausesIncompleteUploadWithoutChangingItsCheckpoint(t *testing.T) {
	n := uploadFixture(t)
	data := []byte("synthetic upload at shutdown")
	input := uploadInput(n, "shutdown-upload.bin", data)
	item, err := n.jobs.beginUpload(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := filepath.Join(n.jobs.dir, item.Spec.ID, "chunks")
	before, err := os.ReadFile(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.jobs.drain(); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := n.jobs.db.QueryRow("SELECT record FROM jobs WHERE id=?", item.Spec.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var saved job
	if json.Unmarshal([]byte(raw), &saved) != nil || saved.State != "paused" || !saved.Spec.Upload {
		t.Fatal("upload was not left resumable")
	}
	after, err := os.ReadFile(checkpoint)
	if err != nil || string(before) != string(after) {
		t.Fatal("upload checkpoint changed", err)
	}
}

func TestGracefulShutdownCancelsActiveCopyAndPreservesQueuedCopyAcrossRestart(t *testing.T) {
	receiver, server := connectionNode(t, "receiver")
	source, sourceServer := connectionNode(t, "source")
	for _, pair := range [][2]*node{{receiver, source}, {source, receiver}} {
		if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
	}
	data := make([]byte, 32*chunkSize)
	for i := range data {
		data[i] = byte(i % 251)
	}
	if err := os.WriteFile(filepath.Join(source.getExport("files").cfg.Path, "shutdown.bin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	target := receiver.getExport("files")
	target.cfg.Writable = true
	if err := target.initStage(); err != nil {
		t.Fatal(err)
	}
	// Persist the writable configuration for the real server restart below.
	cfg := receiver.cfg
	cfg.Exports[0].Writable = true
	settings := filepath.Join(filepath.Dir(cfg.StateDir), "restart.json")
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(settings, raw, 0600); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var once sync.Once
	var block atomic.Bool
	block.Store(true)
	original := sourceServer.Config.Handler
	sourceServer.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if block.Load() && r.URL.Path == "/peer/source/range" && r.URL.Query().Get("offset") == fmt.Sprint(16*chunkSize) {
			once.Do(func() { close(entered) })
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
		}
		original.ServeHTTP(w, r)
	})
	first := jobSpec{ID: shaHex([]byte("shutdown-active")), Source: sourceRef{Node: "source", Share: "files", Path: "shutdown.bin"}, Target: "receiver", Share: "files", Name: "active.bin"}
	second := first
	second.ID = shaHex([]byte("shutdown-queued"))
	second.Name = "queued.bin"
	if _, err := receiver.jobs.submit(first); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("copy did not reach durable first chunk")
	}
	if _, err := receiver.jobs.submit(second); err != nil {
		t.Fatal(err)
	}
	if err := receiver.shutdownHTTP(server.Config, time.Second); err != nil {
		t.Fatal(err)
	}
	for _, item := range receiver.jobs.list() {
		if item.State != "paused" {
			t.Fatal("shutdown advanced queue", item.State)
		}
	}
	if _, err := os.Stat(filepath.Join(target.cfg.Path, "active.bin")); !os.IsNotExist(err) {
		t.Fatal("partial copy was published", err)
	}
	if _, err := os.Stat(filepath.Join(target.cfg.Path, "queued.bin")); !os.IsNotExist(err) {
		t.Fatal("queued copy started", err)
	}
	targetPath := target.cfg.Path
	receiver.close()
	block.Store(false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serveWithContext(ctx, settings) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(7 * time.Second):
			t.Error("restarted server did not stop")
		}
	})
	var restored []job
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := source.peerJSON(context.Background(), "receiver", "GET", "/peer/jobs", nil, &restored)
		if err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatal("restart failed", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("restart not ready", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(restored) != 2 {
		t.Fatal("saved queue disappeared")
	}
	for _, item := range restored {
		if item.State != "paused" || item.Spec.ID == first.ID && item.Done != 16*chunkSize {
			t.Fatal("wrong recovery position", item.State, item.Done)
		}
	}
	var result job
	if err := source.peerJSON(context.Background(), "receiver", "POST", "/peer/jobs/action", jobAction{ID: first.ID, Action: "resume"}, &result); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		if err := source.peerJSON(context.Background(), "receiver", "GET", "/peer/jobs", nil, &restored); err != nil {
			t.Fatal(err)
		}
		complete := false
		for _, item := range restored {
			if item.Spec.ID == second.ID && item.State != "paused" {
				t.Fatal("queued job resumed without user action")
			}
			if item.Spec.ID == first.ID {
				if item.State == "failed" {
					t.Fatal("resume failed", item.Reason)
				}
				if item.State == "complete" {
					result = item
					complete = true
				}
			}
		}
		if complete {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("resume did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if result.ResumedAt != 16*chunkSize || result.Meta.SHA256 != shaHex(data) {
		t.Fatal("wrong resumed copy")
	}
	actual, err := os.ReadFile(filepath.Join(targetPath, "active.bin"))
	if err != nil || shaHex(actual) != shaHex(data) {
		t.Fatal("content changed", err)
	}
}

func TestShutdownClosesHTTPRequestsAfterGrace(t *testing.T) {
	s, _ := copyBatchFixture(t)
	entered := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-r.Context().Done() }))
	defer server.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		response, err := server.Client().Get(server.URL)
		if err == nil {
			io.Copy(io.Discard, response.Body)
			response.Body.Close()
		}
	}()
	<-entered
	if err := s.node.shutdownHTTP(server.Config, 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("forced HTTP close did not cancel client")
	}
}
