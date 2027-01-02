package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type discoveryVolume struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	DSMPath string `json:"dsm_path"`
}
type discoveryConfig struct {
	Origin        string            `json:"origin"`
	CAFile        string            `json:"ca_file,omitempty"`
	ConnectIP     string            `json:"connect_ip,omitempty"`
	Volumes       []discoveryVolume `json:"volumes"`
	MountedShares []discoveryVolume `json:"mounted_shares,omitempty"`
	// Runtime-only mode for explicitly mounted shares. Never decoded from JSON.
	mountedOnly bool
}

var dsmVolumePath = regexp.MustCompile(`^/volume[1-9][0-9]*$`)
var dsmCGIPath = regexp.MustCompile(`^[A-Za-z0-9_/-]+\.cgi$`)

func (c discoveryConfig) validate(node config) error {
	if err := c.validateMetadata(node); err != nil {
		return err
	}
	if c.CAFile != "" {
		info, err := os.Lstat(c.CAFile)
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("DSM trust file must exist as a regular file")
		}
	}
	for _, mappings := range [][]discoveryVolume{c.Volumes, c.MountedShares} {
		for _, mapping := range mappings {
			if _, err := realDirectory(mapping.Path); err != nil {
				return err
			}
		}
	}
	return nil
}

// Metadata validation deliberately performs no file access. An offline private
// backup must preserve discovery configuration without touching DSM mounts.
func (c discoveryConfig) validateMetadata(node config) error {
	if len(c.Volumes)+len(c.MountedShares) == 0 || len(c.Volumes) > 16 || len(c.MountedShares) > 64 {
		return errors.New("discovery requires a distinct HTTPS DSM origin and mounted volume or scoped share mappings")
	}
	if c.mountedOnly {
		if c.Origin != "" || c.CAFile != "" || c.ConnectIP != "" || len(c.Volumes) != 0 {
			return errors.New("mounted-only discovery requires scoped shares and no DSM connection")
		}
	} else if !validOrigin(c.Origin) || c.Origin == node.Origin {
		return errors.New("discovery requires a distinct HTTPS DSM origin")
	}
	u, _ := url.Parse(c.Origin)
	if c.ConnectIP != "" {
		ip := net.ParseIP(c.ConnectIP)
		if ip == nil || ip.String() != c.ConnectIP || ip.IsUnspecified() || ip.IsMulticast() ||
			runtime.GOOS == "windows" && !ip.IsLoopback() {
			return errors.New("invalid fixed DSM connection address")
		}
	}
	if !c.mountedOnly && runtime.GOOS == "windows" && !net.ParseIP(u.Hostname()).IsLoopback() {
		return errors.New("native Windows discovery requires a loopback DSM fixture")
	}
	if c.CAFile != "" {
		if !filepath.IsAbs(c.CAFile) || filepath.Clean(c.CAFile) != c.CAFile {
			return errors.New("DSM trust file must be absolute")
		}
	}
	ids, hostPaths := map[string]bool{}, map[string]bool{}
	mappings := append(append([]discoveryVolume{}, c.Volumes...), c.MountedShares...)
	for i, volume := range mappings {
		validHostPath := dsmVolumePath.MatchString(volume.DSMPath)
		if i >= len(c.Volumes) {
			validHostPath = validDSMSharePath(volume.DSMPath)
		}
		if !ident.MatchString(volume.ID) || ids[volume.ID] || !validHostPath || hostPaths[volume.DSMPath] || !filepath.IsAbs(volume.Path) || filepath.Clean(volume.Path) != volume.Path || filepath.VolumeName(volume.Path)+string(os.PathSeparator) == volume.Path {
			return errors.New("invalid discovery volume mapping")
		}
		for _, previous := range mappings[:i] {
			if contains(previous.Path, volume.Path) || contains(volume.Path, previous.Path) ||
				strings.HasPrefix(volume.DSMPath+"/", previous.DSMPath+"/") || strings.HasPrefix(previous.DSMPath+"/", volume.DSMPath+"/") {
				return errors.New("discovery mappings must have disjoint container and DSM paths")
			}
		}
		ids[volume.ID], hostPaths[volume.DSMPath] = true, true
	}
	return nil
}

func validDSMSharePath(value string) bool {
	name := path.Base(value)
	return path.Clean(value) == value && dsmVolumePath.MatchString(path.Dir(value)) && validName(name) &&
		!reservedDSMShare(name)
}

// A DSM share list is an input, not an authorization boundary. Exclude
// reserved names before mapping them even if the server reports unusual case.
func reservedDSMShare(name string) bool {
	return strings.HasPrefix(name, "@") || strings.HasPrefix(name, "#") ||
		strings.EqualFold(name, "home") || strings.EqualFold(name, "homes")
}

// Mapping metadata grants no mount or permission. Exact scoped mappings take
// only the explicitly mounted root; no sibling directory is ever searched.
func (c discoveryConfig) mappedShare(dsmPath string) (string, string, bool) {
	if !validDSMSharePath(dsmPath) {
		return "", "", false
	}
	for _, share := range c.MountedShares {
		if share.DSMPath == dsmPath {
			return share.ID, share.Path, true
		}
	}
	for _, volume := range c.Volumes {
		if volume.DSMPath == path.Dir(dsmPath) {
			return volume.ID, filepath.Join(volume.Path, path.Base(dsmPath)), true
		}
	}
	return "", "", false
}

type discoveryCredentials struct {
	Account  string `json:"account"`
	Password string `json:"password"`
	OTP      string `json:"otp,omitempty"`
}
type discoveredShare struct {
	Name          string `json:"name"`
	DSMPath       string `json:"dsm_path"`
	Volume        string `json:"volume,omitempty"`
	ContainerPath string `json:"container_path,omitempty"`
	State         string `json:"state"`
	ExportID      string `json:"export_id,omitempty"`
	ApprovalToken string `json:"approval_token,omitempty"`
}
type discoveryResult struct {
	Shares          []discoveredShare `json:"shares"`
	ScannedAt       time.Time         `json:"scanned_at"`
	LogoutConfirmed bool              `json:"logout_confirmed"`
	Source          string            `json:"source,omitempty"`
}
type discoveryScanner struct {
	cfg    discoveryConfig
	node   config
	client *http.Client
	mu     sync.Mutex
	last   time.Time
}

type noDiscoveryNetwork struct{}

func (noDiscoveryNetwork) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("DSM network access is disabled")
}

func newDiscoveryScanner(c discoveryConfig, node config) (*discoveryScanner, error) {
	if err := c.validate(node); err != nil {
		return nil, err
	}
	if c.mountedOnly {
		return &discoveryScanner{cfg: c, node: node, client: &http.Client{Transport: noDiscoveryNetwork{}}}, nil
	}
	settings := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CAFile != "" {
		raw, err := os.ReadFile(c.CAFile)
		if err != nil || len(raw) > 128<<10 {
			return nil, errors.New("cannot read DSM trust material")
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(raw) {
			return nil, errors.New("invalid DSM trust material")
		}
		settings.RootCAs = pool
	}
	transport := &http.Transport{TLSClientConfig: settings, TLSHandshakeTimeout: 5 * time.Second, MaxIdleConnsPerHost: 1, IdleConnTimeout: 10 * time.Second}
	if c.ConnectIP != "" {
		u, _ := url.Parse(c.Origin)
		port := u.Port()
		if port == "" {
			port = "443"
		}
		expected := net.JoinHostPort(u.Hostname(), port)
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			if network != "tcp" || address != expected {
				return nil, errors.New("DSM connection origin changed")
			}
			dialer := &net.Dialer{Timeout: 5 * time.Second}
			// TLS still verifies the original HTTPS hostname, never the override IP.
			return dialer.DialContext(ctx, network, net.JoinHostPort(c.ConnectIP, port))
		}
	}
	client := &http.Client{Timeout: 8 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &discoveryScanner{cfg: c, node: node, client: client}, nil
}

type dsmReply struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   struct {
		Code int `json:"code"`
	} `json:"error"`
}

type dsmAPIError struct{ Code int }

func (e dsmAPIError) Error() string { return fmt.Sprintf("DSM API request rejected (code %d)", e.Code) }

func validDSMPath(cgi string) bool {
	return dsmCGIPath.MatchString(cgi) && !strings.HasPrefix(cgi, "/") && path.Clean(cgi) == cgi
}

// Passwords and session IDs are sent in HTTPS POST bodies, never in URLs or logs.
func (s *discoveryScanner) call(ctx context.Context, cgi string, values url.Values, output any) error {
	if !validDSMPath(cgi) {
		return errors.New("DSM returned an invalid API path")
	}
	encoded := []byte(values.Encode())
	defer clear(encoded)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.Origin+"/webapi/"+cgi, bytes.NewReader(encoded))
	if err != nil {
		return errors.New("cannot prepare DSM request")
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := s.client.Do(r)
	if err != nil {
		return errors.New("DSM HTTPS connection or certificate verification failed")
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return errors.New("DSM returned an unexpected HTTP status")
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, (2<<20)+1))
	defer clear(raw)
	if err != nil || len(raw) > 2<<20 {
		return errors.New("DSM response was incomplete or too large")
	}
	var reply dsmReply
	if json.Unmarshal(raw, &reply) != nil {
		return errors.New("invalid DSM API response")
	}
	if !reply.Success {
		return dsmAPIError{reply.Error.Code}
	}
	if output != nil && json.Unmarshal(reply.Data, output) != nil {
		return errors.New("invalid DSM API result")
	}
	return nil
}

type dsmAPI struct {
	Path string `json:"path"`
	Min  int    `json:"minVersion"`
	Max  int    `json:"maxVersion"`
}
type dsmShare struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	IsDir      bool   `json:"isdir"`
	Additional struct {
		RealPath string `json:"real_path"`
		Perm     struct {
			ShareRight string `json:"share_right"`
			Advanced   struct {
				DisableList     bool `json:"disable_list"`
				DisableDownload bool `json:"disable_download"`
			} `json:"adv_right"`
		} `json:"perm"`
	} `json:"additional"`
}

func (s *discoveryScanner) mapShare(share dsmShare) discoveredShare {
	if !validName(share.Name) {
		return discoveredShare{Name: "유효하지 않은 공유 이름", State: "excluded"}
	}
	row := discoveredShare{Name: share.Name, DSMPath: share.Additional.RealPath, State: "unmapped"}
	if !share.IsDir || len(share.Additional.RealPath) > 4096 || share.Path != "/"+share.Name || path.Clean(share.Additional.RealPath) != share.Additional.RealPath || !dsmVolumePath.MatchString(path.Dir(share.Additional.RealPath)) || path.Base(share.Additional.RealPath) != share.Name {
		return discoveredShare{Name: share.Name, State: "excluded"}
	}
	if reservedDSMShare(share.Name) {
		row.State = "excluded"
		return row
	}
	if share.Additional.Perm.ShareRight != "RO" && share.Additional.Perm.ShareRight != "RW" || share.Additional.Perm.Advanced.DisableList || share.Additional.Perm.Advanced.DisableDownload {
		row.State = "restricted"
		return row
	}
	if id, containerPath, mapped := s.cfg.mappedShare(share.Additional.RealPath); mapped {
		row.Volume, row.ContainerPath = id, containerPath
		if contains(row.ContainerPath, s.node.StateDir) || contains(s.node.StateDir, row.ContainerPath) {
			row.State = "excluded"
			return row
		}
		for _, private := range []string{s.node.TLSKey, s.node.AdminHashFile, s.node.TLSCert} {
			if contains(row.ContainerPath, private) {
				row.State = "excluded"
				return row
			}
		}
		resolved, err := realDirectory(row.ContainerPath)
		if err != nil {
			row.State = "unavailable"
			return row
		}
		row.State = "candidate"
		for _, configured := range s.node.Exports {
			if contains(configured.Path, resolved) && contains(resolved, configured.Path) {
				row.State, row.ExportID = "configured", configured.ID
				break
			}
		}
		return row
	}
	return row
}

func (s *discoveryScanner) scan(ctx context.Context, credentials discoveryCredentials) (result discoveryResult, err error) {
	if len(credentials.Account) == 0 || len(credentials.Account) > 256 || len(credentials.Password) == 0 || len(credentials.Password) > 1024 || len(credentials.OTP) > 8 {
		return result, errors.New("DSM account, password or OTP length is invalid")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var api map[string]dsmAPI
	if err := s.call(ctx, "query.cgi", url.Values{"api": {"SYNO.API.Info"}, "version": {"1"}, "method": {"query"}, "query": {"SYNO.API.Auth,SYNO.FileStation.List"}}, &api); err != nil {
		return result, err
	}
	auth, list := api["SYNO.API.Auth"], api["SYNO.FileStation.List"]
	version := min(7, auth.Max)
	if auth.Min < 1 || list.Min < 1 || version < 2 || version < auth.Min || list.Min > 2 || list.Max < 2 || !validDSMPath(auth.Path) || !validDSMPath(list.Path) {
		return result, errors.New("DSM authentication or shared-folder API version is unsupported")
	}
	var login struct {
		SID string `json:"sid"`
	}
	if credentials.OTP != "" && version < 3 {
		return result, errors.New("DSM authentication API does not support the supplied OTP")
	}
	values := url.Values{"api": {"SYNO.API.Auth"}, "version": {strconv.Itoa(version)}, "method": {"login"}, "account": {credentials.Account}, "passwd": {credentials.Password}, "session": {"FileStation"}, "format": {"sid"}}
	if credentials.OTP != "" {
		values.Set("otp_code", credentials.OTP)
	}
	if err := s.call(ctx, auth.Path, values, &login); err != nil {
		var rejected dsmAPIError
		if !errors.As(err, &rejected) {
			return result, errors.New("DSM 로그인 결과가 불확실합니다. 세션 생성 여부를 DSM에서 확인하세요.")
		}
		return result, err
	}
	values.Del("passwd")
	values.Del("otp_code")
	credentials.Password, credentials.OTP = "", ""
	if login.SID == "" {
		return result, errors.New("DSM 로그인 응답에 세션 ID가 없어 종료 여부를 확인할 수 없습니다.")
	}
	defer func() {
		logoutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		logoutErr := s.call(logoutCtx, auth.Path, url.Values{"api": {"SYNO.API.Auth"}, "version": {strconv.Itoa(version)}, "method": {"logout"}, "session": {"FileStation"}, "_sid": {login.SID}}, nil)
		login.SID = ""
		if logoutErr != nil {
			result = discoveryResult{}
			err = errors.New("DSM session logout could not be confirmed")
		} else if err == nil {
			result.LogoutConfirmed = true
		}
	}()
	if len(login.SID) > 4096 {
		return result, errors.New("DSM returned an oversized session identifier")
	}
	result.Shares = []discoveredShare{}
	seen := make(map[string]bool)
	expectedTotal := -1
	for offset := 0; offset < 1000; {
		var page struct {
			Offset *int       `json:"offset"`
			Total  *int       `json:"total"`
			Shares []dsmShare `json:"shares"`
		}
		if err := s.call(ctx, list.Path, url.Values{"api": {"SYNO.FileStation.List"}, "version": {"2"}, "method": {"list_share"}, "additional": {`["real_path","perm","volume_status"]`}, "offset": {strconv.Itoa(offset)}, "limit": {"100"}, "_sid": {login.SID}}, &page); err != nil {
			return result, err
		}
		if page.Offset == nil || page.Total == nil || page.Shares == nil {
			return result, errors.New("DSM shared-folder response is missing required fields")
		}
		pageOffset, pageTotal := *page.Offset, *page.Total
		if pageOffset != offset || pageTotal < offset || pageTotal > 1000 || len(page.Shares) > 100 || len(page.Shares) == 0 && offset != pageTotal {
			return result, errors.New("DSM pagination was inconsistent")
		}
		if expectedTotal != -1 && pageTotal != expectedTotal {
			return result, errors.New("DSM shared-folder count changed during pagination")
		}
		expectedTotal = pageTotal
		for _, share := range page.Shares {
			if err := ctx.Err(); err != nil {
				return result, errors.New("DSM 공유 검색이 취소되었거나 시간을 초과했습니다.")
			}
			if seen[share.Path] {
				return result, errors.New("DSM returned duplicate shared-folder entries")
			}
			seen[share.Path] = true
			result.Shares = append(result.Shares, s.mapShare(share))
		}
		offset += len(page.Shares)
		if offset == pageTotal {
			result.ScannedAt = time.Now()
			return result, nil
		}
		if offset > pageTotal {
			return result, errors.New("DSM shared-folder count changed during pagination")
		}
	}
	return result, errors.New("DSM shared-folder limit exceeded")
}

func (n *node) discoveryRoutes(admin func(string, http.HandlerFunc)) {
	n.shareApprovalRoutes(admin)
	admin("GET /api/discovery/mounted", func(w http.ResponseWriter, r *http.Request) {
		if n.discovery == nil {
			sendJSON(w, 200, discoveryResult{Shares: []discoveredShare{}, Source: "mounted"})
			return
		}
		if !n.discovery.mu.TryLock() {
			fail(w, 429, "공유 폴더를 확인하고 있습니다. 잠시 후 다시 열어 주세요.")
			return
		}
		defer n.discovery.mu.Unlock()
		result, err := n.mountedShareCandidates(r.Context())
		if err != nil {
			fail(w, 409, "연결된 공유의 경로나 접근 권한을 확인할 수 없습니다.")
			return
		}
		sendJSON(w, 200, result)
	})
	admin("GET /api/discovery", func(w http.ResponseWriter, _ *http.Request) {
		if n.discovery == nil {
			sendJSON(w, 200, map[string]any{"enabled": false, "volumes": []discoveryVolume{}, "mounted_shares": []discoveryVolume{}})
			return
		}
		sendJSON(w, 200, map[string]any{"enabled": !n.discovery.cfg.mountedOnly, "origin": n.discovery.cfg.Origin, "volumes": n.discovery.cfg.Volumes, "mounted_shares": n.discovery.cfg.MountedShares})
	})
	admin("POST /api/discovery/scan", func(w http.ResponseWriter, r *http.Request) {
		if n.discovery == nil || n.discovery.cfg.mountedOnly {
			fail(w, 409, "먼저 DSM 주소와 연결할 공유 또는 볼륨 경로를 설정하세요.")
			return
		}
		var credentials discoveryCredentials
		if !readJSON(w, r, &credentials) {
			return
		}
		if !n.discovery.mu.TryLock() {
			fail(w, 429, "공유 검색이 진행 중입니다.")
			return
		}
		defer n.discovery.mu.Unlock()
		if time.Since(n.discovery.last) < 2*time.Second {
			fail(w, 429, "잠시 후 공유 검색을 다시 시도하세요.")
			return
		}
		n.discovery.last = time.Now()
		result, err := n.discovery.scan(r.Context(), credentials)
		credentials.Password, credentials.OTP = "", ""
		if err == nil {
			err = n.issueShareCandidates(&result)
		}
		if err != nil {
			fail(w, 502, err.Error())
			return
		}
		sendJSON(w, 200, result)
	})
}

// Exact operator-configured mounts, not a DSM API scan or a permission grant.
// No parent/sibling enumeration, network request or DSM credential is used.
// Reuse the same held-root identity, private-object exclusion and one-time RO
// approval as authenticated DSM discovery. No export is silently published.
func (n *node) mountedShareCandidates(ctx context.Context) (discoveryResult, error) {
	result := discoveryResult{Shares: []discoveredShare{}, Source: "mounted", ScannedAt: time.Now()}
	if n.discovery == nil {
		return result, nil
	}
	for _, mapping := range n.discovery.cfg.MountedShares {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		row := discoveredShare{Name: path.Base(mapping.DSMPath), DSMPath: mapping.DSMPath,
			Volume: mapping.ID, ContainerPath: mapping.Path, State: "candidate"}
		if !validDSMSharePath(mapping.DSMPath) {
			return result, errPath
		}
		if _, err := realDirectory(mapping.Path); err != nil {
			row.State = "unavailable"
		}
		result.Shares = append(result.Shares, row)
	}
	if err := n.issueShareCandidates(&result); err != nil {
		return result, err
	}
	return result, nil
}
