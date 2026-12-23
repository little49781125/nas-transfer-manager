package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMountedOnlySharesNeedNoDSMAndSurviveRestart(t *testing.T) {
	_, cfg := offlineManagedFixture(t)
	if cfg.Discovery != nil {
		t.Fatal("fixture unexpectedly has DSM discovery")
	}
	root := filepath.Join(t.TempDir(), "photos")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sample.txt"), []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	mapping := discoveryVolume{ID: "photos", Path: root, DSMPath: "/volume1/photos"}
	next, err := withAdditionalReadOnlyShares(cfg, []discoveryVolume{mapping}, func(string) error { return nil })
	if err != nil || cfg.Discovery != nil || !next.Discovery.mountedOnly {
		t.Fatal("mounted-only config is invalid or changed saved config", err)
	}
	for _, bad := range []discoveryConfig{
		{mountedOnly: true, Origin: "https://example.invalid", MountedShares: []discoveryVolume{mapping}},
		{mountedOnly: true, Volumes: []discoveryVolume{{ID: "volume", Path: root, DSMPath: "/volume1"}}},
	} {
		if bad.validateMetadata(cfg) == nil {
			t.Fatal("mounted-only configuration allowed a DSM connection or whole volume")
		}
	}
	n, err := openNode(next)
	if err != nil {
		t.Fatal(err)
	}
	result, err := n.mountedShareCandidates(context.Background())
	if err != nil || len(result.Shares) != 1 || result.Shares[0].ApprovalToken == "" {
		n.close()
		t.Fatal(result, err)
	}
	if _, err := n.discovery.client.Get("https://example.invalid/"); err == nil {
		n.close()
		t.Fatal("mounted-only scanner made a network request")
	}
	mux := http.NewServeMux()
	n.discoveryRoutes(func(pattern string, handler http.HandlerFunc) { mux.HandleFunc(pattern, handler) })
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest("GET", "/api/discovery", nil))
	var settings struct {
		Enabled       bool              `json:"enabled"`
		MountedShares []discoveryVolume `json:"mounted_shares"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &settings) != nil || settings.Enabled || len(settings.MountedShares) != 1 {
		n.close()
		t.Fatal("mounted-only settings do not expose the mounted share with DSM scan disabled")
	}
	response = httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest("POST", "/api/discovery/scan", nil))
	if response.Code != http.StatusConflict {
		n.close()
		t.Fatal("DSM scan was not disabled", response.Code)
	}
	row := result.Shares[0]
	record, status, err := n.approveShare(row.ApprovalToken, row.DSMPath, true)
	if err != nil || status != http.StatusOK || n.getExport(record.ID).cfg.Writable {
		n.close()
		t.Fatal(status, err)
	}
	n.close()
	without, err := openNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if without.getExport(record.ID) != nil || without.approvedShareList()[0].State != "unavailable" {
		without.close()
		t.Fatal("share without its mapping remained accessible")
	}
	without.close()
	restored, err := openNode(next)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.close()
	meta, err := restored.localMeta(context.Background(), sourceRef{Node: cfg.NodeID, Share: record.ID, Path: "sample.txt"})
	if err != nil || meta.SHA256 != shaHex([]byte("synthetic")) {
		t.Fatal(meta, err)
	}
}

func TestParseAdditionalReadOnlyShare(t *testing.T) {
	path := filepath.Join(t.TempDir(), "share")
	got, err := parseAdditionalReadOnlyShare("photos|" + path + "|/volume1/photos")
	if err != nil || got.ID != "photos" || got.Path != path || got.DSMPath != "/volume1/photos" {
		t.Fatal(got, err)
	}
	for _, input := range []string{"", "photos|relative|/volume1/photos", "bad id|" + path + "|/volume1/photos", "photos|" + path + "|/volume1/homes", "photos|" + path + "|/volume1/photos|extra"} {
		if _, err := parseAdditionalReadOnlyShare(input); err == nil {
			t.Fatal("accepted", input)
		}
	}
}

func TestAdditionalReadOnlySharesDoNotMutateSavedConfiguration(t *testing.T) {
	_, cfg := offlineManagedFixture(t)
	first := filepath.Join(t.TempDir(), "first")
	second := filepath.Join(t.TempDir(), "second")
	for _, name := range []string{first, second} {
		if err := os.Mkdir(name, 0700); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Discovery = &discoveryConfig{Origin: "https://127.0.0.1:54443", CAFile: cfg.TLSCert,
		MountedShares: []discoveryVolume{{ID: "first", Path: first, DSMPath: "/volume1/first"}}}
	extra := discoveryVolume{ID: "second", Path: second, DSMPath: "/volume2/second"}
	called := 0
	next, err := withAdditionalReadOnlyShares(cfg, []discoveryVolume{extra}, func(path string) error {
		called++
		if path != second {
			t.Fatal(path)
		}
		return nil
	})
	if err != nil || called != 1 || len(next.Discovery.MountedShares) != 2 || len(cfg.Discovery.MountedShares) != 1 {
		t.Fatal("configuration was not copied and validated", called, err)
	}
	if id, path, ok := next.Discovery.mappedShare(extra.DSMPath); !ok || id != "second" || path != second {
		t.Fatal("mapping was not available for normal share approval", id, path, ok)
	}
	if _, _, ok := cfg.Discovery.mappedShare(extra.DSMPath); ok {
		t.Fatal("original configuration changed")
	}
	if _, err := withAdditionalReadOnlyShares(cfg, []discoveryVolume{extra}, func(string) error { return errors.New("writable") }); err == nil {
		t.Fatal("mount verification failure was ignored")
	}
	for _, bad := range []discoveryVolume{
		{ID: "second", Path: second, DSMPath: "/volume2/homes"},
		{ID: "second", Path: second, DSMPath: "/volume2/@system"},
		{ID: "first", Path: second, DSMPath: "/volume2/second"},
		{ID: "second", Path: first, DSMPath: "/volume2/second"},
		{ID: "second", Path: cfg.StateDir, DSMPath: "/volume2/second"},
	} {
		if _, err := withAdditionalReadOnlyShares(cfg, []discoveryVolume{bad}, func(string) error { return nil }); err == nil {
			t.Fatal("unsafe mapping accepted", bad)
		}
	}
}

func TestAdditionalShareApprovalSurvivesRestartAndFailsClosedWithoutMapping(t *testing.T) {
	_, cfg := offlineManagedFixture(t)
	first := filepath.Join(t.TempDir(), "first")
	second := filepath.Join(t.TempDir(), "second")
	for _, name := range []string{first, second} {
		if err := os.Mkdir(name, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(second, "sample.txt"), []byte("synthetic content"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Discovery = &discoveryConfig{Origin: "https://127.0.0.1:54443", CAFile: cfg.TLSCert,
		MountedShares: []discoveryVolume{{ID: "first", Path: first, DSMPath: "/volume1/first"}}}
	extra := discoveryVolume{ID: "second", Path: second, DSMPath: "/volume2/second"}
	next, err := withAdditionalReadOnlyShares(cfg, []discoveryVolume{extra}, func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	n, err := openNode(next)
	if err != nil {
		t.Fatal(err)
	}
	result, err := n.mountedShareCandidates(context.Background())
	if err != nil || len(result.Shares) != 2 {
		n.close()
		t.Fatal(result, err)
	}
	var candidate discoveredShare
	for _, item := range result.Shares {
		if item.DSMPath == extra.DSMPath {
			candidate = item
		}
	}
	if candidate.ApprovalToken == "" {
		n.close()
		t.Fatal("additional share was not offered")
	}
	record, status, err := n.approveShare(candidate.ApprovalToken, candidate.DSMPath, true)
	if err != nil || status != 200 {
		n.close()
		t.Fatal(status, err)
	}
	e := n.getExport(record.ID)
	if e == nil || e.cfg.Writable {
		n.close()
		t.Fatal("additional share must be read-only")
	}
	if _, err := e.createFolder(".", "forbidden"); err == nil {
		n.close()
		t.Fatal("write allowed")
	}
	n.close()

	without, err := openNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if without.getExport(record.ID) != nil || len(without.approvedShareList()) != 1 || without.approvedShareList()[0].State != "unavailable" {
		without.close()
		t.Fatal("missing mount mapping silently exposed a share")
	}
	without.close()
	restored, err := openNode(next)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.close()
	meta, err := restored.localMeta(context.Background(), sourceRef{Node: cfg.NodeID, Share: record.ID, Path: "sample.txt"})
	if err != nil || meta.SHA256 != shaHex([]byte("synthetic content")) {
		t.Fatal(meta, err)
	}
}
