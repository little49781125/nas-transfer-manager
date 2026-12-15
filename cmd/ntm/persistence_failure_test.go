package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// SQLite rejects a real write, then is made writable again. The same process
// must still refuse new work: an actual commit error may have an unknown result.
func rejectJobWrites(t *testing.T, s *jobStore) func() {
	t.Helper()
	if _, err := s.db.Exec("CREATE TRIGGER synthetic_write_failure BEFORE INSERT ON jobs BEGIN SELECT RAISE(FAIL,'synthetic state failure'); END"); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := s.db.Exec("DROP TRIGGER synthetic_write_failure"); err != nil {
			t.Fatal(err)
		}
	}
}

func persistenceFixture(t *testing.T) *jobStore {
	t.Helper()
	n := databaseNode(t)
	s, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	n.jobs = s
	t.Cleanup(s.close)
	if err := os.WriteFile(filepath.Join(n.getExport("received").cfg.Path, "source.txt"), []byte("synthetic persistence source"), 0600); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestFailedSubmissionPermanentlyStopsNewTransfersUntilRestart(t *testing.T) {
	s := persistenceFixture(t)
	restore := rejectJobWrites(t, s)
	first := legacyJob().Spec
	if _, err := s.submit(first); err == nil {
		t.Fatal("injected SQLite error was ignored")
	}
	restore()
	before, err := os.ReadDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID = shaHex([]byte("second after uncertain commit"))
	second.Name = "second.txt"
	if _, err := s.submit(second); err == nil {
		t.Fatal("new transfer accepted after a state write failure")
	}
	after, err := os.ReadDir(s.dir)
	if err != nil || len(after) != len(before) {
		t.Fatal("rejected request changed the state tree", err)
	}
	var count int
	if err := s.db.QueryRow("SELECT count(*) FROM jobs").Scan(&count); err != nil || count != 0 {
		t.Fatal("later request wrote a job", count, err)
	}
	if _, err := s.beginUpload(context.Background(), uploadRequest{Node: s.node.cfg.NodeID, Share: "received", Name: "new-upload.bin", Size: 1, SHA256: shaHex([]byte{1}), ReceiverIdentity: s.node.uploadTargetIdentity(s.node.cfg.NodeID)}); err == nil {
		t.Fatal("upload accepted after a copy save failure")
	}
}

func TestFailedProgressSaveCannotBeHiddenBySuccessfulFinalSave(t *testing.T) {
	s := persistenceFixture(t)
	item := legacyJob()
	item.State = "paused"
	if err := s.save(item); err != nil {
		t.Fatal(err)
	}
	s.items[item.Spec.ID] = item
	restore := rejectJobWrites(t, s)
	item.Done = chunkSize
	if err := s.publishStatus(item, true); err == nil {
		t.Fatal("failed progress save was ignored")
	}
	restore()
	item.State = "complete"
	if err := s.save(item); err == nil {
		t.Fatal("final save concealed a preceding persistence failure")
	}
	if err := s.publishStatus(item, false); err == nil {
		t.Fatal("worker continued publishing after a persistence failure")
	}
	if err := s.drain(); err == nil {
		t.Fatal("shutdown silently rewrote uncertain state")
	}
	var raw string
	if err := s.db.QueryRow("SELECT record FROM jobs WHERE id=?", item.Spec.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	saved, err := s.decodeSaved(item.Spec.ID, []byte(raw))
	if err != nil || saved.State != "paused" || saved.Done != 0 {
		t.Fatal("last durable job was replaced", saved.State, saved.Done, err)
	}
}

func TestFailedUploadSaveStopsLaterCopyAndUploadRequests(t *testing.T) {
	s := persistenceFixture(t)
	restore := rejectJobWrites(t, s)
	item := legacyJob()
	item.Spec.Upload = true
	item.Spec.Source = sourceRef{}
	item.ReceiverIdentity = s.node.uploadTargetIdentity(s.node.cfg.NodeID)
	if err := s.saveUpload(&item); err == nil {
		t.Fatal("upload save error was ignored")
	}
	restore()
	if _, err := s.submit(legacyJob().Spec); err == nil {
		t.Fatal("copy accepted after upload persistence failure")
	}
	if err := s.saveUpload(&item); err == nil {
		t.Fatal("later upload save accepted after persistence failure")
	}
}

func TestPersistenceFailureRequiresReopenAndRevalidatesSavedJob(t *testing.T) {
	n := databaseNode(t)
	s, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.close() }()
	n.jobs = s
	source := []byte("preserve and resume after a genuine store restart")
	if err := os.WriteFile(filepath.Join(n.getExport("received").cfg.Path, "source.txt"), source, 0600); err != nil {
		t.Fatal(err)
	}
	item := legacyJob()
	item.State = "paused"
	if err := os.Mkdir(filepath.Join(s.dir, item.Spec.ID), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.save(item); err != nil {
		t.Fatal(err)
	}
	s.items[item.Spec.ID] = item
	restore := rejectJobWrites(t, s)
	if err := s.publishStatus(item, true); err == nil {
		t.Fatal("injected failure was ignored")
	}
	restore()
	if _, err := s.command(item.Spec.ID, "resume"); err == nil {
		t.Fatal("same-process resume accepted")
	}
	s.close()
	reopened, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	s = reopened
	n.jobs = s
	if s.persistFailed.Load() || s.list()[0].State != "paused" {
		t.Fatal("reopen did not load durable paused state")
	}
	if _, err := s.command(item.Spec.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		item = s.list()[0]
		if item.State == "complete" {
			break
		}
		if item.State == "failed" || time.Now().After(deadline) {
			t.Fatal("revalidated job did not resume", item.State, item.Reason)
		}
		time.Sleep(time.Millisecond)
	}
	data, err := os.ReadFile(filepath.Join(n.getExport("received").cfg.Path, "copy.txt"))
	if err != nil || string(data) != string(source) || item.Meta.SHA256 != shaHex(source) {
		t.Fatal("reopened transfer integrity", err)
	}
}

func TestSubmissionPersistenceFailureCancelsActiveCopyAndPreservesDurableRecord(t *testing.T) {
	s := persistenceFixture(t)
	source := bytes.Repeat([]byte{0x5a}, 4<<20)
	sourcePath := filepath.Join(s.node.getExport("received").cfg.Path, "source.txt")
	if err := os.WriteFile(sourcePath, source, 0600); err != nil {
		t.Fatal(err)
	}
	spec := legacyJob().Spec
	spec.MaxBytesPerSecond = 1 << 20
	if _, err := s.submit(spec); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		item := s.list()[0]
		if item.Meta.Version != "" {
			break
		}
		if item.State == "failed" || time.Now().After(deadline) {
			t.Fatal("active copy did not reach its paced transfer", item.State, item.Reason)
		}
		time.Sleep(time.Millisecond)
	}
	restore := rejectJobWrites(t, s)
	second := spec
	second.ID = shaHex([]byte("queued submission fails while first is active"))
	second.Name = "second.txt"
	if _, err := s.submit(second); err == nil {
		t.Fatal("injected queued-submission error was ignored")
	}
	restore()
	stopped := make(chan struct{})
	go func() { s.worker.Wait(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("active copy was not canceled promptly")
	}
	item := s.list()[0]
	if item.State != "failed" || !s.closed || !s.persistFailed.Load() {
		t.Fatal("store did not retain the safety stop", item.State)
	}
	var raw string
	if err := s.db.QueryRow("SELECT record FROM jobs WHERE id=?", spec.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	durable, err := s.decodeSaved(spec.ID, []byte(raw))
	if err != nil || durable.State != "running" {
		t.Fatal("failed final save rewrote the last durable state", err)
	}
	data, err := os.ReadFile(sourcePath)
	if err != nil || !bytes.Equal(data, source) {
		t.Fatal("source changed", err)
	}
	if _, err := os.Stat(filepath.Join(s.node.getExport("received").cfg.Path, "copy.txt")); !os.IsNotExist(err) {
		t.Fatal("incomplete copy was published", err)
	}
}
