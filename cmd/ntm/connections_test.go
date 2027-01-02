package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func connectionNode(t *testing.T, id string) (*node, *httptest.Server) {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"state", "files"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	meta := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: id},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, meta, meta, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := passwordHash([]byte("disposable test administrator"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"cert.pem": []byte(certificatePEM(der)), "key.pem": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), "admin.hash": []byte(hash)}
	for name, value := range files {
		if err := os.WriteFile(filepath.Join(root, name), value, 0600); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewUnstartedServer(nil)
	cfg := config{NodeID: id, Listen: server.Listener.Addr().String(), Origin: "https://" + server.Listener.Addr().String(),
		StateDir: filepath.Join(root, "state"), AdminHashFile: filepath.Join(root, "admin.hash"), TLSCert: filepath.Join(root, "cert.pem"),
		TLSKey: filepath.Join(root, "key.pem"), PeerCA: filepath.Join(root, "cert.pem"), Exports: []exportConfig{{ID: "files", Path: filepath.Join(root, "files")}}}
	n, err := openNode(cfg)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	server.Config.Handler, server.TLS = n.handler(), n.tls
	server.StartTLS()
	t.Cleanup(func() { server.Close(); n.close() })
	return n, server
}

func TestManualPeerRegistrationRequiresBothApprovalsAndSurvivesRestart(t *testing.T) {
	a, serverA := connectionNode(t, "node-a")
	b, _ := connectionNode(t, "node-b")
	var shares []shareView
	if err := a.peerJSON(context.Background(), "node-b", "GET", "/peer/shares", nil, &shares); err == nil {
		t.Fatal("unregistered peer was accepted")
	}
	input := peerRegistration{b.identity, strings.Repeat("0", 64)}
	if status, _ := a.registerPeer(input); status != 400 {
		t.Fatal("unconfirmed fingerprint accepted", status)
	}
	input.ConfirmedFingerprint = b.identity.Fingerprint
	if status, err := a.registerPeer(input); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if err := a.peerJSON(context.Background(), "node-b", "GET", "/peer/shares", nil, &shares); err == nil {
		t.Fatal("one-sided registration accepted by the other node")
	}
	if status, err := b.registerPeer(peerRegistration{a.identity, a.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	for _, pair := range [][2]*node{{a, b}, {b, a}} {
		var identity nodeIdentity
		if err := pair[0].peerJSON(context.Background(), pair[1].cfg.NodeID, "GET", "/peer/identity", nil, &identity); err != nil || identity.Fingerprint != pair[1].identity.Fingerprint {
			t.Fatal("mutual TLS failed", identity.ID, err)
		}
	}
	if status, _ := a.registerPeer(input); status != 409 {
		t.Fatal("duplicate registration accepted", status)
	}
	serverA.Close()
	a.close()
	reopened, err := openNode(a.cfg)
	if err != nil {
		t.Fatal("saved registration not recovered", err)
	}
	defer reopened.close()
	if !reopened.hasPeer("node-b") {
		t.Fatal("registered node was lost")
	}
	if err := reopened.peerJSON(context.Background(), "node-b", "GET", "/peer/shares", nil, &shares); err != nil || len(shares) != 1 {
		t.Fatal("persisted trust failed", err)
	}
	reopened.close()
	combined := a.cfg
	combined.Peers = []peerConfig{{ID: b.identity.ID, Origin: b.identity.Origin, Fingerprint: b.identity.Fingerprint}}
	fromBoth, err := openNode(combined)
	if err != nil {
		t.Fatal("identical file and DB registration rejected", err)
	}
	defer fromBoth.close()
	if status, _ := fromBoth.removePeer(b.identity.ID, b.identity.Fingerprint, b.identity.Origin); status != 409 {
		t.Fatal("file registration removed at runtime", status)
	}
}

func TestPeerBundleRejectsTamperedCertificateAndWrongHostname(t *testing.T) {
	n, _ := connectionNode(t, "node-a")
	identity := n.identity
	identity.Fingerprint = strings.Repeat("0", 64)
	if _, err := validatePeerIdentity(identity, true); err == nil {
		t.Fatal("certificate digest ignored")
	}
	identity = n.identity
	identity.Origin = "https://127.0.0.2:443"
	if _, err := validatePeerIdentity(identity, true); err == nil {
		t.Fatal("certificate hostname ignored")
	}
	identity = n.identity
	identity.Certificate += n.identity.Certificate
	if _, err := validatePeerIdentity(identity, true); err == nil {
		t.Fatal("extra certificate accepted")
	}
	identity = n.identity
	identity.Certificate += string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("must never be accepted")}))
	if _, err := validatePeerIdentity(identity, true); err == nil {
		t.Fatal("private material accepted")
	}
	identity = n.identity
	identity.Certificate = "unrelated sensitive text\n" + identity.Certificate
	if _, err := validatePeerIdentity(identity, true); err == nil {
		t.Fatal("PEM preamble accepted")
	}
}

func TestAlternateOriginsAreBoundedAndDistinct(t *testing.T) {
	if err := validateAlternateOrigins("https://127.0.0.1:18543", []string{"https://127.0.0.2:18543", "https://127.0.0.3:18543", "https://127.0.0.4:18543"}); err != nil {
		t.Fatal(err)
	}
	for _, origins := range [][]string{
		{"https://127.0.0.1:18543"},
		{"https://127.0.0.2:18543", "https://127.0.0.2:18543"},
		{"https://127.0.0.2:18543", "https://127.0.0.3:18543", "https://127.0.0.4:18543", "https://127.0.0.5:18543"},
	} {
		if err := validateAlternateOrigins("https://127.0.0.1:18543", origins); err == nil {
			t.Fatal("invalid alternate origins accepted", origins)
		}
	}
	for _, origin := range []string{"https://8.8.8.8:18543", "https://example.com:18543"} {
		if err := validateAlternateOrigins("https://127.0.0.1:18543", []string{origin}); err == nil {
			t.Fatal("public alternate origin accepted", origin)
		}
	}
	if runtime.GOOS != "windows" {
		if err := validateAlternateOrigins("https://192.168.0.153:18543", []string{"https://192.168.0.152:18543"}); err != nil {
			t.Fatal("remu private alternate origin rejected:", err)
		}
		if err := validateAlternateOrigins("https://192.168.0.237:18543", []string{"https://192.168.0.238:18543"}); err != nil {
			t.Fatal("ramu private alternate origin rejected:", err)
		}
		if err := validateAlternateOrigins("https://192.168.0.154:18543", []string{"https://10.0.0.154:18543", "https://172.16.0.154:18543"}); err != nil {
			t.Fatal("private alternate origins rejected:", err)
		}
	}
}

func TestTransferParallelismUsesAdvertisedPaths(t *testing.T) {
	n, _ := connectionNode(t, "parallel-node")
	for _, count := range []int{1, 2, 3, 4, 5} {
		want := min(count*4, 8)
		origins := make([]string, count)
		for index := range origins {
			origins[index] = fmt.Sprintf("https://127.0.0.%d:1", index+1)
		}
		n.peerOrigins["remote"] = origins
		if got := n.transferParallelism("remote"); got != want {
			t.Fatalf("parallel path count for %d origins = %d, want %d", count, got, want)
		}
	}
	if got := n.transferParallelism(n.cfg.NodeID); got != 1 {
		t.Fatalf("local path count = %d, want 1", got)
	}
}

func TestRangeBatchScalesWithFileSizeAndRAMBudget(t *testing.T) {
	n, _ := connectionNode(t, "range-budget")
	n.peerOrigins["remote"] = []string{"https://127.0.0.1:1"}
	if got := n.rangeBatchChunks("remote", 16*chunkSize); got != 4 {
		t.Fatalf("small file batch = %d chunks, want 4", got)
	}
	if got := n.rangeBatchChunks("remote", 4<<30); got != 256 {
		t.Fatalf("large file batch = %d chunks, want 256", got)
	}

	n.peerOrigins["remote"] = []string{
		"https://127.0.0.1:1", "https://127.0.0.2:1",
	}
	if got := n.rangeBatchChunks("remote", 4<<30); got != 128 {
		t.Fatalf("two-path batch = %d chunks, want 128", got)
	}
	n.cfg.TransferBufferMiB = minTransferBufferMiB
	if got := n.rangeBatchChunks("remote", 4<<30); got != 4 {
		t.Fatalf("small-budget batch = %d chunks, want 4", got)
	}
}

func TestRangeBatchHandlesLargestRepresentableFile(t *testing.T) {
	n, _ := connectionNode(t, "large-budget")
	n.peerOrigins["remote"] = []string{"https://127.0.0.1:1", "https://127.0.0.2:1"}
	if got := n.rangeBatchChunks("remote", maxFileSize); got != 128 {
		t.Fatalf("largest file batch = %d chunks, want 128", got)
	}
}

func TestAlternateOriginsReceiveRoundRobinRequests(t *testing.T) {
	a, _ := connectionNode(t, "node-a")
	b, primary := connectionNode(t, "node-b")
	var alternateCalls atomic.Int32
	secondary := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alternateCalls.Add(1)
		b.handler().ServeHTTP(w, r)
	}))
	secondary.TLS = b.tls
	secondary.StartTLS()
	t.Cleanup(secondary.Close)
	if status, err := a.registerPeer(peerRegistration{b.identity, b.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := b.registerPeer(peerRegistration{a.identity, a.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	a.peerMu.Lock()
	a.peerOrigins[b.cfg.NodeID] = []string{primary.URL, secondary.URL}
	a.peerMu.Unlock()
	for range 6 {
		var identity nodeIdentity
		if err := a.peerJSON(context.Background(), b.cfg.NodeID, "GET", "/peer/identity", nil, &identity); err != nil {
			t.Fatal(err)
		}
	}
	if got := alternateCalls.Load(); got != 3 {
		t.Fatalf("alternate origin request count = %d, want 3", got)
	}
}

func TestFourOriginsReceiveRequests(t *testing.T) {
	a, _ := connectionNode(t, "node-a")
	b, primary := connectionNode(t, "node-b")
	var calls [3]atomic.Int32
	origins := []string{primary.URL}
	for i := range calls {
		i := i
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls[i].Add(1)
			b.handler().ServeHTTP(w, r)
		}))
		server.TLS = b.tls
		server.StartTLS()
		t.Cleanup(server.Close)
		origins = append(origins, server.URL)
	}
	if status, err := a.registerPeer(peerRegistration{b.identity, b.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := b.registerPeer(peerRegistration{a.identity, a.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	a.peerMu.Lock()
	a.peerOrigins[b.cfg.NodeID] = origins
	a.peerMu.Unlock()
	for range 8 {
		var identity nodeIdentity
		if err := a.peerJSON(context.Background(), b.cfg.NodeID, "GET", "/peer/identity", nil, &identity); err != nil {
			t.Fatal(err)
		}
	}
	for i := range calls {
		if got := calls[i].Load(); got != 2 {
			t.Fatalf("alternate %d received %d requests, want 2", i, got)
		}
	}
}

func TestChunkReadFallsBackToNextAdvertisedOrigin(t *testing.T) {
	a, _ := connectionNode(t, "node-a")
	b, primary := connectionNode(t, "node-b")
	if err := os.WriteFile(filepath.Join(b.cfg.Exports[0].Path, "chunk.txt"), []byte("internal path fallback"), 0600); err != nil {
		t.Fatal(err)
	}
	if status, err := a.registerPeer(peerRegistration{b.identity, b.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := b.registerPeer(peerRegistration{a.identity, a.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	a.peerMu.Lock()
	a.peerOrigins[b.cfg.NodeID] = []string{"https://127.0.0.1:1", primary.URL}
	a.peerMu.Unlock()
	ref := sourceRef{Node: b.cfg.NodeID, Share: "files", Path: "chunk.txt"}
	meta, err := b.localMeta(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	data, err := a.sourceChunk(context.Background(), ref, meta, 0, a.sourceIdentity(b.cfg.NodeID))
	if err != nil || string(data) != "internal path fallback" {
		t.Fatalf("fallback chunk = %q, err=%v", data, err)
	}
	a.peerMu.RLock()
	backoff := a.originBackoff[b.cfg.NodeID]["https://127.0.0.1:1"]
	a.peerMu.RUnlock()
	if !backoff.After(time.Now()) {
		t.Fatal("failed origin was not temporarily disabled")
	}
}

func TestRangeReadFallsBackToNextAdvertisedOrigin(t *testing.T) {
	a, _ := connectionNode(t, "range-fallback-a")
	b, primary := connectionNode(t, "range-fallback-b")
	data := bytes.Repeat([]byte("range fallback\n"), int(4*chunkSize/int64(len("range fallback\n"))))
	if err := os.WriteFile(filepath.Join(b.cfg.Exports[0].Path, "range-fallback.bin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if status, err := a.registerPeer(peerRegistration{b.identity, b.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := b.registerPeer(peerRegistration{a.identity, a.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	a.peerMu.Lock()
	a.peerOrigins[b.cfg.NodeID] = []string{"https://127.0.0.1:1", primary.URL}
	a.peerMu.Unlock()
	ref := sourceRef{Node: b.cfg.NodeID, Share: "files", Path: "range-fallback.bin"}
	meta, err := b.localMeta(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := a.sourceRange(context.Background(), ref, meta, 0, 4, a.sourceIdentity(b.cfg.NodeID))
	if err != nil || len(chunks) != 4 || !bytes.Equal(bytes.Join(chunks, nil), data) {
		t.Fatalf("range fallback = %d chunks, err=%v", len(chunks), err)
	}
	a.peerMu.RLock()
	backoff := a.originBackoff[b.cfg.NodeID]["https://127.0.0.1:1"]
	a.peerMu.RUnlock()
	if !backoff.After(time.Now()) {
		t.Fatal("failed range origin was not temporarily disabled")
	}
}

func TestRangeReadFallsBackAfterInterruptedBody(t *testing.T) {
	a, _ := connectionNode(t, "interrupted-a")
	b, primary := connectionNode(t, "interrupted-b")
	data := bytes.Repeat([]byte("test-range-data!"), 16384)
	if err := os.WriteFile(filepath.Join(b.cfg.Exports[0].Path, "partial.bin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if status, err := a.registerPeer(peerRegistration{b.identity, b.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := b.registerPeer(peerRegistration{a.identity, a.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	broken := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.Header().Set("X-Range-SHA256", shaHex(data))
		_, _ = w.Write(data[:128])
	}))
	broken.TLS = b.tls.Clone()
	broken.StartTLS()
	t.Cleanup(broken.Close)
	a.peerMu.Lock()
	a.peerOrigins[b.cfg.NodeID] = []string{broken.URL, primary.URL}
	a.peerMu.Unlock()
	ref := sourceRef{Node: b.cfg.NodeID, Share: "files", Path: "partial.bin"}
	meta, err := b.localMeta(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := a.sourceRange(context.Background(), ref, meta, 0, 1, a.sourceIdentity(b.cfg.NodeID))
	if err != nil || !bytes.Equal(bytes.Join(chunks, nil), data) {
		t.Fatalf("interrupted range recovery: %v", err)
	}
	a.peerMu.RLock()
	backoff := a.originBackoff[b.cfg.NodeID][broken.URL]
	a.peerMu.RUnlock()
	if !backoff.After(time.Now()) {
		t.Fatal("interrupted path was not marked unavailable")
	}
}

func TestRangeReadKeepsMiBCheckpointsButCoalescesWireReads(t *testing.T) {
	a, _ := connectionNode(t, "range-a")
	b, _ := connectionNode(t, "range-b")
	data := append(bytes.Repeat([]byte("range-data-"), int(4*chunkSize/int64(len("range-data-")))), []byte("tail")...)
	if err := os.WriteFile(filepath.Join(b.cfg.Exports[0].Path, "range.bin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if status, err := a.registerPeer(peerRegistration{b.identity, b.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := b.registerPeer(peerRegistration{a.identity, a.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	ref := sourceRef{Node: b.cfg.NodeID, Share: "files", Path: "range.bin"}
	meta, err := b.localMeta(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := a.sourceRange(context.Background(), ref, meta, 0, 4, a.sourceIdentity(b.cfg.NodeID))
	if err != nil || len(chunks) != 4 {
		t.Fatalf("range read = %d chunks, err=%v", len(chunks), err)
	}
	joined := bytes.Join(chunks, nil)
	if !bytes.Equal(joined, data[:4*chunkSize]) {
		t.Fatal("coalesced range did not preserve chunk boundaries or bytes")
	}
}

func TestEndpointIdentityPreservesLegacySinglePathAndPinsAlternates(t *testing.T) {
	legacy := endpointIdentity("node", "https://127.0.0.1:8443", nil, strings.Repeat("a", 64))
	if legacy != shaHex([]byte("ntm-source-v1\nnode\nhttps://127.0.0.1:8443\n"+strings.Repeat("a", 64))) {
		t.Fatal("single-path identity changed compatibility format")
	}
	withAlternate := endpointIdentity("node", "https://127.0.0.1:8443", []string{"https://127.0.0.2:8443"}, strings.Repeat("a", 64))
	if withAlternate == legacy {
		t.Fatal("alternate path was not pinned into identity")
	}
	if withAlternate == endpointIdentity("node", "https://127.0.0.1:8443", []string{"https://127.0.0.3:8443"}, strings.Repeat("a", 64)) {
		t.Fatal("different alternate path reused identity")
	}
}

func TestMislabelledPeerCannotAccessShares(t *testing.T) {
	a, _ := connectionNode(t, "node-a")
	b, _ := connectionNode(t, "node-b")
	wrong := b.identity
	wrong.ID = "wrong-node"
	if status, err := a.registerPeer(peerRegistration{wrong, wrong.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := b.registerPeer(peerRegistration{a.identity, a.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	var shares []shareView
	if err := a.peerJSON(context.Background(), "wrong-node", "GET", "/peer/shares", nil, &shares); err == nil {
		t.Fatal("wrong destination identity was accepted")
	}
	if err := b.peerJSON(context.Background(), "node-a", "GET", "/peer/shares", nil, &shares); err == nil {
		t.Fatal("wrong sender identity was accepted")
	}
}

func TestPeerRemovalPreservesBusyJobsAndRevokesExistingConnections(t *testing.T) {
	a, _ := connectionNode(t, "node-a")
	b, _ := connectionNode(t, "node-b")
	for _, pair := range [][2]*node{{a, b}, {b, a}} {
		if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
	}
	if status, _ := a.removePeer("node-b", strings.Repeat("0", 64), b.identity.Origin); status != 409 {
		t.Fatal("wrong fingerprint accepted", status)
	}
	var identity nodeIdentity
	if err := b.peerJSON(context.Background(), "node-a", "GET", "/peer/identity", nil, &identity); err != nil {
		t.Fatal(err)
	}
	response, err := a.request(context.Background(), "node-b", "GET", "/peer/identity", nil)
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := a.removePeer("node-b", b.identity.Fingerprint, b.identity.Origin); status != 409 {
		t.Fatal("busy response body ignored", status)
	}
	if a.hasPeer("node-b") {
		t.Fatal("new work allowed while registration is draining")
	}
	response.Body.Close()
	item := legacyJob()
	item.Spec.Source.Node, item.State = "node-b", "reconnecting"
	a.jobs.mu.Lock()
	a.jobs.items[item.Spec.ID] = item
	a.jobs.mu.Unlock()
	if status, _ := a.removePeer("node-b", b.identity.Fingerprint, b.identity.Origin); status != 409 {
		t.Fatal("active reconnecting job ignored", status)
	}
	a.jobs.mu.Lock()
	delete(a.jobs.items, item.Spec.ID)
	a.jobs.mu.Unlock()
	if status, err := a.removePeer("node-b", b.identity.Fingerprint, b.identity.Origin); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if a.hasPeer("node-b") {
		t.Fatal("removed peer remains active")
	}
	reused := false
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }})
	if err := b.peerJSON(ctx, "node-a", "GET", "/peer/identity", nil, &identity); err == nil || !reused {
		t.Fatal("removed certificate remains authorized")
	}
	var count int
	if err := a.jobs.db.QueryRow("SELECT count(*) FROM settings WHERE key=?", peerRegistrationPrefix+"node-b").Scan(&count); err != nil || count != 0 {
		t.Fatal("removal not persisted", count, err)
	}
	if status, err := a.registerPeer(peerRegistration{b.identity, b.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal("fresh registration rejected", status, err)
	}
	if err := b.peerJSON(context.Background(), "node-a", "GET", "/peer/identity", nil, &identity); err != nil {
		t.Fatal("fresh trust not active", err)
	}
}

func TestPeerRemovalCompletesWithinOriginalRequest(t *testing.T) {
	a, _ := connectionNode(t, "node-a")
	b, _ := connectionNode(t, "node-b")
	for _, pair := range [][2]*node{{a, b}, {b, a}} {
		if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
	}
	response, err := a.request(context.Background(), b.identity.ID, "GET", "/peer/identity", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := json.Marshal(map[string]string{"id": b.identity.ID, "fingerprint": b.identity.Fingerprint, "origin": b.identity.Origin})
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan int, 1)
	go func() {
		finished <- browseRequest(a, "POST", "/api/peers/remove", string(body), "X-Test", "").Code
	}()
	deadline := time.Now().Add(2 * time.Second)
	for a.hasPeer(b.identity.ID) {
		if time.Now().After(deadline) {
			t.Fatal("removal did not block new requests")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case status := <-finished:
		t.Fatal("removal finished before the response closed", status)
	default:
	}
	response.Body.Close()
	select {
	case status := <-finished:
		if status != 200 || a.hasPeer(b.identity.ID) {
			t.Fatal("registration not removed by the original request", status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("removal still pending after response closed")
	}
}

func TestIncomingPeerDrainRejectsNewRequestsUntilRemoval(t *testing.T) {
	a, _ := connectionNode(t, "node-a")
	b, _ := connectionNode(t, "node-b")
	if status, err := a.registerPeer(peerRegistration{b.identity, b.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	cert, err := validatePeerIdentity(b.identity, true)
	if err != nil {
		t.Fatal(err)
	}
	request := func() *http.Request {
		r := httptest.NewRequest("GET", "https://local/peer/files", nil)
		r.Header.Set("X-NTM-Node", "node-b")
		r.Header.Set("X-NTM-Target", "node-a")
		r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}, PeerCertificates: []*x509.Certificate{cert}}
		return r
	}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		a.peer(httptest.NewRecorder(), request(), func(http.ResponseWriter, *http.Request) { close(entered); <-release })
	}()
	<-entered
	status, removeErr := a.removePeer("node-b", b.identity.Fingerprint, b.identity.Origin)
	rejected := httptest.NewRecorder()
	a.peer(rejected, request(), func(http.ResponseWriter, *http.Request) { t.Error("draining peer started another handler") })
	close(release)
	<-done
	if status != 409 || removeErr == nil || rejected.Code != 403 {
		t.Fatal("incoming drain failed", status, rejected.Code, removeErr)
	}
	if status, err := a.removePeer("node-b", b.identity.Fingerprint, b.identity.Origin); status != 200 || err != nil {
		t.Fatal(status, err)
	}
}

func TestPausedJobCannotFollowChangedSourceRegistration(t *testing.T) {
	a, _ := connectionNode(t, "node-a")
	b, _ := connectionNode(t, "node-b")
	if status, err := a.registerPeer(peerRegistration{b.identity, b.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	item := job{Spec: jobSpec{ID: shaHex([]byte("queued binding")), Source: sourceRef{Node: "node-b", Share: "files", Path: "source.txt"}, Target: "node-a", Share: "files", Name: "copy.txt"},
		State: "paused", Updated: time.Now(), SourceIdentity: a.sourceIdentity("node-b")}
	a.exports["files"].cfg.Writable = true
	a.jobs.items[item.Spec.ID] = item
	if status, err := a.removePeer("node-b", b.identity.Fingerprint, b.identity.Origin); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	replacement, _ := connectionNode(t, "node-b")
	if status, err := a.registerPeer(peerRegistration{replacement.identity, replacement.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if !a.jobs.validSpec(item.Spec) {
		t.Fatal("fixture is not structurally resumable")
	}
	if _, err := a.jobs.command(item.Spec.ID, "resume"); err == nil || !strings.Contains(err.Error(), "원본 서버 등록") {
		t.Fatal("changed source accepted", err)
	}
	if a.jobs.items[item.Spec.ID].State != "paused" {
		t.Fatal("old job was changed")
	}
}
