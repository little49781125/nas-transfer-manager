package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
)

func copyBatchFixture(t *testing.T) (*jobStore, []string) {
	t.Helper()
	n := databaseNode(t)
	s, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	n.jobs = s
	t.Cleanup(s.close)
	ids := []string{}
	for index, state := range []string{"queued", "queued", "paused", "complete"} {
		item := legacyJob()
		// Adjacent fixture inserts may share a wall-clock tick on Windows.
		item.Spec.ID = shaHex([]byte("batch-fixture/" + strconv.Itoa(index) + "/" + state))
		item.State = state
		if err := s.save(item); err != nil {
			t.Fatal(err)
		}
		s.items[item.Spec.ID] = item
		ids = append(ids, item.Spec.ID)
	}
	return s, ids
}

func TestCopyBatchPauseCommitsBeforeCancellingActive(t *testing.T) {
	s, ids := copyBatchFixture(t)
	s.active = ids[3] // A worker may already have saved its completion.
	called := false
	s.cancel = func() {
		var raw string
		if err := s.db.QueryRow("SELECT record FROM jobs WHERE id=?", ids[0]).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var item job
		if json.Unmarshal([]byte(raw), &item) != nil || item.State != "paused" {
			t.Fatal("cancellation preceded durable pause")
		}
		called = true
	}
	result, err := s.commandCopies(copyBatchAction{IDs: ids, Action: "pause"})
	if err != nil || result.Changed != 2 || result.Skipped != 1 || !result.CancellationAsked || !called {
		t.Fatal(result, err, called)
	}
	if s.items[ids[3]].State != "complete" {
		t.Fatal("completed worker state was overwritten")
	}
	s.cancel = nil
}

func TestCopyBatchRejectsInvalidIDsAndUploadsWithoutPartialChanges(t *testing.T) {
	s, ids := copyBatchFixture(t)
	upload := s.items[ids[2]]
	upload.Spec.Upload = true
	s.items[ids[2]] = upload
	for _, input := range []copyBatchAction{
		{IDs: []string{ids[0], ids[0]}, Action: "pause"},
		{IDs: []string{ids[0], shaHex([]byte("unknown"))}, Action: "pause"},
		{IDs: []string{ids[0], ids[2]}, Action: "pause"},
		{IDs: ids, Action: "delete"}, {IDs: []string{}, Action: "resume"},
	} {
		if _, err := s.commandCopies(input); err == nil {
			t.Fatal("accepted invalid batch", input)
		}
		if s.items[ids[0]].State != "queued" || s.closed {
			t.Fatal("invalid request changed state")
		}
	}
}

func TestCopyBatchPersistenceFailureRollsBackAndStopsQueue(t *testing.T) {
	s, ids := copyBatchFixture(t)
	if _, err := s.db.Exec("CREATE TRIGGER reject_second BEFORE UPDATE ON jobs WHEN NEW.id='" + ids[1] + "' BEGIN SELECT RAISE(ABORT, 'synthetic save failure'); END"); err != nil {
		t.Fatal(err)
	}
	cancelled := false
	s.cancel = func() { cancelled = true }
	if _, err := s.commandCopies(copyBatchAction{IDs: ids[:2], Action: "pause"}); err == nil || !s.closed || !cancelled {
		t.Fatal("database failure did not stop work", err)
	}
	for _, id := range ids[:2] {
		var raw string
		if err := s.db.QueryRow("SELECT record FROM jobs WHERE id=?", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var item job
		if json.Unmarshal([]byte(raw), &item) != nil || item.State != "queued" || s.items[id].State != "queued" {
			t.Fatal("partial update escaped rollback")
		}
	}
}

func TestCopyBatchMissingSavedRowStopsQueue(t *testing.T) {
	s, ids := copyBatchFixture(t)
	if _, err := s.db.Exec("DELETE FROM jobs WHERE id=?", ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.commandCopies(copyBatchAction{IDs: ids[:2], Action: "pause"}); err == nil || !s.closed || s.items[ids[0]].State != "queued" {
		t.Fatal("missing row was silently recreated", err)
	}
}

func TestCopyBatchResumeQueuesOnlyPausedInRequestedOrder(t *testing.T) {
	s, ids := copyBatchFixture(t)
	if _, err := s.commandCopies(copyBatchAction{IDs: ids[:2], Action: "pause"}); err != nil {
		t.Fatal(err)
	}
	s.active = "another-worker" // Prevent test records from executing.
	order := []string{ids[2], ids[1], ids[0], ids[3]}
	result, err := s.commandCopies(copyBatchAction{IDs: order, Action: "resume"})
	if err != nil || result.Changed != 3 || result.Skipped != 1 || result.CancellationAsked {
		t.Fatal(result, err)
	}
	for index, id := range order[:3] {
		if s.nextQueuedLocked() != id {
			t.Fatal("resume order changed", index)
		}
		item := s.items[id]
		item.State = "complete"
		s.items[id] = item
	}
}

func TestCopyBatchTargetPinIsRequiredAndChangesNeverForward(t *testing.T) {
	a, _ := connectionNode(t, "batch-a")
	b, _ := connectionNode(t, "batch-b")
	if status, err := a.registerPeer(peerRegistration{b.identity, b.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	var calls atomic.Int32
	a.peerMu.Lock()
	a.peers[b.cfg.NodeID].Transport = uploadCountingTransport{a.peers[b.cfg.NodeID].Transport, &calls}
	a.peerMu.Unlock()
	for _, pin := range []string{"", shaHex([]byte("stale batch peer"))} {
		session := passwordSession(a.auth, "batch-test")
		body, _ := json.Marshal(copyBatchAction{IDs: []string{shaHex([]byte("copy"))}, Action: "pause"})
		r := httptest.NewRequest("POST", "/api/jobs/batch?node="+b.cfg.NodeID, bytes.NewReader(body))
		for _, cookie := range session.Cookies() {
			r.AddCookie(cookie)
		}
		r.Header.Set("Origin", a.cfg.Origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-NTM-Target-Identity", pin)
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, r)
		if w.Code != 409 || calls.Load() != 0 {
			t.Fatal("unbound action reached peer", w.Code, calls.Load())
		}
	}
}

func TestCopyBatchPauseWithoutQueuedJobsCancelsOnlySpecifiedActiveCopy(t *testing.T) {
	s, ids := copyBatchFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.active, s.cancel = ids[2], cancel
	result, err := s.commandCopies(copyBatchAction{IDs: []string{ids[3]}, Action: "pause"})
	if err != nil || result.Skipped != 1 || ctx.Err() != nil {
		t.Fatal("unlisted copy interrupted", result, err)
	}
	result, err = s.commandCopies(copyBatchAction{IDs: []string{ids[2]}, Action: "pause"})
	if err != nil || !result.CancellationAsked || ctx.Err() == nil {
		t.Fatal("listed active copy not interrupted", result, err)
	}
}
