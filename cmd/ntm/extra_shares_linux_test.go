package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestReadOnlyMountLive(t *testing.T) {
	name := os.Getenv("NTM_TEST_MOUNT")
	if name == "" {
		t.Skip("requires a disposable mounted fixture")
	}
	err := verifyReadOnlyMount(name)
	if (err == nil) != (os.Getenv("NTM_TEST_EXPECT_RO") == "1") {
		t.Fatal("unexpected mount verification result", err)
	}
}

func TestAdditionalMountedShareLive(t *testing.T) {
	name := os.Getenv("NTM_TEST_MOUNT")
	if name == "" || os.Getenv("NTM_TEST_EXPECT_RO") != "1" {
		t.Skip("requires a disposable read-only mounted fixture")
	}
	_, cfg := offlineManagedFixture(t)
	first := filepath.Join(t.TempDir(), "first")
	if err := os.Mkdir(first, 0700); err != nil {
		t.Fatal(err)
	}
	cfg.Discovery = &discoveryConfig{Origin: "https://127.0.0.1:54443", CAFile: cfg.TLSCert,
		MountedShares: []discoveryVolume{{ID: "first", Path: first, DSMPath: "/volume1/first"}}}
	extra := discoveryVolume{ID: "second", Path: name, DSMPath: "/volume2/second"}
	next, err := withAdditionalReadOnlyShares(cfg, []discoveryVolume{extra}, verifyReadOnlyMount)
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
	record, status, err := n.approveShare(candidate.ApprovalToken, candidate.DSMPath, true)
	if err != nil || status != 200 {
		n.close()
		t.Fatal(status, err)
	}
	e := n.getExport(record.ID)
	if e == nil || e.cfg.Writable {
		n.close()
		t.Fatal("expected a read-only approved share")
	}
	if _, err := e.createFolder(".", "forbidden"); err == nil {
		n.close()
		t.Fatal("write unexpectedly allowed")
	}
	n.close()
	restored, err := openNode(next)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.close()
	meta, err := restored.localMeta(context.Background(), sourceRef{Node: cfg.NodeID, Share: record.ID, Path: "synthetic"})
	if err != nil || meta.SHA256 != shaHex([]byte("sample")) {
		t.Fatal(meta, err)
	}
}

func TestReadOnlyMountInfoFailsClosed(t *testing.T) {
	root := "20 1 0:1 / / rw - ext4 /dev/root rw\n"
	valid := "31 20 0:2 /actual /shares/test ro,nosuid - ext4 /dev/x rw\n"
	for _, tc := range []struct {
		name, input, path, id string
		ok                    bool
	}{
		{"valid", root + valid, "/shares/test", "31", true},
		{"escaped", root + "31 20 0:2 /actual /shares/a\\040b ro - ext4 /dev/x rw\n", "/shares/a b", "31", true},
		{"writable", root + "31 20 0:2 /actual /shares/test rw - ext4 /dev/x rw\n", "/shares/test", "31", false},
		{"nested", root + valid + "32 31 0:3 / /shares/test/nested ro - ext4 /dev/y rw\n", "/shares/test", "31", false},
		{"shared", root + "31 20 0:2 /actual /shares/test ro shared:2 - ext4 /dev/x rw\n", "/shares/test", "31", false},
		{"slave", root + "31 20 0:2 /actual /shares/test ro master:2 - ext4 /dev/x rw\n", "/shares/test", "31", false},
		{"wrong id", root + valid, "/shares/test", "30", false},
		{"subdirectory", root + valid, "/shares/test/sub", "31", false},
		{"bad escape", root + "31 20 0:2 /actual /shares/a\\777 ro - ext4 /dev/x rw\n", "/shares/test", "31", false},
		{"truncated", root + "31 20 0:2 /actual /shares/test ro\n", "/shares/test", "31", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkReadOnlyMountInfo(tc.input, tc.path, tc.id)
			if (err == nil) != tc.ok {
				t.Fatal(err)
			}
		})
	}
}
