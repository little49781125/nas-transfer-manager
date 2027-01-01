package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTreeManifestAllowsLargeAggregateButNotLargeFile(t *testing.T) {
	digest := strings.Repeat("a", 64)
	m := treeManifest{Directories: []treeDirectory{{Path: ".", Version: digest}}, Files: []treeFile{
		{Path: "a", Version: digest, Size: 64 << 30},
		{Path: "b", Version: digest, Size: 1},
	}, Size: 64<<30 + 1}
	if err := validateTreeManifest(m); err != nil {
		t.Fatal(err)
	}
	m.Files[0].Size = maxFileSize + 1
	m.Size = maxFileSize + 1
	if err := validateTreeManifest(m); err == nil {
		t.Fatal("oversized individual file accepted")
	}
	m.Size = maxTreeBytes + 1
	if err := validateTreeManifest(m); !errors.Is(err, errTreeBytes) {
		t.Fatalf("oversized folder accepted: %v", err)
	}
}

func TestTreeManifestRejectsAggregateBeyondSafeInteger(t *testing.T) {
	digest := strings.Repeat("a", 64)
	m := treeManifest{Directories: []treeDirectory{{Path: ".", Version: digest}}, Files: []treeFile{
		{Path: "a", Version: digest, Size: maxFileSize},
		{Path: "b", Version: digest, Size: 1},
	}, Size: maxTreeBytes}
	if err := validateTreeManifest(m); !errors.Is(err, errTreeBytes) {
		t.Fatalf("unsafe aggregate accepted: %v", err)
	}
}

func treeFixture(t *testing.T) (*node, job) {
	t.Helper()
	n, _ := connectionNode(t, "tree-node")
	root := filepath.Dir(n.cfg.StateDir)
	source := filepath.Join(root, "files", "tree")
	for _, rel := range []string{"empty", "nested/deep"} {
		if err := os.MkdirAll(filepath.Join(source, filepath.FromSlash(rel)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for rel, content := range map[string]string{"a.txt": "first synthetic file", "nested/deep/unicode-한글.txt": "second synthetic file", "zero.bin": ""} {
		if err := os.WriteFile(filepath.Join(source, filepath.FromSlash(rel)), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	received := filepath.Join(root, "received")
	if err := os.Mkdir(received, 0700); err != nil {
		t.Fatal(err)
	}
	e, err := newExport(exportConfig{ID: "received", Path: received, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	n.exports["received"] = e
	n.cfg.Exports = append(n.cfg.Exports, e.cfg)
	id, err := directoryIdentity(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	return n, job{Spec: jobSpec{ID: shaHex([]byte(t.Name())), Source: sourceRef{Node: n.cfg.NodeID, Share: "files", Path: "tree"}, Target: n.cfg.NodeID, Share: "received", Name: "tree", Directory: true}, State: "paused", TargetIdentity: id}
}

func TestFolderCopyPreservesStructureAndVerifiesAllFiles(t *testing.T) {
	n, item := treeFixture(t)
	if err := n.jobs.copyTree(context.Background(), &item); err != nil {
		t.Fatal(err)
	}
	if item.Tree == nil || item.Tree.Files != 3 || item.Tree.Verified != 3 || item.Tree.Directories != 4 || !hexDigest(item.Tree.ManifestSHA256) {
		t.Fatal("folder summary incomplete", item.Tree)
	}
	root := n.getExport("received").cfg.Path
	for _, rel := range []string{"a.txt", "nested/deep/unicode-한글.txt", "zero.bin"} {
		source, err := os.ReadFile(filepath.Join(n.getExport("files").cfg.Path, "tree", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		target, err := os.ReadFile(filepath.Join(root, "tree", filepath.FromSlash(rel)))
		if err != nil || string(source) != string(target) {
			t.Fatal("folder child mismatch", rel, err)
		}
	}
	if info, err := os.Stat(filepath.Join(root, "tree", "empty")); err != nil || !info.IsDir() {
		t.Fatal("empty folder missing", err)
	}
	if err := n.jobs.copyTree(context.Background(), &item); err != nil {
		t.Fatal("verified folder recovery failed", err)
	}
	if item.ResumedAt != item.Done {
		t.Fatal("completed folder recovery offset missing")
	}
	plan, err := n.jobs.loadTreePlan(context.Background(), &item)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.jobs.db.Exec("DELETE FROM settings WHERE key=?", treePlanPrefix+item.Spec.ID); err != nil {
		t.Fatal(err)
	}
	if err := n.jobs.copyTree(context.Background(), &item); err == nil {
		t.Fatal("missing folder state was reinitialized")
	}
	if err := n.jobs.saveTreePlan(plan); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tree", "a.txt"), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := n.jobs.copyTree(context.Background(), &item); err == nil {
		t.Fatal("modified completed target accepted")
	}
}

func TestFolderCopyPreservesCollisionAndUnconfirmedCreation(t *testing.T) {
	for _, mode := range []string{"collision", "unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			n, item := treeFixture(t)
			plan, err := n.jobs.loadTreePlan(context.Background(), &item)
			if err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(n.getExport("received").cfg.Path, "tree")
			if err := os.Mkdir(target, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(target, "existing.txt"), []byte("preserve original target"), 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "unconfirmed" {
				plan.Directories[0].Attempted = true
				if err := n.jobs.saveTreePlan(plan); err != nil {
					t.Fatal(err)
				}
			}
			if err := n.jobs.copyTree(context.Background(), &item); err == nil {
				t.Fatal("existing directory adopted")
			}
			if raw, err := os.ReadFile(filepath.Join(target, "existing.txt")); err != nil || string(raw) != "preserve original target" {
				t.Fatal("target changed")
			}
		})
	}
}

func TestFolderCopyRejectsChangedSourceAndUnsafeEntries(t *testing.T) {
	for _, mode := range []string{"source-change", "hard-link", "self-copy"} {
		t.Run(mode, func(t *testing.T) {
			n, item := treeFixture(t)
			source := filepath.Join(n.getExport("files").cfg.Path, "tree")
			switch mode {
			case "source-change":
				if _, err := n.jobs.loadTreePlan(context.Background(), &item); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(source, "a.txt"), []byte("changed source"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := n.jobs.copyTree(context.Background(), &item); !errors.Is(err, errSourceChanged) {
					t.Fatal("source change not detected", err)
				}
			case "hard-link":
				if err := os.Link(filepath.Join(source, "a.txt"), filepath.Join(source, "duplicate.txt")); err != nil {
					t.Fatal(err)
				}
				if _, err := n.localTree(context.Background(), item.Spec.Source); err == nil {
					t.Fatal("hard links silently skipped")
				}
			case "self-copy":
				item.Spec.Share = "files"
				item.Spec.Folder = "tree"
				item.Spec.Name = "copy"
				if _, err := n.jobs.loadTreePlan(context.Background(), &item); err == nil {
					t.Fatal("recursive self copy accepted")
				}
			}
		})
	}
}

func TestFolderManifestRejectsMalformedPathsAndLimits(t *testing.T) {
	version := strings.Repeat("a", 64)
	base := treeManifest{Directories: []treeDirectory{{".", version}}, Files: []treeFile{{"file", version, 1}}, Size: 1}
	if err := validateTreeManifest(base); err != nil {
		t.Fatal(err)
	}
	for _, test := range []treeManifest{
		{Directories: base.Directories, Files: nil, Size: 0},
		{Directories: base.Directories, Files: []treeFile{{"../escape", version, 1}}, Size: 1},
		{Directories: base.Directories, Files: []treeFile{{"file", version, 1}, {"file/child", version, 1}}, Size: 2},
		{Directories: base.Directories, Files: []treeFile{{"file", version, 1}, {"file", version, 1}}, Size: 2},
		{Directories: base.Directories, Files: base.Files, Size: 2},
	} {
		if err := validateTreeManifest(test); err == nil {
			t.Fatal("malformed tree accepted", test)
		}
	}
	oversized := treeManifest{Directories: base.Directories, Files: make([]treeFile, maxTreeEntries), Size: 0}
	if err := validateTreeManifest(oversized); err == nil {
		t.Fatal("entry limit bypassed")
	}
	if validTreeSummary(&treeSummary{Files: int(^uint(0) >> 1), Directories: 1}) {
		t.Fatal("overflow summary accepted")
	}
}

func TestFolderCopyIncludesAnEntirelyEmptyFolder(t *testing.T) {
	n, item := treeFixture(t)
	item.Spec.Source.Path = "tree/empty"
	item.Spec.Name = "empty-copy"
	if err := n.jobs.copyTree(context.Background(), &item); err != nil {
		t.Fatal(err)
	}
	if item.Done != 0 || item.Tree.Files != 0 || item.Tree.Verified != 0 || item.Tree.Directories != 1 || !hexDigest(item.Tree.ManifestSHA256) {
		t.Fatal("empty tree not verified", item)
	}
	if _, err := os.Stat(filepath.Join(n.getExport("received").cfg.Path, "empty-copy")); err != nil {
		t.Fatal(err)
	}
}
