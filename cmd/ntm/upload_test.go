package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type uploadRetargetReader struct {
	*bytes.Reader
	replace func()
}

func (reader *uploadRetargetReader) Read(buffer []byte) (int, error) {
	if reader.replace != nil {
		callback := reader.replace
		reader.replace = nil
		callback()
	}
	return reader.Reader.Read(buffer)
}

type uploadCountingTransport struct {
	http.RoundTripper
	calls *atomic.Int32
}

func (transport uploadCountingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	transport.calls.Add(1)
	return transport.RoundTripper.RoundTrip(r)
}
func (transport uploadCountingTransport) CloseIdleConnections() {
	if closer, ok := transport.RoundTripper.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func uploadFixture(t *testing.T) *node {
	t.Helper()
	n, _ := connectionNode(t, "upload-node")
	root := filepath.Join(filepath.Dir(n.cfg.StateDir), "received")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	e, err := newExport(exportConfig{ID: "received", Path: root, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	n.exports["received"] = e
	n.cfg.Exports = append(n.cfg.Exports, e.cfg)
	return n
}
func uploadInput(n *node, name string, data []byte) uploadRequest {
	return uploadRequest{Node: n.cfg.NodeID, Share: "received", Folder: ".", Name: name, Size: int64(len(data)), SHA256: shaHex(data), ReceiverIdentity: n.uploadTargetIdentity(n.cfg.NodeID)}
}

func TestUploadVerifiesChunksAndResumesDurablePrefix(t *testing.T) {
	n := uploadFixture(t)
	ctx := context.Background()
	data := append(bytes.Repeat([]byte{0x5a}, int(chunkSize)*2), []byte("unaligned upload tail")...)
	input := uploadInput(n, "upload.bin", data)
	input.Modified = time.UnixMilli(1700000000123).UTC()
	item, err := n.jobs.beginUpload(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if !item.UploadReady || item.State != "receiving" || item.Updated.IsZero() {
		t.Fatal("upload not initialized", item)
	}
	if _, err := n.jobs.submit(item.Spec); err == nil {
		t.Fatal("upload entered the pull-copy queue")
	}
	first := data[:chunkSize]
	if _, err := n.jobs.receiveUploadChunk(ctx, item.Spec.ID, 0, shaHex([]byte("wrong")), first); err == nil {
		t.Fatal("corrupt chunk accepted")
	}
	item, err = n.jobs.receiveUploadChunk(ctx, item.Spec.ID, 0, shaHex(first), first)
	if err != nil {
		t.Fatal(err)
	}
	if repeated, err := n.jobs.receiveUploadChunk(ctx, item.Spec.ID, 0, shaHex(first), first); err != nil || repeated.Done != chunkSize {
		t.Fatal("duplicate chunk was not idempotent", err)
	}
	if _, err := n.jobs.finishUpload(ctx, item.Spec.ID); err == nil {
		t.Fatal("incomplete file published")
	}
	if _, err := n.jobs.command(item.Spec.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	if _, err := n.jobs.receiveUploadChunk(ctx, item.Spec.ID, chunkSize, shaHex(first), first); err == nil {
		t.Fatal("paused upload accepted bytes")
	}
	stage, dir, err := n.getExport("received").openStageMode(item.Spec.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stage.WriteAt([]byte("uncommitted"), chunkSize); err != nil {
		t.Fatal(err)
	}
	stage.Close()
	dir.Close()
	resumed, err := n.jobs.beginUpload(ctx, input)
	if err != nil || resumed.Done != chunkSize || resumed.ResumedAt != chunkSize {
		t.Fatal("wrong resume boundary", resumed.Done, err)
	}
	for offset := resumed.Done; offset < int64(len(data)); offset += chunkSize {
		part := data[offset:min(int64(len(data)), offset+chunkSize)]
		if _, err := n.jobs.receiveUploadChunk(ctx, item.Spec.ID, offset, shaHex(part), part); err != nil {
			t.Fatal(err)
		}
	}
	complete, err := n.jobs.finishUpload(ctx, item.Spec.ID)
	if err != nil || complete.State != "complete" || complete.ReceivedSHA256 != input.SHA256 {
		t.Fatal("finish failed", err)
	}
	actual, err := os.ReadFile(filepath.Join(n.getExport("received").cfg.Path, "upload.bin"))
	if err != nil || !bytes.Equal(actual, data) {
		t.Fatal("published data differs", err)
	}
	if info, err := os.Stat(filepath.Join(n.getExport("received").cfg.Path, "upload.bin")); err != nil || !info.ModTime().Equal(input.Modified) {
		t.Fatal("PC source modification time was not preserved", err)
	}
	changed := complete
	changed.Meta.Modified = changed.Meta.Modified.Add(time.Second)
	raw, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.jobs.decodeSaved(changed.Spec.ID, raw); err == nil {
		t.Fatal("stored upload version did not bind the modification time")
	}
	if _, err := n.jobs.beginUpload(ctx, input); err == nil {
		t.Fatal("existing file overwrite allowed")
	}
}

func TestUploadUpgradesRehashedLegacyPrefixAndRejectsChangedTimestamp(t *testing.T) {
	n := uploadFixture(t)
	ctx := context.Background()
	data := append(bytes.Repeat([]byte{'L'}, int(chunkSize)), []byte("legacy tail")...)
	input := uploadInput(n, "legacy.bin", data)
	item, err := n.jobs.beginUpload(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	legacyVersion := item.Meta.Version
	if _, err := n.jobs.receiveUploadChunk(ctx, item.Spec.ID, 0, shaHex(data[:chunkSize]), data[:chunkSize]); err != nil {
		t.Fatal(err)
	}
	if _, err := n.jobs.uploadCommand(item.Spec.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	input.Modified = time.UnixMilli(1700000000123).In(time.FixedZone("same instant", 9*3600))
	resumed, err := n.jobs.beginUpload(ctx, input)
	if err != nil || resumed.Spec.ID != item.Spec.ID || resumed.ResumedAt != chunkSize || !resumed.Meta.Modified.Equal(input.Modified) || resumed.Meta.Version == legacyVersion {
		t.Fatal("legacy prefix was not verified and upgraded", resumed, err)
	}
	changed := input
	changed.Modified = input.Modified.Add(time.Millisecond)
	if _, err := n.jobs.beginUpload(ctx, changed); err == nil {
		t.Fatal("changed source timestamp silently adopted old prefix")
	}
	tail := data[chunkSize:]
	if _, err := n.jobs.receiveUploadChunk(ctx, item.Spec.ID, chunkSize, shaHex(tail), tail); err != nil {
		t.Fatal(err)
	}
	complete, err := n.jobs.finishUpload(ctx, item.Spec.ID)
	if err != nil || complete.State != "complete" {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(n.getExport("received").cfg.Path, "legacy.bin"))
	if err != nil || !info.ModTime().Equal(input.Modified) {
		t.Fatal("upgraded source timestamp was lost", err)
	}
	bad := uploadInput(n, "invalid-date.bin", []byte("invalid"))
	bad.Modified = time.Date(1601, 1, 1, 0, 0, 0, 0, time.FixedZone("outside UTC range", 3600))
	if _, err := n.jobs.beginUpload(ctx, bad); err == nil {
		t.Fatal("out of range UTC timestamp accepted")
	}
}

func TestUploadDoesNotRepairPublishedModificationTime(t *testing.T) {
	n := uploadFixture(t)
	ctx := context.Background()
	data := []byte("synthetic already published upload")
	input := uploadInput(n, "published.bin", data)
	input.Modified = time.UnixMilli(1700000000123).UTC()
	item, err := n.jobs.beginUpload(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.jobs.receiveUploadChunk(ctx, item.Spec.ID, 0, shaHex(data), data); err != nil {
		t.Fatal(err)
	}
	e, stage, dir, checkpoint, err := n.jobs.openUpload(item)
	if err != nil {
		t.Fatal(err)
	}
	wrong := input.Modified.Add(time.Hour)
	if err := setFileModificationTime(stage, wrong); err != nil {
		t.Fatal(err)
	}
	parent, _, err := e.targetDirectory(".", item.TargetIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.linkStage(parent, stage, item.Spec.ID, item.Spec.destination()); err != nil {
		t.Fatal(err)
	}
	parent.Close()
	stage.Close()
	dir.Close()
	checkpoint.Close()
	if _, err := n.jobs.finishUpload(ctx, item.Spec.ID); err == nil {
		t.Fatal("published timestamp mismatch was accepted")
	}
	info, err := os.Stat(filepath.Join(e.cfg.Path, input.Name))
	if err != nil || !info.ModTime().Equal(wrong) {
		t.Fatal("published timestamp was repaired", err)
	}
}

func TestUploadLegacyTimestampUpgradeRejectsCorruptPrefix(t *testing.T) {
	n := uploadFixture(t)
	ctx := context.Background()
	data := bytes.Repeat([]byte{'c'}, int(chunkSize)+1)
	input := uploadInput(n, "legacy-corrupt.bin", data)
	item, err := n.jobs.beginUpload(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.jobs.receiveUploadChunk(ctx, item.Spec.ID, 0, shaHex(data[:chunkSize]), data[:chunkSize]); err != nil {
		t.Fatal(err)
	}
	if _, err := n.jobs.uploadCommand(item.Spec.ID, "pause"); err != nil {
		t.Fatal(err)
	}
	_, stage, dir, checkpoint, err := n.jobs.openUpload(item)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stage.WriteAt([]byte("damaged"), 0); err != nil {
		t.Fatal(err)
	}
	stage.Close()
	dir.Close()
	checkpoint.Close()
	input.Modified = time.UnixMilli(1700000000123).UTC()
	if _, err := n.jobs.beginUpload(ctx, input); err == nil {
		t.Fatal("adopted damaged legacy prefix")
	}
	n.jobs.mu.Lock()
	saved := n.jobs.items[item.Spec.ID]
	n.jobs.mu.Unlock()
	if !saved.Meta.Modified.IsZero() || saved.Meta.Version != item.Meta.Version || saved.State != "paused" {
		t.Fatal("failed upgrade changed the saved legacy job")
	}
}

func TestUploadPreservesWholeHashMismatchAndTargetCollision(t *testing.T) {
	for _, mode := range []string{"hash", "collision", "empty"} {
		t.Run(mode, func(t *testing.T) {
			n := uploadFixture(t)
			ctx := context.Background()
			data := []byte("synthetic upload")
			if mode == "empty" {
				data = []byte{}
			}
			input := uploadInput(n, "file.bin", data)
			if mode == "hash" {
				input.SHA256 = shaHex([]byte("different source"))
			}
			item, err := n.jobs.beginUpload(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			if len(data) > 0 {
				if _, err := n.jobs.receiveUploadChunk(ctx, item.Spec.ID, 0, shaHex(data), data); err != nil {
					t.Fatal(err)
				}
			}
			name := filepath.Join(n.getExport("received").cfg.Path, input.Name)
			if mode == "collision" {
				if err := os.WriteFile(name, []byte("preserve existing"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			complete, err := n.jobs.finishUpload(ctx, item.Spec.ID)
			if mode == "empty" {
				if err != nil || complete.State != "complete" {
					t.Fatal("empty upload failed", err)
				}
				return
			}
			if err == nil {
				t.Fatal("invalid upload was published")
			}
			if mode == "hash" {
				failed, err := n.jobs.uploadItem(item.Spec.ID)
				if err != nil || failed.State != "failed" || failed.ReceivedSHA256 != shaHex(data) || failed.Reason == "" {
					t.Fatal("checksum failure not recorded", failed, err)
				}
				if _, err := os.Stat(name); !os.IsNotExist(err) {
					t.Fatal("hash mismatch exposed a final file")
				}
			} else {
				if content, err := os.ReadFile(name); err != nil || string(content) != "preserve existing" {
					t.Fatal("existing target changed")
				}
			}
		})
	}
}

func TestUploadRefusesDamagedCheckpointAndUnconfirmedInitialization(t *testing.T) {
	for _, mode := range []string{"damage", "missing", "unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			n := uploadFixture(t)
			ctx := context.Background()
			data := bytes.Repeat([]byte{0x42}, int(chunkSize)*2)
			input := uploadInput(n, "resume.bin", data)
			item, err := n.jobs.beginUpload(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := n.jobs.receiveUploadChunk(ctx, item.Spec.ID, 0, shaHex(data[:chunkSize]), data[:chunkSize]); err != nil {
				t.Fatal(err)
			}
			if _, err := n.jobs.command(item.Spec.ID, "pause"); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "damage":
				stage, dir, err := n.getExport("received").openStageMode(item.Spec.ID, false)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := stage.WriteAt([]byte("x"), 0); err != nil {
					t.Fatal(err)
				}
				stage.Close()
				dir.Close()
			case "missing":
				if err := os.Rename(filepath.Join(n.cfg.StateDir, item.Spec.ID, "chunks"), filepath.Join(n.cfg.StateDir, item.Spec.ID, "chunks-preserved")); err != nil {
					t.Fatal(err)
				}
			case "unconfirmed":
				item, err = n.jobs.uploadItem(item.Spec.ID)
				if err != nil {
					t.Fatal(err)
				}
				item.UploadReady = false
				item.Done = 0
				if err := n.jobs.saveUpload(&item); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := n.jobs.beginUpload(ctx, input); err == nil {
				t.Fatal("unsafe upload automatically repaired", mode)
			}
			if _, err := os.Stat(filepath.Join(n.getExport("received").cfg.Path, input.Name)); !os.IsNotExist(err) {
				t.Fatal("unsafe upload published")
			}
		})
	}
}

func TestUploadReceiverReplacementDuringBodyReadDoesNotForwardFile(t *testing.T) {
	a, _ := connectionNode(t, "upload-front")
	old, _ := connectionNode(t, "upload-target")
	replacement, _ := connectionNode(t, "upload-target")
	if status, err := a.registerPeer(peerRegistration{old.identity, old.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	oldIdentity := a.uploadTargetIdentity(old.cfg.NodeID)
	data := []byte("synthetic PC bytes must never reach a replacement node")
	var forwarded atomic.Int32
	changed := false
	reader := &uploadRetargetReader{Reader: bytes.NewReader(data), replace: func() {
		if status, err := a.removePeer(old.cfg.NodeID, old.identity.Fingerprint, old.cfg.Origin); status != 200 || err != nil {
			t.Fatal(status, err)
		}
		if status, err := a.registerPeer(peerRegistration{replacement.identity, replacement.identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
		client := a.peers[replacement.cfg.NodeID]
		client.Transport = uploadCountingTransport{client.Transport, &forwarded}
		changed = true
	}}
	query := url.Values{"node": {old.cfg.NodeID}, "id": {shaHex([]byte("unknown upload"))}, "offset": {"0"}, "sha256": {shaHex(data)}, "receiver": {oldIdentity}}
	r := httptest.NewRequest("POST", "/api/uploads/chunk?"+query.Encode(), nil)
	r.Body = io.NopCloser(reader)
	r.ContentLength = int64(len(data))
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("Origin", a.cfg.Origin)
	session, status := a.auth.login("disposable test administrator")
	if status != 200 {
		t.Fatal(status)
	}
	r.AddCookie(a.auth.sessionCookie(session, 100))
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, r)
	if !changed || w.Code != 409 || forwarded.Load() != 0 || a.uploadTargetIdentity(old.cfg.NodeID) == oldIdentity {
		t.Fatal("upload crossed a changed registration", changed, w.Code, forwarded.Load())
	}
}
