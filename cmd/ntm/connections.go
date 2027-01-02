package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"time"
)

const peerRegistrationPrefix = "peer-registration/"
const maxPeers = 16

var errPeerBusy = errors.New("진행 중인 통신이 끝나면 다시 시도하세요.")

// This public bundle contains no private key or administrator credential.
// Its fingerprint must be compared with the other node over a trusted channel.
type nodeIdentity struct {
	Version          int      `json:"version"`
	ID               string   `json:"id"`
	Origin           string   `json:"origin"`
	AlternateOrigins []string `json:"alternate_origins,omitempty"`
	Fingerprint      string   `json:"fingerprint"`
	Certificate      string   `json:"certificate"`
}

type peerRegistration struct {
	Identity             nodeIdentity `json:"identity"`
	ConfirmedFingerprint string       `json:"confirmed_fingerprint"`
}

func certificatePEM(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func validatePeerIdentity(identity nodeIdentity, current bool) (*x509.Certificate, error) {
	if identity.Version != 1 || !ident.MatchString(identity.ID) || !validOrigin(identity.Origin) ||
		!hexDigest(identity.Fingerprint) || len(identity.Certificate) > 12<<10 {
		return nil, errors.New("invalid peer identity")
	}
	if validateAlternateOrigins(identity.Origin, identity.AlternateOrigins) != nil {
		return nil, errors.New("invalid alternate peer origins")
	}
	location, _ := url.Parse(identity.Origin)
	if runtime.GOOS == "windows" && !net.ParseIP(location.Hostname()).IsLoopback() {
		return nil, errors.New("native Windows peers require loopback addresses")
	}
	block, rest := pem.Decode([]byte(identity.Certificate))
	if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 ||
		certificateDigest(block.Bytes) != identity.Fingerprint || strings.TrimSpace(identity.Certificate) != strings.TrimSpace(certificatePEM(block.Bytes)) {
		return nil, errors.New("peer certificate fingerprint mismatch")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || cert.IsCA || !cert.NotAfter.After(cert.NotBefore) {
		return nil, errors.New("invalid peer leaf certificate")
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	now := time.Now()
	if !current {
		now = cert.NotBefore
	} // Expired registrations remain visible; TLS still rejects them.
	locations := append([]string{identity.Origin}, identity.AlternateOrigins...)
	for _, origin := range locations {
		location, _ := url.Parse(origin)
		for _, usage := range []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth} {
			options := x509.VerifyOptions{Roots: roots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{usage}}
			if usage == x509.ExtKeyUsageServerAuth {
				options.DNSName = location.Hostname()
			}
			if _, err := cert.Verify(options); err != nil {
				return nil, err
			}
		}
	}
	return cert, nil
}

// Caller holds peerMu while serving. Pools and TLS configurations are never mutated after publication.
func (n *node) installPeerLocked(peer peerConfig, pool *x509.CertPool) {
	if previous := n.peers[peer.ID]; previous != nil {
		previous.CloseIdleConnections()
	}
	pin := peer.Fingerprint
	clientTLS := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool,
		Certificates: n.tls.Certificates, VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || certificateDigest(cs.PeerCertificates[0].Raw) != pin {
				return errPeerIdentity
			}
			return nil
		}}
	// A manually trusted leaf may have a different issuer from the advertised CA names.
	clientTLS.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &n.tls.Certificates[0], nil }
	// Keep enough idle TLS connections for the bounded multi-LAN fan-out. With
	// only two idle slots, the fourth request on each advertised origin would
	// repeatedly pay a TLS handshake after every range batch.
	n.peers[peer.ID] = &http.Client{Transport: &http.Transport{TLSClientConfig: clientTLS,
		DialContext:         lanDialContext(n.lanSources),
		TLSHandshakeTimeout: 5 * time.Second, MaxIdleConnsPerHost: 8, MaxConnsPerHost: 8, IdleConnTimeout: 30 * time.Second},
		Timeout: 15 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	n.origins[peer.ID], n.peerIDs[peer.Fingerprint], n.peerInfo[peer.ID] = peer.Origin, peer.ID, peer
	n.peerOrigins[peer.ID] = append([]string{peer.Origin}, peer.AlternateOrigins...)
}

func (n *node) checkNewPeerLocked(identity nodeIdentity) error {
	localOrigins := append([]string{n.cfg.Origin}, n.cfg.AlternateOrigins...)
	newOrigins := append([]string{identity.Origin}, identity.AlternateOrigins...)
	if len(n.peers) >= maxPeers || identity.ID == n.cfg.NodeID || slices.Contains(localOrigins, identity.Origin) ||
		identity.Fingerprint == n.identity.Fingerprint || n.peers[identity.ID] != nil || n.peerIDs[identity.Fingerprint] != "" {
		return errors.New("peer registration conflicts with an existing node")
	}
	for _, origin := range newOrigins {
		if slices.Contains(localOrigins, origin) {
			return errors.New("peer origin is already registered")
		}
	}
	for _, existing := range n.peerOrigins {
		for _, origin := range append([]string{identity.Origin}, identity.AlternateOrigins...) {
			if slices.Contains(existing, origin) {
				return errors.New("peer origin is already registered")
			}
		}
	}
	return nil
}

func (n *node) activatePeerLocked(identity nodeIdentity, cert *x509.Certificate) {
	pool := n.trustPool.Clone()
	pool.AddCert(cert)
	n.installPeerLocked(peerConfig{ID: identity.ID, Origin: identity.Origin, AlternateOrigins: identity.AlternateOrigins, Fingerprint: identity.Fingerprint}, pool)
	serverTLS := n.peerTLS.Clone()
	serverTLS.ClientCAs = pool
	n.trustPool, n.peerTLS = pool, serverTLS
	n.peerCerts[identity.ID] = cert
}

func (n *node) loadPeerRegistrations(db *sql.DB) error {
	rows, err := db.Query("SELECT key, value FROM settings WHERE key LIKE 'peer-registration/%' ORDER BY key")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return err
		}
		var identity nodeIdentity
		if len(raw) > 16<<10 || parseJSON(strings.NewReader(raw), &identity) != nil || key != peerRegistrationPrefix+identity.ID {
			return errors.New("invalid saved peer registration; preserve the state database")
		}
		cert, err := validatePeerIdentity(identity, false)
		if err != nil {
			return err
		}
		if previous, exists := n.peerInfo[identity.ID]; exists {
			if previous.Origin != identity.Origin || previous.Fingerprint != identity.Fingerprint {
				return errors.New("file and saved peer registrations disagree")
			}
		} else if err := n.checkNewPeerLocked(identity); err != nil {
			return err
		}
		n.activatePeerLocked(identity, cert)
	}
	return rows.Err()
}

func (n *node) registerPeer(input peerRegistration) (int, error) {
	if input.ConfirmedFingerprint != input.Identity.Fingerprint {
		return 400, errors.New("먼저 상대 서버의 인증서 지문을 대조하세요.")
	}
	cert, err := validatePeerIdentity(input.Identity, true)
	if err != nil {
		return 400, errors.New("서버 등록 정보와 인증서가 유효하지 않습니다.")
	}
	n.peerMu.Lock()
	defer n.peerMu.Unlock()
	if err := n.checkNewPeerLocked(input.Identity); err != nil {
		return 409, errors.New("동일한 서버, 주소 또는 인증서가 이미 등록되어 있습니다.")
	}
	raw, err := json.Marshal(input.Identity)
	if err != nil {
		return 500, err
	}
	if _, err := n.jobs.db.Exec("INSERT INTO settings(key,value) VALUES(?,?)", peerRegistrationPrefix+input.Identity.ID, string(raw)); err != nil {
		return 500, errors.New("서버 등록 저장 결과를 확인할 수 없습니다. 설정을 새로고침하세요.")
	}
	n.activatePeerLocked(input.Identity, cert)
	return 200, nil
}

func (n *node) peerNames() []string {
	n.peerMu.RLock()
	defer n.peerMu.RUnlock()
	names := make([]string, 0, len(n.peers))
	for id := range n.peers {
		names = append(names, id)
	}
	slices.Sort(names)
	return names
}

func (n *node) hasPeer(id string) bool {
	n.peerMu.RLock()
	defer n.peerMu.RUnlock()
	return n.peers[id] != nil && !n.peerDraining[id]
}

func (n *node) sourceIdentity(id string) string {
	n.peerMu.RLock()
	defer n.peerMu.RUnlock()
	info, ok := n.peerInfo[id]
	if !ok || n.peerDraining[id] {
		return ""
	}
	return endpointIdentity(info.ID, info.Origin, info.AlternateOrigins, info.Fingerprint)
}

func endpointIdentity(id, origin string, alternate []string, fingerprint string) string {
	if len(alternate) == 0 {
		return shaHex([]byte("ntm-source-v1\n" + id + "\n" + origin + "\n" + fingerprint))
	}
	return shaHex([]byte("ntm-source-v2\n" + id + "\n" + origin + "\n" + strings.Join(alternate, "\n") + "\n" + fingerprint))
}
func (n *node) uploadTargetIdentity(id string) string {
	if id == n.cfg.NodeID {
		return endpointIdentity(n.identity.ID, n.identity.Origin, n.identity.AlternateOrigins, n.identity.Fingerprint)
	}
	return n.sourceIdentity(id)
}

// An absent expectation keeps older explicit API requests compatible. The GUI
// always supplies the identity it used to obtain the displayed file list.
func (n *node) matchesExpectedNode(id, expected string) bool {
	return expected == "" || hexDigest(expected) && expected == n.uploadTargetIdentity(id)
}

func (n *node) filePeer(id string) bool {
	for _, peer := range n.cfg.Peers {
		if peer.ID == id {
			return true
		}
	}
	return false
}

// Jobs take the jobs lock before the peer lock too. In-flight handlers and response
// bodies keep their registration alive until all authorized file I/O has finished.
func (n *node) removePeer(id, fingerprint, origin string) (int, error) {
	n.jobs.mu.Lock()
	defer n.jobs.mu.Unlock()
	n.peerMu.Lock()
	defer n.peerMu.Unlock()
	info, exists := n.peerInfo[id]
	if !exists || info.Fingerprint != fingerprint || info.Origin != origin {
		return 409, errors.New("현재 등록 정보와 지문을 다시 확인하세요.")
	}
	if n.filePeer(id) {
		return 409, errors.New("설정 파일에서 등록한 서버는 해당 파일에서 변경한 후 다시 시작하세요.")
	}
	for _, job := range n.jobs.items {
		if job.Spec.Source.Node == id && (job.State == "running" || job.State == "queued" || job.State == "reconnecting") {
			return 409, errors.New("이 서버의 전송을 일시정지한 뒤 등록을 해제하세요.")
		}
	}
	// Stop new remote reads before waiting for existing work, preventing starvation.
	n.peerDraining[id] = true
	if n.peerInFlight[id] != 0 {
		return 409, errPeerBusy
	}
	result, err := n.jobs.db.Exec("DELETE FROM settings WHERE key=?", peerRegistrationPrefix+id)
	if err != nil {
		return 500, errors.New("등록 해제 저장 결과가 불확실합니다. 서버를 다시 시작해 확인하세요.")
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return 500, errors.New("등록 해제 결과가 불확실합니다. 서버를 다시 시작해 확인하세요.")
	}
	n.peers[id].CloseIdleConnections()
	delete(n.peers, id)
	delete(n.origins, id)
	delete(n.peerOrigins, id)
	delete(n.peerNextOrigin, id)
	delete(n.originBackoff, id)
	delete(n.peerIDs, info.Fingerprint)
	delete(n.peerInfo, id)
	delete(n.peerCerts, id)
	delete(n.peerDraining, id)
	pool := n.baseTrustPool.Clone()
	for _, cert := range n.peerCerts {
		pool.AddCert(cert)
	}
	serverTLS := n.peerTLS.Clone()
	serverTLS.ClientCAs = pool
	n.trustPool, n.peerTLS = pool, serverTLS
	return 200, nil
}

func (n *node) connectionRoutes(admin, peer func(string, http.HandlerFunc)) {
	admin("GET /api/identity", func(w http.ResponseWriter, _ *http.Request) { sendJSON(w, 200, n.identity) })
	peer("GET /peer/identity", func(w http.ResponseWriter, _ *http.Request) { sendJSON(w, 200, n.identity) })
	admin("GET /api/settings", func(w http.ResponseWriter, _ *http.Request) {
		n.peerMu.RLock()
		type peerView struct {
			peerConfig
			Removable bool `json:"removable"`
			Draining  bool `json:"draining"`
		}
		peers := make([]peerView, 0, len(n.peerInfo))
		for _, info := range n.peerInfo {
			peers = append(peers, peerView{info, !n.filePeer(info.ID), n.peerDraining[info.ID]})
		}
		n.peerMu.RUnlock()
		slices.SortFunc(peers, func(a, b peerView) int { return strings.Compare(a.ID, b.ID) })
		sendJSON(w, 200, map[string]any{"identity": n.identity, "shares": n.shareList(), "peers": peers})
	})
	admin("POST /api/peers", func(w http.ResponseWriter, r *http.Request) {
		var input peerRegistration
		if !readJSON(w, r, &input) {
			return
		}
		status, err := n.registerPeer(input)
		if err != nil {
			fail(w, status, err.Error())
			return
		}
		sendJSON(w, 200, true)
	})
	admin("POST /api/peers/remove", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			ID          string `json:"id"`
			Fingerprint string `json:"fingerprint"`
			Origin      string `json:"origin"`
		}
		if !readJSON(w, r, &input) {
			return
		}
		if !ident.MatchString(input.ID) || !hexDigest(input.Fingerprint) || !validOrigin(input.Origin) {
			fail(w, 400, "서버와 지문을 확인하세요.")
			return
		}
		deadline := time.NewTimer(6 * time.Second)
		defer deadline.Stop()
		retry := time.NewTicker(100 * time.Millisecond)
		defer retry.Stop()
		status, err := n.removePeer(input.ID, input.Fingerprint, input.Origin)
		for errors.Is(err, errPeerBusy) {
			select {
			case <-r.Context().Done():
				return
			case <-deadline.C:
				fail(w, status, err.Error())
				return
			case <-retry.C:
				if r.Context().Err() != nil {
					return
				}
				status, err = n.removePeer(input.ID, input.Fingerprint, input.Origin)
			}
		}
		if err != nil {
			fail(w, status, err.Error())
			return
		}
		sendJSON(w, 200, true)
	})
	admin("GET /api/peers/status", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("node")
		n.peerMu.RLock()
		info, exists := n.peerInfo[id]
		draining := n.peerDraining[id]
		n.peerMu.RUnlock()
		if !exists {
			fail(w, 404, "등록된 서버를 선택하세요.")
			return
		}
		if draining {
			sendJSON(w, 200, map[string]string{"id": id, "state": "draining"})
			return
		}
		var other nodeIdentity
		err := n.peerJSON(r.Context(), id, "GET", "/peer/identity", nil, &other)
		state := "connected"
		var rejection *peerRejection
		switch {
		case errors.Is(err, errPeerIdentity):
			state = "identity_mismatch"
		case errors.As(err, &rejection):
			state = "registration_rejected"
		case err != nil:
			state = "unavailable"
		case other.ID != id || other.Origin != info.Origin || other.Fingerprint != info.Fingerprint || other.Version != 1:
			state = "identity_mismatch"
		}
		sendJSON(w, 200, map[string]string{"id": id, "state": state})
	})
}
