package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReservedShareNamesCannotBeMappedRegardlessOfCase(t *testing.T) {
	scanner := &discoveryScanner{}
	for _, name := range []string{"home", "HOME", "Homes", "@system", "#recycle"} {
		if validDSMSharePath("/volume1/" + name) {
			t.Fatalf("reserved share %q accepted", name)
		}
		if got := scanner.mapShare(shareFixture(name, "/volume1/"+name)); got.State != "excluded" {
			t.Fatalf("reserved share %q discovery state = %q", name, got.State)
		}
	}
	if !validDSMSharePath("/volume1/photos") {
		t.Fatal("ordinary share rejected")
	}
}

func TestScopedDSMDiscoveryMapsOnlyExactMountedShare(t *testing.T) {
	f := &dsmFixture{shares: []dsmShare{shareFixture("new-photos", "/volume1/new-photos"), shareFixture("existing", "/volume1/existing"), shareFixture("homes", "/volume1/homes")}}
	c, n := discoveryFixture(t, f)
	c.MountedShares = []discoveryVolume{{ID: "photos", Path: filepath.Join(c.Volumes[0].Path, "new-photos"), DSMPath: "/volume1/new-photos"}}
	c.Volumes = nil
	c.ConnectIP = "127.0.0.1"
	s, err := newDiscoveryScanner(c, n)
	if err != nil {
		t.Fatal(err)
	}
	defer s.client.CloseIdleConnections()
	r, err := s.scan(context.Background(), discoveryCredentials{Account: "fixture", Password: "synthetic DSM password"})
	if err != nil || !r.LogoutConfirmed || len(r.Shares) != 3 {
		t.Fatal(r, err)
	}
	if r.Shares[0].State != "candidate" || r.Shares[0].ContainerPath != c.MountedShares[0].Path || r.Shares[0].Volume != "photos" ||
		r.Shares[1].State != "unmapped" || r.Shares[1].ContainerPath != "" || r.Shares[2].State != "excluded" {
		t.Fatal("scoped mapping exposed a sibling or changed permission", r)
	}
}

func TestScopedDSMConnectOverrideDoesNotBypassTLSHostname(t *testing.T) {
	f := &dsmFixture{}
	c, n := discoveryFixture(t, f)
	c.ConnectIP = "127.0.0.1"
	c.Origin = strings.Replace(c.Origin, "127.0.0.1", "127.0.0.2", 1)
	s, err := newDiscoveryScanner(c, n)
	if err != nil {
		t.Fatal(err)
	}
	defer s.client.CloseIdleConnections()
	if _, err := s.scan(context.Background(), discoveryCredentials{Account: "fixture", Password: "synthetic DSM password"}); err == nil || f.logins != 0 {
		t.Fatal("connection override bypassed server hostname verification", err)
	}
}

func TestScopedDSMDiscoveryRejectsAmbiguousOrSystemMappings(t *testing.T) {
	for _, mode := range []string{"homes", "system", "dot", "subdirectory", "duplicate-id", "duplicate-dsm", "alias", "volume-overlap", "root", "bad-address"} {
		t.Run(mode, func(t *testing.T) {
			c, n := discoveryFixture(t, &dsmFixture{})
			v := c.Volumes[0]
			m := discoveryVolume{ID: "photos", Path: filepath.Join(v.Path, "new-photos"), DSMPath: "/volume1/new-photos"}
			c.Volumes = nil
			c.MountedShares = []discoveryVolume{m}
			switch mode {
			case "homes":
				c.MountedShares[0].DSMPath = "/volume1/homes"
			case "system":
				c.MountedShares[0].DSMPath = "/volume1/@system"
			case "dot":
				c.MountedShares[0].DSMPath = "/volume1/../volume1/new-photos"
			case "subdirectory":
				c.MountedShares[0].DSMPath += "/child"
			case "duplicate-id":
				c.MountedShares = append(c.MountedShares, discoveryVolume{ID: m.ID, Path: filepath.Join(v.Path, "existing"), DSMPath: "/volume1/existing"})
			case "duplicate-dsm":
				c.MountedShares = append(c.MountedShares, discoveryVolume{ID: "other", Path: filepath.Join(v.Path, "existing"), DSMPath: m.DSMPath})
			case "alias":
				c.MountedShares = append(c.MountedShares, discoveryVolume{ID: "other", Path: m.Path, DSMPath: "/volume2/other"})
			case "volume-overlap":
				c.Volumes = []discoveryVolume{v}
			case "root":
				c.MountedShares[0].Path = filepath.VolumeName(v.Path) + string(os.PathSeparator)
			case "bad-address":
				c.ConnectIP = "0.0.0.0"
			}
			if err := c.validate(n); err == nil {
				t.Fatal("unsafe mapping accepted", mode)
			}
		})
	}
}

func TestScopedShareApprovalRestoresReadOnlyAndRefusesRebinding(t *testing.T) {
	n, _ := approvalFixture(t)
	m := discoveryVolume{ID: "scoped", Path: filepath.Join(n.discovery.cfg.Volumes[0].Path, "photos"), DSMPath: "/volume1/photos"}
	c := n.discovery.cfg
	c.Volumes = nil
	c.MountedShares = []discoveryVolume{m}
	n.discovery.client.CloseIdleConnections()
	var err error
	n.discovery, err = newDiscoveryScanner(c, n.cfg)
	if err != nil {
		t.Fatal(err)
	}
	n.cfg.Discovery = &c
	r := discoveryResult{Shares: []discoveredShare{n.discovery.mapShare(shareFixture("photos", m.DSMPath))}}
	if err := n.issueShareCandidates(&r); err != nil {
		t.Fatal(err)
	}
	record, status, err := n.approveShare(r.Shares[0].ApprovalToken, m.DSMPath, true)
	if err != nil || status != 200 {
		t.Fatal(status, err)
	}
	if e := n.getExport(record.ID); e == nil || e.cfg.Writable {
		t.Fatal("approval elevated write permission")
	}
	old := record
	old.Path = filepath.Dir(m.Path)
	if err := n.validateApprovedRecord(old); err == nil {
		t.Fatal("approval rebound to parent")
	}
	cfg := n.cfg
	n.close()
	restored, err := openNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.close()
	e := restored.getExport(record.ID)
	if e == nil || e.cfg.Writable {
		t.Fatal("scoped approval not restored safely")
	}
	if _, err := e.readFile("fixture.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.createFolder(".", "forbidden"); err == nil {
		t.Fatal("read-only approval allowed write")
	}
}

func TestConfiguredShareLabelPreservesAccessMode(t *testing.T) {
	n, _ := connectionNode(t, "labels")
	n.exports["files"].cfg.Name = "시험 공유"
	got := n.shareList()
	if len(got) != 1 || got[0].Name != "시험 공유" || got[0].Writable != n.exports["files"].cfg.Writable {
		t.Fatal(got)
	}
}

func TestDSMMetadataDirectoriesAreNotBrowsableOrWritable(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"@eaDir", "@tmp", "#recycle", "#snapshot"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "private.txt"), []byte("metadata fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "@notes.txt"), []byte("ordinary user filename"), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := newExport(exportConfig{ID: "files", Path: root, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	list, err := e.list(".")
	if err != nil || len(list.Entries) != 1 || list.Entries[0].Name != "@notes.txt" {
		t.Fatal(list, err)
	}
	for _, name := range []string{"@eaDir", "@tmp", "#recycle", "#snapshot"} {
		if _, err := e.list(name); err == nil {
			t.Fatal("metadata directory was listed", name)
		}
		if _, err := e.readFile(name + "/private.txt"); err == nil {
			t.Fatal("metadata payload was exposed", name)
		}
		if _, err := e.createFolder(".", name); err != errPath {
			t.Fatal("metadata directory creation accepted", name)
		}
	}
}
