package main

import (
	"bytes"
	"errors"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type downloadGuardTransport struct {
	http.RoundTripper
	test *testing.T
}

func (transport downloadGuardTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Origin") != "" || r.Header.Get("Accept-Encoding") != "identity" {
		transport.test.Error("browser headers leaked or download encoding changed")
		return nil, errors.New("unexpected download request headers")
	}
	return transport.RoundTripper.RoundTrip(r)
}
func (transport downloadGuardTransport) CloseIdleConnections() {
	if closer, ok := transport.RoundTripper.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func downloadRequest(n *node, method, nodeID, name string, headers http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/download?"+url.Values{"node": {nodeID}, "share": {"files"}, "path": {name}}.Encode(), nil)
	if headers != nil {
		r.Header = headers.Clone()
	}
	w := httptest.NewRecorder()
	n.download(w, r, false)
	return w
}

func TestLocalDownloadUsesGuardedFileAndSingleRange(t *testing.T) {
	n, _ := connectionNode(t, "download-local")
	name := "한글 & download.html"
	content := []byte("<html>synthetic attachment only</html>\n")
	file := filepath.Join(n.getExport("files").cfg.Path, name)
	if err := os.WriteFile(file, content, 0600); err != nil {
		t.Fatal(err)
	}
	w := downloadRequest(n, "GET", n.cfg.NodeID, name, nil)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), content) || w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("Last-Modified") != "" {
		t.Fatal("download response invalid", w.Code, w.Header())
	}
	disposition, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
	if err != nil || disposition != "attachment" || params["filename"] != name {
		t.Fatal("unsafe attachment name", w.Header())
	}
	etag := w.Header().Get("ETag")
	if !strings.HasPrefix(etag, `W/"`) {
		t.Fatal("metadata advertised as a strong byte validator")
	}
	for _, test := range []struct {
		method  string
		headers http.Header
		code    int
		body    []byte
	}{
		{"GET", http.Header{"Range": {"bytes=3-11"}}, 206, content[3:12]},
		{"GET", http.Header{"Range": {"bytes=-5"}}, 206, content[len(content)-5:]},
		{"GET", http.Header{"Range": {"bytes=99999-"}}, 416, nil},
		{"GET", http.Header{"Range": {"bytes=0-1,3-4"}}, 400, nil},
		{"GET", http.Header{"Range": {"bytes=0-1"}, "If-Range": {etag}}, 200, content},
		{"GET", http.Header{"If-None-Match": {etag}}, 304, []byte{}},
		{"GET", http.Header{"If-Match": {etag}}, 412, []byte{}},
		{"HEAD", nil, 200, []byte{}},
	} {
		response := downloadRequest(n, test.method, n.cfg.NodeID, name, test.headers)
		if response.Code != test.code || test.body != nil && !bytes.Equal(response.Body.Bytes(), test.body) {
			t.Fatal("range or conditional response mismatch", test.method, test.headers, response.Code, response.Body.String())
		}
	}
	for _, relative := range []string{".", "../outside", ".ntm-stage/secret"} {
		if w := downloadRequest(n, "GET", n.cfg.NodeID, relative, nil); w.Code != 400 {
			t.Fatal("unsafe path accepted", relative, w.Code)
		}
	}
	if err := os.Link(file, file+"-alias"); err != nil {
		t.Fatal(err)
	}
	if w := downloadRequest(n, "GET", n.cfg.NodeID, name, nil); w.Code != 403 {
		t.Fatal("hard-linked file exposed", w.Code)
	}
}

func TestRemoteDownloadKeepsMTLSAndClosesRequests(t *testing.T) {
	a, _ := connectionNode(t, "download-a")
	b, _ := connectionNode(t, "download-b")
	for _, pair := range [][2]*node{{a, b}, {b, a}} {
		if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
	}
	content := bytes.Repeat([]byte("synthetic-remote-download\n"), 1024)
	a.peers[b.cfg.NodeID].Transport = downloadGuardTransport{a.peers[b.cfg.NodeID].Transport, t}
	if err := os.WriteFile(filepath.Join(b.getExport("files").cfg.Path, "remote.bin"), content, 0600); err != nil {
		t.Fatal(err)
	}
	w := downloadRequest(a, "GET", b.cfg.NodeID, "remote.bin", http.Header{"Cookie": {"browser-cookie-must-stay-local"}})
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), content) || w.Header().Get("Content-Length") != strconv.Itoa(len(content)) {
		t.Fatal("remote download failed", w.Code, w.Body.String())
	}
	etag := w.Header().Get("ETag")
	for _, test := range []struct {
		method   string
		headers  http.Header
		code     int
		expected []byte
	}{
		{"GET", http.Header{"Range": {"bytes=100-299"}}, 206, content[100:300]},
		{"GET", http.Header{"If-None-Match": {etag}}, 304, []byte{}},
		{"GET", http.Header{"If-Match": {etag}}, 412, []byte{}},
		{"GET", http.Header{"Range": {"bytes=999999-"}}, 416, nil},
		{"HEAD", nil, 200, []byte{}},
	} {
		response := downloadRequest(a, test.method, b.cfg.NodeID, "remote.bin", test.headers)
		if response.Code != test.code || test.expected != nil && !bytes.Equal(response.Body.Bytes(), test.expected) {
			t.Fatal("remote conditional/range response mismatch", test.method, test.code, response.Code, response.Body.String())
		}
	}
	a.peerMu.RLock()
	outstanding := a.peerInFlight[b.cfg.NodeID]
	a.peerMu.RUnlock()
	if outstanding != 0 {
		t.Fatal("outbound request leaked", outstanding)
	}
	if status, err := b.removePeer(a.cfg.NodeID, a.identity.Fingerprint, a.cfg.Origin); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if response := downloadRequest(a, "GET", b.cfg.NodeID, "remote.bin", nil); response.Code != 502 {
		t.Fatal("revoked peer was bypassed", response.Code)
	}
}
