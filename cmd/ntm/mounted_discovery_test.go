package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestMountedShareCandidatesNeedNoDSMNetworkOrCredentialsAndRemainReadOnly(t *testing.T) {
	n, _ := approvalFixture(t)
	m := discoveryVolume{ID: "photos", Path: filepath.Join(n.discovery.cfg.Volumes[0].Path, "photos"), DSMPath: "/volume1/photos"}
	n.discovery.cfg.MountedShares = []discoveryVolume{m}
	n.discovery.cfg.Volumes = nil
	n.cfg.Discovery = &n.discovery.cfg
	before := n.shareList()
	result, err := n.mountedShareCandidates(context.Background())
	if err != nil || result.Source != "mounted" || result.LogoutConfirmed || len(result.Shares) != 1 || result.Shares[0].ApprovalToken == "" {
		t.Fatal(result, err)
	}
	if !reflect.DeepEqual(before, n.shareList()) {
		t.Fatal("candidate was silently published")
	}
	row := result.Shares[0]
	approved, code, err := n.approveShare(row.ApprovalToken, row.DSMPath, true)
	if err != nil || code != 200 {
		t.Fatal(code, err)
	}
	e := n.getExport(approved.ID)
	if e == nil || e.cfg.Writable {
		t.Fatal("mounted candidate elevated permissions")
	}
	if _, err := e.readFile("fixture.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.createFolder(".", "forbidden"); err == nil {
		t.Fatal("RO candidate allowed writes")
	}
	configured, err := n.mountedShareCandidates(context.Background())
	if err != nil || configured.Shares[0].State != "configured" {
		t.Fatal(configured, err)
	}
}

func TestMountedCandidatesNeverEnumerateVolumeSiblingsAndRejectChangedRoot(t *testing.T) {
	n, _ := approvalFixture(t)
	result, err := n.mountedShareCandidates(context.Background())
	if err != nil || len(result.Shares) != 0 {
		t.Fatal("volume contents were enumerated", result, err)
	}
	base := n.discovery.cfg.Volumes[0].Path
	m := discoveryVolume{ID: "photos", Path: filepath.Join(base, "photos"), DSMPath: "/volume1/photos"}
	n.discovery.cfg.MountedShares = []discoveryVolume{m}
	n.discovery.cfg.Volumes = nil
	result, err = n.mountedShareCandidates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	row := result.Shares[0]
	if err := os.Rename(m.Path, m.Path+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(m.Path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, code, _ := n.approveShare(row.ApprovalToken, row.DSMPath, true); code != 409 {
		t.Fatal("rebound root was approved", code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := n.mountedShareCandidates(ctx); err == nil {
		t.Fatal("cancelled request continued")
	}
}

func TestTrialCopyAddsOnlyAnExplicitOwnedRootWithoutChangingSavedExports(t *testing.T) {
	n, _ := approvalFixture(t)
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	base := n.discovery.cfg.Volumes[0].Path
	probe := filepath.Join(base, "probe")
	if err := os.Mkdir(probe, 0700); err != nil {
		t.Fatal(err)
	}
	d := n.discovery.cfg
	d.Volumes = nil
	d.MountedShares = []discoveryVolume{
		{ID: "test-main", Path: filepath.Join(base, "photos"), DSMPath: "/volume1/ntm_p0b"},
		{ID: "test-probe", Path: probe, DSMPath: "/volume1/ntm_p0b_probe"},
	}
	cfg := n.cfg
	cfg.Discovery = &d
	original := append([]exportConfig{}, cfg.Exports...)
	next, err := withTrialCopy(cfg, root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Exports, original) || len(next.Exports) != len(original)+1 {
		t.Fatal("original exports changed")
	}
	last := next.Exports[len(next.Exports)-1]
	if last.ID != trialCopyID || last.Path != root || !last.Writable {
		t.Fatal(last)
	}
	if _, err := withTrialCopy(next, root); err == nil {
		t.Fatal("duplicate trial root accepted")
	}
	if _, err := withTrialCopy(cfg, cfg.Exports[0].Path); err == nil {
		t.Fatal("existing export alias accepted")
	}
	if _, err := withTrialCopy(cfg, cfg.StateDir); err == nil {
		t.Fatal("state alias accepted")
	}
	wrong := cfg
	wrong.Discovery = nil
	if _, err := withTrialCopy(wrong, root); err == nil {
		t.Fatal("trial root without scoped mounts accepted")
	}
}
