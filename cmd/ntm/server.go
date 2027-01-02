package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web web/vendor/noble-hashes/_md.js web/vendor/noble-hashes/_u64.js
var webFS embed.FS

type node struct {
	stopping        atomic.Bool
	cfg             config
	exports         map[string]*export
	exportMu        sync.RWMutex
	retiredExports  []*export
	approvedShares  map[string]approvedShare
	shareCandidates map[string]shareCandidate
	peers           map[string]*http.Client
	origins         map[string]string
	peerOrigins     map[string][]string
	peerNextOrigin  map[string]uint64
	originBackoff   map[string]map[string]time.Time
	peerIDs         map[string]string
	auth            *adminAuth
	tls             *tls.Config
	jobs            *jobStore
	peerMu          sync.RWMutex
	peerInfo        map[string]peerConfig
	peerTLS         *tls.Config
	lanSources      map[string]net.IP
	trustPool       *x509.CertPool
	identity        nodeIdentity
	peerInFlight    map[string]int
	peerCerts       map[string]*x509.Certificate
	baseTrustPool   *x509.CertPool
	peerDraining    map[string]bool
	discovery       *discoveryScanner
	searchMu        sync.Mutex
	pageKey         [32]byte
	pageSlots       chan struct{}
}

var errPeerIdentity = errors.New("peer certificate verification failed")
var errPeerUnavailable = errors.New("peer connection temporarily unavailable")

const originBackoffDuration = 15 * time.Second

func connectionError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var verification *tls.CertificateVerificationError
	var authority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	if errors.Is(err, errPeerIdentity) || errors.As(err, &verification) ||
		errors.As(err, &authority) || errors.As(err, &hostname) {
		return errPeerIdentity
	}
	var operation *net.OpError
	if errors.As(err, &operation) && operation.Op == "remote error" {
		return errPeerIdentity
	}
	var timeout net.Error
	if errors.As(err, &operation) || errors.As(err, &timeout) && timeout.Timeout() ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return errPeerUnavailable
	}
	return err
}

type peerBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (body peerBody) Close() error {
	defer body.cancel()
	return body.ReadCloser.Close()
}

// The overall range deadline permits a large active stream. The idle timer
// separately detects a lost path, including a request waiting for headers.
type rangeIdleBody struct {
	io.ReadCloser
	timer *time.Timer
	idle  time.Duration
}

func (b *rangeIdleBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.timer.Reset(b.idle)
	}
	return n, err
}

func (b *rangeIdleBody) Close() error {
	b.timer.Stop()
	return b.ReadCloser.Close()
}
func certificateDigest(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func openNode(cfg config) (*node, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if runtime.GOOS == "windows" {
		listen, _, err := net.SplitHostPort(cfg.Listen)
		if err != nil || !net.ParseIP(listen).IsLoopback() {
			return nil, errors.New("native Windows development listener requires a loopback address")
		}
		for _, peer := range cfg.Peers {
			u, _ := url.Parse(peer.Origin)
			if !net.ParseIP(u.Hostname()).IsLoopback() {
				return nil, errors.New("native Windows development peers require loopback addresses")
			}
		}
	}
	rawHash, err := os.ReadFile(cfg.AdminHashFile)
	if err != nil {
		return nil, err
	}
	auth, err := newAuth(strings.TrimSpace(string(rawHash)), cfg.NodeID)
	if err != nil {
		return nil, err
	}
	cert, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
	if err != nil {
		return nil, err
	}
	pem, err := os.ReadFile(cfg.PeerCA)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid peer CA certificates")
	}
	lanSources, _, err := lanSourcesFromEnv(cfg)
	if err != nil {
		return nil, err
	}
	n := &node{cfg: cfg, lanSources: lanSources, exports: make(map[string]*export), origins: make(map[string]string), peerOrigins: make(map[string][]string), peerNextOrigin: make(map[string]uint64), originBackoff: make(map[string]map[string]time.Time),
		peers: make(map[string]*http.Client), peerIDs: make(map[string]string), auth: auth,
		peerInfo: make(map[string]peerConfig), trustPool: pool, baseTrustPool: pool,
		peerInFlight: make(map[string]int), peerCerts: make(map[string]*x509.Certificate), peerDraining: make(map[string]bool),
		tls: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert},
			ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: pool}}
	n.identity = nodeIdentity{Version: 1, ID: cfg.NodeID, Origin: cfg.Origin, AlternateOrigins: append([]string(nil), cfg.AlternateOrigins...),
		Fingerprint: certificateDigest(cert.Certificate[0]), Certificate: certificatePEM(cert.Certificate[0])}
	if _, err := rand.Read(n.pageKey[:]); err != nil {
		n.close()
		return nil, err
	}
	n.pageSlots = make(chan struct{}, 2)
	n.peerTLS = n.tls.Clone()
	n.tls.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		n.peerMu.RLock()
		defer n.peerMu.RUnlock()
		return n.peerTLS, nil
	}
	for _, peer := range cfg.Peers {
		n.installPeerLocked(peer, pool)
	}
	if cfg.Discovery != nil {
		n.discovery, err = newDiscoveryScanner(*cfg.Discovery, cfg)
		if err != nil {
			n.close()
			return nil, err
		}
	}
	for _, cfg := range cfg.Exports {
		e, err := newExport(cfg)
		if err != nil {
			n.close()
			return nil, fmt.Errorf("open export %s: %w", cfg.ID, err)
		}
		n.exports[cfg.ID] = e
	}
	n.jobs, err = openJobStore(n)
	if err != nil {
		n.close()
		return nil, err
	}
	return n, nil
}

func (n *node) close() {
	n.beginShutdown()
	if n.jobs != nil {
		n.jobs.close()
	}
	for _, e := range n.exports {
		e.close()
	}
	for _, e := range n.retiredExports {
		e.close()
	}
	if n.discovery != nil {
		n.discovery.client.CloseIdleConnections()
	}
	n.peerMu.RLock()
	defer n.peerMu.RUnlock()
	for _, client := range n.peers {
		client.CloseIdleConnections()
	}
}

func (n *node) peerID(r *http.Request) string {
	n.peerMu.RLock()
	defer n.peerMu.RUnlock()
	return n.peerIDLocked(r)
}

func (n *node) peerIDLocked(r *http.Request) string {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 {
		return ""
	}
	id := n.peerIDs[certificateDigest(r.TLS.PeerCertificates[0].Raw)]
	if id == "" || n.peerDraining[id] || r.Header.Get("X-NTM-Node") != id || r.Header.Get("X-NTM-Target") != n.cfg.NodeID {
		return ""
	}
	return id
}

func (n *node) request(ctx context.Context, peer, method, path string, body any) (*http.Response, error) {
	return n.requestHeaders(ctx, peer, method, path, body, nil)
}

func (n *node) requestHeaders(ctx context.Context, peer, method, path string, body any, headers http.Header) (*http.Response, error) {
	return n.requestPinned(ctx, peer, method, path, body, headers, "")
}

type rangeLaneKey struct{}

func (n *node) requestPinned(ctx context.Context, peer, method, path string, body any, headers http.Header, expectedIdentity string) (*http.Response, error) {
	n.peerMu.Lock()
	client := n.peers[peer]
	if n.peerDraining[peer] {
		client = nil
	}
	info := n.peerInfo[peer]
	identityMismatch := expectedIdentity != "" && expectedIdentity != endpointIdentity(info.ID, info.Origin, info.AlternateOrigins, info.Fingerprint)
	if identityMismatch {
		client = nil
	}
	origin := n.origins[peer]
	if candidates := n.peerOrigins[peer]; len(candidates) > 0 && !primaryRead(ctx) {
		start := n.peerNextOrigin[peer] % uint64(len(candidates))
		n.peerNextOrigin[peer]++
		if lane, ok := ctx.Value(rangeLaneKey{}).(int); ok && lane >= 0 && strings.HasPrefix(path, "/peer/source/range?") {
			start = uint64(lane) % uint64(len(candidates))
		}
		// Probe the next address if every path is cooling down.
		origin = candidates[start]
		now := time.Now()
		for step := range len(candidates) {
			candidate := candidates[(int(start)+step)%len(candidates)]
			if until := n.originBackoff[peer][candidate]; until.After(now) {
				continue
			}
			origin = candidate
			break
		}
	}
	if client != nil {
		if n.peerInFlight == nil {
			n.peerInFlight = make(map[string]int)
		}
		n.peerInFlight[peer]++
	}
	n.peerMu.Unlock()
	if client == nil {
		if identityMismatch {
			return nil, errPeerIdentity
		}
		return nil, errors.New("peer is not registered")
	}
	release := sync.OnceFunc(func() {
		n.peerMu.Lock()
		n.peerInFlight[peer]--
		if n.peerInFlight[peer] == 0 && n.peerDraining[peer] {
			delete(n.peerDraining, peer)
		}
		n.peerMu.Unlock()
	})
	attached := false
	defer func() {
		if !attached {
			release()
		}
	}()
	timeout := 5 * time.Second
	if strings.HasPrefix(path, "/peer/source/meta?") {
		timeout = 15 * time.Minute
	} else if strings.HasPrefix(path, "/peer/download?") {
		timeout = 15 * time.Minute
	} else if path == "/peer/uploads/begin" || path == "/peer/uploads/finish" {
		timeout = 15 * time.Minute
	} else if strings.HasPrefix(path, "/peer/uploads/chunk?") {
		timeout = 30 * time.Second
	} else if strings.HasPrefix(path, "/peer/source/tree?") {
		timeout = 30 * time.Second
	} else if strings.HasPrefix(path, "/peer/source/chunk?") {
		timeout = 20 * time.Second
	} else if strings.HasPrefix(path, "/peer/source/range?") {
		// Large sequential ranges can legitimately take longer than 20 seconds
		// on a single LAN. Cancellation and the client deadline still apply.
		timeout = 15 * time.Minute
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	var payload io.Reader
	if body != nil {
		if reader, ok := body.(io.Reader); ok {
			payload = reader
		} else {
			raw, err := json.Marshal(body)
			if err != nil {
				cancel()
				return nil, err
			}
			payload = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequestWithContext(callCtx, method, origin+path, payload)
	if err != nil {
		cancel()
		return nil, err
	}
	if body != nil {
		if _, ok := body.(io.Reader); ok {
			req.Header.Set("Content-Type", "application/octet-stream")
		} else {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	if headers != nil {
		for _, key := range downloadRequestHeaders {
			if value := headers.Get(key); value != "" {
				req.Header.Set(key, value)
			}
		}
		req.Header.Set("Accept-Encoding", "identity")
	}
	req.Header.Set("X-NTM-Node", n.cfg.NodeID)
	req.Header.Set("X-NTM-Target", peer)
	var idleTimer *time.Timer
	const rangeIdleTimeout = 20 * time.Second
	if strings.HasPrefix(path, "/peer/source/range?") {
		idleTimer = time.AfterFunc(rangeIdleTimeout, cancel)
	}
	response, err := client.Do(req)
	if err != nil {
		if idleTimer != nil {
			idleTimer.Stop()
		}
		cause := connectionError(ctx, err)
		if errors.Is(cause, errPeerUnavailable) {
			n.markOriginFailure(peer, origin)
		}
		cancel()
		return nil, cause
	}
	n.clearOriginFailure(peer, origin)
	response.Body = peerBody{response.Body, func() { cancel(); release() }}
	if idleTimer != nil {
		response.Body = &rangeIdleBody{response.Body, idleTimer, rangeIdleTimeout}
	}
	attached = true
	return response, nil
}

func (n *node) markOriginFailure(peer, origin string) {
	n.peerMu.Lock()
	defer n.peerMu.Unlock()
	if n.originBackoff[peer] == nil {
		n.originBackoff[peer] = make(map[string]time.Time)
	}
	n.originBackoff[peer][origin] = time.Now().Add(originBackoffDuration)
}

func (n *node) clearOriginFailure(peer, origin string) {
	n.peerMu.Lock()
	defer n.peerMu.Unlock()
	if paths := n.originBackoff[peer]; paths != nil {
		delete(paths, origin)
		if len(paths) == 0 {
			delete(n.originBackoff, peer)
		}
	}
}

func (n *node) peerJSON(ctx context.Context, peer, method, path string, input, output any) error {
	return n.peerJSONPinned(ctx, peer, method, path, input, output, "")
}

func (n *node) peerJSONPinned(ctx context.Context, peer, method, path string, input, output any, expectedIdentity string) error {
	resp, err := n.requestPinned(ctx, peer, method, path, input, nil, expectedIdentity)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusServiceUnavailable {
		return errPeerUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		// Only retain structured errors from the authenticated peer.
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			var reply apiError
			if parseJSON(io.LimitReader(resp.Body, 2048), &reply) == nil && reply.Error != "" && len(reply.Error) < 200 {
				return &peerRejection{message: reply.Error, status: resp.StatusCode}
			}
		}
		return fmt.Errorf("peer returned HTTP %d", resp.StatusCode)
	}
	err = parseJSON(io.LimitReader(resp.Body, 2<<20), output)
	if err != nil {
		return connectionError(ctx, err)
	}
	return err
}

type apiError struct {
	Error string `json:"error"`
}

// Only a structured 4xx reply from an authenticated peer is a confirmed refusal.
// Preserve its message while allowing copy registration to distinguish lost ACKs.
type peerRejection struct {
	message string
	status  int
}

func (e *peerRejection) Error() string { return e.message }

func sendJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, status int, message string) {
	sendJSON(w, status, apiError{message})
}

func readJSON(w http.ResponseWriter, r *http.Request, value any) bool {
	typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "application/json" || parseJSON(http.MaxBytesReader(w, r.Body, 16<<10), value) != nil {
		fail(w, http.StatusBadRequest, "잘못된 요청입니다.")
		return false
	}
	return true
}

func (n *node) postOrigin(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Origin") != n.cfg.Origin {
		fail(w, http.StatusForbidden, "허용되지 않은 브라우저 출처입니다.")
		return false
	}
	return true
}

func (n *node) admin(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
	if !n.auth.valid(r) {
		fail(w, http.StatusUnauthorized, "관리자 로그인이 필요합니다.")
		return
	}
	if r.Method == http.MethodPost && !n.postOrigin(w, r) {
		return
	}
	next(w, r)
}

func (n *node) peer(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
	n.peerMu.Lock()
	id := n.peerIDLocked(r)
	if id != "" {
		n.peerInFlight[id]++
	}
	n.peerMu.Unlock()
	if id == "" {
		fail(w, http.StatusForbidden, "등록된 노드 인증서가 필요합니다.")
		return
	}
	defer func() {
		n.peerMu.Lock()
		n.peerInFlight[id]--
		if n.peerInFlight[id] == 0 && n.peerDraining[id] {
			delete(n.peerDraining, id)
		}
		n.peerMu.Unlock()
	}()
	next(w, r)
}

func (n *node) login(w http.ResponseWriter, r *http.Request) {
	if !n.postOrigin(w, r) {
		return
	}
	var input struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	id, status := n.auth.login(input.Password)
	if status != http.StatusOK {
		fail(w, status, "로그인에 실패했습니다.")
		return
	}
	http.SetCookie(w, n.auth.sessionCookie(id, int(sessionTTL.Seconds())))
	sendJSON(w, http.StatusOK, true)
}

type shareView struct {
	ID       string `json:"id"`
	Writable bool   `json:"writable"`
	Name     string `json:"name,omitempty"`
}

func (n *node) shareList() []shareView {
	n.exportMu.RLock()
	defer n.exportMu.RUnlock()
	shares := make([]shareView, 0, len(n.exports))
	for id, e := range n.exports {
		name := e.cfg.Name
		if approved := n.approvedShares[id]; approved.Name != "" {
			name = approved.Name
		}
		shares = append(shares, shareView{ID: id, Writable: e.cfg.Writable, Name: name})
	}
	slices.SortFunc(shares, func(a, b shareView) int { return strings.Compare(a.ID, b.ID) })
	return shares
}

func (n *node) listFiles(w http.ResponseWriter, r *http.Request, remote bool) {
	q := r.URL.Query()
	paged, cursor := q.Get("page") == "1", q.Get("cursor")
	readiness := q.Get("readiness") == "1"
	if len(q["readiness"]) > 1 || q.Get("readiness") != "" && !readiness || readiness && !paged {
		fail(w, 400, "저장 위치를 확인할 수 없습니다. 폴더를 다시 열어 주세요.")
		return
	}
	if len(q["page"]) > 1 || len(q["cursor"]) > 1 || q.Get("page") != "" && !paged || cursor != "" && !paged || len(cursor) > 1024 {
		fail(w, 400, "파일 목록의 다음 부분을 확인할 수 없습니다.")
		return
	}
	share, path, id := q.Get("share"), q.Get("path"), q.Get("node")
	pin := ""
	if remote {
		pin = r.Header.Get("X-NTM-Source-Identity")
		if !n.matchesExpectedNode(id, pin) {
			fail(w, 409, publicJobError(errPeerIdentity))
			return
		}
	}
	if path == "" {
		path = "."
	}
	if !ident.MatchString(share) || !validPath(path) {
		fail(w, http.StatusBadRequest, "허용되지 않은 경로입니다.")
		return
	}
	if remote && id != n.cfg.NodeID {
		var result fileList
		query := url.Values{"share": {share}, "path": {path}}
		if readiness {
			query.Set("readiness", "1")
		}
		if paged {
			query.Set("page", "1")
			if cursor != "" {
				query.Set("cursor", cursor)
			}
		}
		target := "/peer/files?" + query.Encode()
		if err := n.peerJSONPinned(r.Context(), id, "GET", target, nil, &result, pin); err != nil {
			var rejection *peerRejection
			if paged && errors.As(err, &rejection) && (rejection.status == 409 || rejection.status == 403 || rejection.status == 429) {
				fail(w, rejection.status, rejection.message)
				return
			}
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		sendJSON(w, http.StatusOK, result)
		return
	}
	e := n.getExport(share)
	if e == nil {
		fail(w, http.StatusNotFound, "공유를 찾을 수 없습니다.")
		return
	}
	if paged {
		n.pagedFiles(w, r, e, share, path, cursor)
		return
	}
	result, err := e.listContext(r.Context(), path, 2000)
	if err != nil {
		fail(w, http.StatusForbidden, "이 경로의 파일 목록을 열 수 없습니다.")
		return
	}
	sendJSON(w, http.StatusOK, result)
}

func (n *node) handler() http.Handler {
	mux := http.NewServeMux()
	assets, _ := fs.Sub(webFS, "web")
	static := http.FileServerFS(assets)
	for _, resource := range []string{"/{$}", "/app.js", "/app.css", "/upload-hash-worker.js", "/vendor/noble-hashes/sha2.js", "/vendor/noble-hashes/_md.js", "/vendor/noble-hashes/_u64.js", "/vendor/noble-hashes/utils.js", "/vendor/noble-hashes/LICENSE"} {
		mux.Handle("GET "+resource, static)
	}
	mux.HandleFunc("POST /api/login", n.login)
	admin := func(pattern string, fn http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { n.admin(w, r, fn) })
	}
	peer := func(pattern string, fn http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			n.peer(w, r, fn)
		})
	}
	admin("POST /api/logout", func(w http.ResponseWriter, r *http.Request) {
		n.auth.logout(r)
		http.SetCookie(w, n.auth.sessionCookie("", -1))
		sendJSON(w, http.StatusOK, true)
	})
	admin("POST /api/password", n.passwordChange)
	admin("GET /api/nodes", func(w http.ResponseWriter, _ *http.Request) {
		peers := n.peerNames()
		sendJSON(w, http.StatusOK, map[string]any{"local": n.cfg.NodeID, "nodes": append([]string{n.cfg.NodeID}, peers...)})
	})
	admin("GET /api/shares", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("node")
		if id == n.cfg.NodeID {
			sendJSON(w, http.StatusOK, n.shareList())
			return
		}
		shares := make([]shareView, 0)
		if err := n.peerJSON(r.Context(), id, "GET", "/peer/shares", nil, &shares); err != nil {
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		sendJSON(w, http.StatusOK, shares)
	})
	peer("GET /peer/shares", func(w http.ResponseWriter, _ *http.Request) {
		sendJSON(w, http.StatusOK, n.shareList())
	})
	admin("GET /api/files", func(w http.ResponseWriter, r *http.Request) { n.listFiles(w, r, true) })
	peer("GET /peer/files", func(w http.ResponseWriter, r *http.Request) { n.listFiles(w, r, false) })
	n.jobRoutes(admin, peer)
	n.connectionRoutes(admin, peer)
	n.discoveryRoutes(admin)
	n.downloadRoutes(admin, peer)
	n.uploadRoutes(admin, peer)
	n.searchRoutes(admin, peer)
	admin("POST /api/folders", func(w http.ResponseWriter, r *http.Request) { n.createFolderHandler(w, r, false) })
	admin("POST /api/files/remove", func(w http.ResponseWriter, r *http.Request) { n.mutateFileHandler(w, r, false, false) })
	admin("POST /api/files/rename", func(w http.ResponseWriter, r *http.Request) { n.mutateFileHandler(w, r, false, true) })
	admin("POST /api/files/restore", func(w http.ResponseWriter, r *http.Request) { n.restoreFileHandler(w, r, false) })
	admin("POST /api/files/purge", func(w http.ResponseWriter, r *http.Request) { n.purgeTrashHandler(w, r, false) })
	admin("GET /api/trash", func(w http.ResponseWriter, r *http.Request) { n.trashListHandler(w, r, false) })
	peer("POST /peer/folders", func(w http.ResponseWriter, r *http.Request) { n.createFolderHandler(w, r, true) })
	peer("POST /peer/files/remove", func(w http.ResponseWriter, r *http.Request) { n.mutateFileHandler(w, r, true, false) })
	peer("POST /peer/files/rename", func(w http.ResponseWriter, r *http.Request) { n.mutateFileHandler(w, r, true, true) })
	peer("POST /peer/files/restore", func(w http.ResponseWriter, r *http.Request) { n.restoreFileHandler(w, r, true) })
	peer("POST /peer/files/purge", func(w http.ResponseWriter, r *http.Request) { n.purgeTrashHandler(w, r, true) })
	peer("GET /peer/trash", func(w http.ResponseWriter, r *http.Request) { n.trashListHandler(w, r, true) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'self'")
		if n.stopping.Load() && (strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/peer/")) {
			w.Header().Set("Retry-After", "2")
			fail(w, http.StatusServiceUnavailable, "서비스를 종료하고 있습니다. 다시 시작한 뒤 작업을 확인하세요.")
			return
		}
		if r.Method == http.MethodPost && (r.URL.Path == "/api/uploads/chunk" || r.URL.Path == "/peer/uploads/chunk") {
			// Authenticate in the route before processing data. Flush early rejection
			// before a bounded discard: closing TLS with unread request bytes can
			// otherwise hide the 401/403 from clients on Windows.
			controller := http.NewResponseController(w)
			_ = controller.EnableFullDuplex()
			mux.ServeHTTP(w, r)
			_ = controller.Flush()
			if r.ContentLength >= 0 && r.ContentLength <= chunkSize {
				_, _ = io.CopyN(io.Discard, r.Body, chunkSize+1)
			}
			return
		}
		if r.Method == http.MethodPost && r.URL.Path != "/api/uploads/chunk" && r.URL.Path != "/peer/uploads/chunk" {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
			if err != nil {
				fail(w, http.StatusRequestEntityTooLarge, "요청 본문이 너무 크거나 불완전합니다.")
				return
			}
			r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		mux.ServeHTTP(w, r)
	})
}
