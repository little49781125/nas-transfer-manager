package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func approvalFixture(t *testing.T) (*node, discoveredShare) {
	t.Helper()
	n, _ := connectionNode(t, "share-node")
	volume := filepath.Join(filepath.Dir(n.cfg.StateDir), "mounted")
	if err := os.MkdirAll(filepath.Join(volume, "photos"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(volume, "photos", "fixture.txt"), []byte("synthetic approved source"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := discoveryConfig{Origin: "https://127.0.0.1:9", CAFile: n.cfg.TLSCert, Volumes: []discoveryVolume{{ID: "v1", Path: volume, DSMPath: "/volume1"}}}
	n.cfg.Discovery = &cfg
	var err error
	n.discovery, err = newDiscoveryScanner(cfg, n.cfg)
	if err != nil {
		t.Fatal(err)
	}
	row := n.discovery.mapShare(shareFixture("photos", "/volume1/photos"))
	result := discoveryResult{Shares: []discoveredShare{row}}
	if err := n.issueShareCandidates(&result); err != nil {
		t.Fatal(err)
	}
	if result.Shares[0].ApprovalToken == "" {
		t.Fatal("candidate was not issued", result)
	}
	return n, result.Shares[0]
}

func TestShareApprovalRequiresFreshConfirmationAndPreservesReadOnly(t *testing.T) {
	n, row := approvalFixture(t)
	if _, status, _ := n.approveShare(row.ApprovalToken, row.DSMPath, false); status != 409 {
		t.Fatal("confirmation was bypassed")
	}
	if _, status, _ := n.approveShare(row.ApprovalToken, "/volume1/other", true); status != 409 {
		t.Fatal("path was changed")
	}
	if len(n.shareList()) != 1 {
		t.Fatal("unapproved candidate was exposed")
	}
	record, status, err := n.approveShare(row.ApprovalToken, row.DSMPath, true)
	if err != nil || status != 200 {
		t.Fatal(status, err)
	}
	e := n.getExport(record.ID)
	if e == nil || e.cfg.Writable {
		t.Fatal("approval was not read-only")
	}
	if _, err := e.createFolder(".", "forbidden"); err == nil {
		t.Fatal("approved share became writable")
	}
	meta, err := n.localMeta(context.Background(), sourceRef{Node: n.cfg.NodeID, Share: record.ID, Path: "fixture.txt"})
	if err != nil || meta.SHA256 != shaHex([]byte("synthetic approved source")) {
		t.Fatal("approved source unavailable", err)
	}
	if _, status, _ := n.approveShare(row.ApprovalToken, row.DSMPath, true); status != 409 {
		t.Fatal("token replay accepted")
	}
	if status, err := n.removeApprovedShare(record.ID, "wrong-identity"); status != 409 || err == nil {
		t.Fatal("wrong approval removed")
	}
	opened, err := e.readFile("fixture.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if status, err := n.removeApprovedShare(record.ID, record.Identity); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if n.getExport(record.ID) != nil {
		t.Fatal("removed export remained public")
	}
	if _, err := e.readFile("fixture.txt"); err == nil {
		t.Fatal("stale export handle allowed a new open")
	}
	if content, err := os.ReadFile(filepath.Join(record.Path, "fixture.txt")); err != nil || string(content) != "synthetic approved source" {
		t.Fatal("source changed")
	}
	if _, err := os.Stat(filepath.Join(record.Path, stageDir)); !os.IsNotExist(err) {
		t.Fatal("approval created staging files")
	}
}

func TestSeveralMountedSharesCanBeApprovedIndependently(t *testing.T) {
	n, _ := approvalFixture(t)
	root := n.discovery.cfg.Volumes[0].Path
	if err := os.Mkdir(filepath.Join(root, "videos"), 0700); err != nil {
		t.Fatal(err)
	}
	result := discoveryResult{Shares: []discoveredShare{
		n.discovery.mapShare(shareFixture("photos", "/volume1/photos")),
		n.discovery.mapShare(shareFixture("videos", "/volume1/videos")),
	}}
	if err := n.issueShareCandidates(&result); err != nil {
		t.Fatal(err)
	}
	for _, item := range result.Shares {
		if item.ApprovalToken == "" {
			t.Fatal("missing candidate", item)
		}
		record, status, err := n.approveShare(item.ApprovalToken, item.DSMPath, true)
		if err != nil || status != 200 {
			t.Fatal(status, err)
		}
		e := n.getExport(record.ID)
		if e == nil || e.cfg.Writable {
			t.Fatal("approval was not read-only")
		}
		if _, err := e.createFolder(".", "forbidden"); err == nil {
			t.Fatal("approved share unexpectedly writable")
		}
	}
}

func TestShareApprovalRestoresAndDisablesChangedDirectory(t *testing.T) {
	n, row := approvalFixture(t)
	record, _, err := n.approveShare(row.ApprovalToken, row.DSMPath, true)
	if err != nil {
		t.Fatal(err)
	}
	cfg := n.cfg
	n.close()
	restored, err := openNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if e := restored.getExport(record.ID); e == nil || e.cfg.Writable {
		restored.close()
		t.Fatal("approval not restored read-only")
	}
	restored.close()
	if err := os.Rename(record.Path, record.Path+"-preserved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(record.Path, 0700); err != nil {
		t.Fatal(err)
	}
	replaced, err := openNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer replaced.close()
	if replaced.getExport(record.ID) != nil || len(replaced.approvedShareList()) != 1 || replaced.approvedShareList()[0].State != "unavailable" {
		t.Fatal("changed directory was silently rebound")
	}
	if status, err := replaced.removeApprovedShare(record.ID, record.Identity); status != 200 || err != nil {
		t.Fatal("inactive record cannot be removed", status, err)
	}
}

func TestShareCandidateExpiresAndReplacedPathIsRejected(t *testing.T) {
	n, row := approvalFixture(t)
	candidate := n.shareCandidates[row.ApprovalToken]
	candidate.Expires = time.Now().Add(-time.Second)
	n.shareCandidates[row.ApprovalToken] = candidate
	if _, status, _ := n.approveShare(row.ApprovalToken, row.DSMPath, true); status != 409 {
		t.Fatal("expired token accepted")
	}
	candidate.Expires = time.Now().Add(time.Minute)
	n.shareCandidates[row.ApprovalToken] = candidate
	if err := os.Rename(row.ContainerPath, row.ContainerPath+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(row.ContainerPath, 0700); err != nil {
		t.Fatal(err)
	}
	if _, status, _ := n.approveShare(row.ApprovalToken, row.DSMPath, true); status != 409 {
		t.Fatal("replaced root accepted")
	}
	if len(n.shareList()) != 1 {
		t.Fatal("failed approval changed exports")
	}
}

func TestGuardedExportBlocksPrivateObjectsAndRevokedHandles(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "private"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"private/inside.txt", "secret.pem", "public.txt"} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e, err := newExport(exportConfig{ID: "guarded", Path: root})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	e.blocked = make(map[string]bool)
	for _, name := range []string{"private", "secret.pem"} {
		f, err := os.Open(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		id, err := directoryIdentity(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		e.blocked[id] = true
	}
	list, err := e.list(".")
	if err != nil || len(list.Entries) != 1 || list.Entries[0].Name != "public.txt" {
		t.Fatal("private objects visible", list, err)
	}
	for _, name := range []string{"private/inside.txt", "secret.pem"} {
		if f, err := e.readFile(name); err == nil {
			f.Close()
			t.Fatal("private object opened", name)
		}
	}
	e.revoked.Store(true)
	if _, err := e.list("."); err == nil {
		t.Fatal("revoked root opened")
	}
}
