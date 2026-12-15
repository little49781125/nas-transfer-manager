package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type dsmFixture struct {
	mu                             sync.Mutex
	logins, logouts                int
	duplicate, failLogout, badPath bool
	unknownLogin                   bool
	missingPage                    bool
	shares                         []dsmShare
}

func (f *dsmFixture) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Method != "POST" || r.URL.RawQuery != "" || r.ParseForm() != nil {
		w.WriteHeader(400)
		return
	}
	data := any(map[string]any{})
	switch r.Form.Get("method") {
	case "query":
		authPath := "auth.cgi"
		if f.badPath {
			authPath = "../outside.cgi"
		}
		data = map[string]any{"SYNO.API.Auth": map[string]any{"path": authPath, "minVersion": 2, "maxVersion": 7}, "SYNO.FileStation.List": map[string]any{"path": "entry.cgi", "minVersion": 2, "maxVersion": 2}}
	case "login":
		f.logins++
		if f.unknownLogin {
			w.Write([]byte(`{"success":true,"data":`))
			return
		}
		if r.Form.Get("passwd") != "synthetic DSM password" || r.Form.Get("format") != "sid" {
			json.NewEncoder(w).Encode(map[string]any{"success": false, "error": map[string]int{"code": 400}})
			return
		}
		data = map[string]string{"sid": "synthetic-session-only"}
	case "list_share":
		if f.missingPage {
			data = map[string]any{}
			break
		}
		if r.Form.Get("_sid") != "synthetic-session-only" {
			w.WriteHeader(403)
			return
		}
		offset, _ := strconv.Atoi(r.Form.Get("offset"))
		end := min(offset+2, len(f.shares))
		if offset > len(f.shares) {
			w.WriteHeader(400)
			return
		}
		shares := f.shares[offset:end]
		if f.duplicate && offset > 0 {
			shares = []dsmShare{f.shares[0]}
		}
		data = map[string]any{"offset": offset, "total": len(f.shares), "shares": shares}
	case "logout":
		f.logouts++
		if f.failLogout {
			w.WriteHeader(500)
			return
		}
	default:
		w.WriteHeader(400)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
}

func shareFixture(name, realPath string) dsmShare {
	share := dsmShare{Name: name, Path: "/" + name, IsDir: true}
	share.Additional.RealPath = realPath
	share.Additional.Perm.ShareRight = "RO"
	return share
}

func discoveryFixture(t *testing.T, fixture *dsmFixture) (discoveryConfig, config) {
	t.Helper()
	root := t.TempDir()
	volume := filepath.Join(root, "mounted")
	if err := os.Mkdir(volume, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"existing", "new-photos", "homes", "@system"} {
		if err := os.Mkdir(filepath.Join(volume, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewTLSServer(http.HandlerFunc(fixture.handler))
	t.Cleanup(server.Close)
	ca := filepath.Join(root, "dsm.pem")
	if err := os.WriteFile(ca, []byte(certificatePEM(server.Certificate().Raw)), 0600); err != nil {
		t.Fatal(err)
	}
	return discoveryConfig{Origin: server.URL, CAFile: ca, Volumes: []discoveryVolume{{ID: "v1", Path: volume, DSMPath: "/volume1"}}},
		config{Origin: "https://127.0.0.1:1", StateDir: filepath.Join(root, "app", "state"), TLSKey: filepath.Join(root, "app", "tls.key"), TLSCert: filepath.Join(root, "app", "tls.pem"), AdminHashFile: filepath.Join(root, "app", "admin.hash"), Exports: []exportConfig{{ID: "existing", Path: filepath.Join(volume, "existing")}}}
}

func TestDSMDiscoveryUsesTLSPostPaginationAndLogsOutWithoutEnablingShares(t *testing.T) {
	fixture := &dsmFixture{shares: []dsmShare{shareFixture("existing", "/volume1/existing"), shareFixture("new-photos", "/volume1/new-photos"), shareFixture("homes", "/volume1/homes"), shareFixture("@system", "/volume1/@system"), shareFixture("unmounted", "/volume2/unmounted"), shareFixture("etc", "/etc")}}
	cfg, node := discoveryFixture(t, fixture)
	scanner, err := newDiscoveryScanner(cfg, node)
	if err != nil {
		t.Fatal(err)
	}
	defer scanner.client.CloseIdleConnections()
	result, err := scanner.scan(context.Background(), discoveryCredentials{Account: "fixture", Password: "synthetic DSM password"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.LogoutConfirmed || len(result.Shares) != 6 || fixture.logins != 1 || fixture.logouts != 1 {
		t.Fatal("incomplete discovery/logout", fixture.logins, fixture.logouts)
	}
	expected := []string{"configured", "candidate", "excluded", "excluded", "unmapped", "excluded"}
	for i, state := range expected {
		if result.Shares[i].State != state {
			t.Fatal(i, result.Shares[i].State, state)
		}
	}
	if len(node.Exports) != 1 || result.Shares[0].ExportID != "existing" {
		t.Fatal("discovery expanded file access")
	}
	if _, err := os.Stat(filepath.Join(cfg.Volumes[0].Path, "new-photos", stageDir)); !os.IsNotExist(err) {
		t.Fatal("discovery wrote share contents", err)
	}
}

func TestDSMDiscoveryFailureStillLogsOutAndNeverReturnsSession(t *testing.T) {
	for _, mode := range []string{"duplicate", "logout", "missing"} {
		t.Run(mode, func(t *testing.T) {
			fixture := &dsmFixture{shares: []dsmShare{shareFixture("existing", "/volume1/existing"), shareFixture("new-photos", "/volume1/new-photos"), shareFixture("third", "/volume1/third")}, duplicate: mode == "duplicate", failLogout: mode == "logout", missingPage: mode == "missing"}
			cfg, node := discoveryFixture(t, fixture)
			scanner, err := newDiscoveryScanner(cfg, node)
			if err != nil {
				t.Fatal(err)
			}
			defer scanner.client.CloseIdleConnections()
			result, err := scanner.scan(context.Background(), discoveryCredentials{Account: "fixture", Password: "synthetic DSM password"})
			if err == nil || fixture.logouts != 1 || strings.Contains(err.Error(), "synthetic-session") || strings.Contains(err.Error(), "synthetic DSM password") {
				t.Fatal("failure cleanup or sanitization failed", err)
			}
			if mode == "logout" && (result.LogoutConfirmed || len(result.Shares) != 0) {
				t.Fatal("unconfirmed logout reported as complete")
			}
		})
	}
}

func TestDSMDiscoveryRefusesUntrustedTLSAndPathManipulationBeforeLogin(t *testing.T) {
	for _, mode := range []string{"tls", "path"} {
		t.Run(mode, func(t *testing.T) {
			fixture := &dsmFixture{badPath: mode == "path"}
			cfg, node := discoveryFixture(t, fixture)
			if mode == "tls" {
				cfg.CAFile = ""
			}
			scanner, err := newDiscoveryScanner(cfg, node)
			if err != nil {
				t.Fatal(err)
			}
			defer scanner.client.CloseIdleConnections()
			if _, err := scanner.scan(context.Background(), discoveryCredentials{Account: "fixture", Password: "synthetic DSM password"}); err == nil || fixture.logins != 0 {
				t.Fatal("unsafe endpoint received credentials", err)
			}
		})
	}
}

func TestDSMDiscoveryReportsUnknownLoginWithoutClaimingLogout(t *testing.T) {
	fixture := &dsmFixture{unknownLogin: true}
	cfg, node := discoveryFixture(t, fixture)
	scanner, err := newDiscoveryScanner(cfg, node)
	if err != nil {
		t.Fatal(err)
	}
	defer scanner.client.CloseIdleConnections()
	result, err := scanner.scan(context.Background(), discoveryCredentials{Account: "fixture", Password: "synthetic DSM password"})
	if err == nil || !strings.Contains(err.Error(), "로그인 결과가 불확실") || result.LogoutConfirmed || fixture.logouts != 0 || len(result.Shares) != 0 {
		t.Fatal("unknown session outcome was misreported", err)
	}
}
