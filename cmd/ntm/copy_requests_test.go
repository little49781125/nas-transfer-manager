package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func keyedCopy(t *testing.T, n *node) (copyRequest, string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(n.getExport("files").cfg.Path, "source.bin"), []byte("synthetic copy request source"), 0600); err != nil {
		t.Fatal(err)
	}
	return copyRequest{jobSpec: jobSpec{Source: sourceRef{Node: n.cfg.NodeID, Share: "files", Path: "source.bin"}, Target: n.cfg.NodeID, Share: "received", ExpectedSourceIdentity: n.uploadTargetIdentity(n.cfg.NodeID)}, RequestKey: strings.Repeat("1", 64)}, n.uploadTargetIdentity(n.cfg.NodeID)
}

func requestCopy(t *testing.T, n *node, input copyRequest, pin string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return browseRequest(n, "POST", "/api/jobs", string(raw), "X-NTM-Target-Identity", pin)
}

func jobRowCount(t *testing.T, n *node) int {
	t.Helper()
	var count int
	if err := n.jobs.db.QueryRow("SELECT count(*) FROM jobs").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestCopyRequestKeyRequiresPinsAndRejectsOldParserBeforeMutation(t *testing.T) {
	n := uploadFixture(t)
	input, pin := keyedCopy(t, n)
	for _, value := range []copyRequest{func() copyRequest { x := input; x.RequestKey = "bad"; return x }(), func() copyRequest { x := input; x.ExpectedSourceIdentity = ""; return x }(), func() copyRequest { x := input; x.ID = strings.Repeat("a", 64); return x }()} {
		if w := requestCopy(t, n, value, pin); w.Code != 400 {
			t.Fatal("invalid request accepted", w.Code, w.Body.String())
		}
	}
	if w := requestCopy(t, n, input, ""); w.Code != 400 {
		t.Fatal("missing target pin accepted", w.Code)
	}
	if w := requestCopy(t, n, input, strings.Repeat("f", 64)); w.Code != 409 {
		t.Fatal("stale pin accepted", w.Code)
	}
	var old jobSpec
	raw, _ := json.Marshal(input)
	if parseJSON(bytes.NewReader(raw), &old) == nil {
		t.Fatal("older parser silently accepted an unsupported recovery key")
	}
	if jobRowCount(t, n) != 0 {
		t.Fatal("invalid requests created jobs")
	}
}

func TestCopyRequestRepeatReturnsSameJobAndRejectsChangedBody(t *testing.T) {
	n := uploadFixture(t)
	input, pin := keyedCopy(t, n)
	var original job
	w := requestCopy(t, n, input, pin)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &original) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	if original.Spec.ID != copyRequestID(pin, input.RequestKey) {
		t.Fatal("wrong request binding")
	}
	for i := 0; i < 4; i++ {
		w = requestCopy(t, n, input, pin)
		var got job
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Spec.ID != original.Spec.ID {
			t.Fatal("repeat created a different result", w.Code)
		}
	}
	changed := input
	changed.Name = "different.bin"
	if w = requestCopy(t, n, changed, pin); w.Code != 409 {
		t.Fatal("key reused for a different request", w.Code)
	}
	if jobRowCount(t, n) != 1 {
		t.Fatal("repeated registration created jobs")
	}
}

type loseCopyReply struct{ http.RoundTripper }

func (tr loseCopyReply) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := tr.RoundTripper.RoundTrip(r)
	if err != nil {
		return res, err
	}
	if r.Method == "POST" && r.URL.Path == "/peer/jobs" {
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return nil, &net.OpError{Op: "read", Net: "tcp", Err: io.ErrUnexpectedEOF}
	}
	return res, nil
}

func TestCopyRequestLostPeerReplyCanBeConfirmedFromEitherNode(t *testing.T) {
	front, _ := connectionNode(t, "front")
	target := uploadFixture(t)
	for _, pair := range [][2]*node{{front, target}, {target, front}} {
		if code, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); code != 200 || err != nil {
			t.Fatal(code, err)
		}
	}
	if err := os.WriteFile(filepath.Join(front.getExport("files").cfg.Path, "source.bin"), []byte("lost reply synthetic source"), 0600); err != nil {
		t.Fatal(err)
	}
	input := copyRequest{jobSpec: jobSpec{Source: sourceRef{Node: "front", Share: "files", Path: "source.bin"}, Target: target.cfg.NodeID, Share: "received", ExpectedSourceIdentity: front.uploadTargetIdentity("front")}, RequestKey: strings.Repeat("2", 64)}
	pin := front.uploadTargetIdentity(target.cfg.NodeID)
	normal := front.peers[target.cfg.NodeID].Transport
	front.peers[target.cfg.NodeID].Transport = loseCopyReply{normal}
	if w := requestCopy(t, front, input, pin); w.Code != 502 {
		t.Fatal("lost acknowledgement was reported as a confirmed rejection", w.Code, w.Body.String())
	}
	front.peers[target.cfg.NodeID].Transport = normal
	for _, from := range []*node{target, front} {
		w := requestCopy(t, from, input, pin)
		var got job
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Spec.ID != copyRequestID(pin, input.RequestKey) {
			t.Fatal("symmetric confirmation failed", w.Code, w.Body.String())
		}
	}
	if jobRowCount(t, target) != 1 || jobRowCount(t, front) != 0 {
		t.Fatal("job ownership duplicated")
	}
}

func TestConcurrentCopyRequestKeyCreatesOneReceivingJob(t *testing.T) {
	n := uploadFixture(t)
	input, pin := keyedCopy(t, n)
	raw, _ := json.Marshal(input)
	passwordSession(n.auth, "concurrent-copy-session")
	var wg sync.WaitGroup
	codes := make(chan int, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest("POST", "/api/jobs", bytes.NewReader(raw))
			r.Header.Set("Origin", n.cfg.Origin)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-NTM-Target-Identity", pin)
			r.AddCookie(n.auth.sessionCookie("concurrent-copy-session", 0))
			w := httptest.NewRecorder()
			n.handler().ServeHTTP(w, r)
			codes <- w.Code
		}()
	}
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != 200 {
			t.Fatal("concurrent repeat failed", code)
		}
	}
	if jobRowCount(t, n) != 1 {
		t.Fatal("concurrent requests created duplicate jobs")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		item := n.jobs.list()[0]
		if item.State == "complete" {
			break
		}
		if item.State == "failed" || time.Now().After(deadline) {
			t.Fatal(item.State, item.Reason)
		}
		time.Sleep(time.Millisecond)
	}
	if w := requestCopy(t, n, input, pin); w.Code != 200 || jobRowCount(t, n) != 1 {
		t.Fatal("completed job could not be confirmed without a new copy", w.Code)
	}
}
