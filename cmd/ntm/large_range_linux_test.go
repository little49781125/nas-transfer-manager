package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// This checks range addressing only. It does not hash or transfer the whole
// sparse file and is not a large-file throughput or resume test.
func TestReadRangeBeyond64GiB(t *testing.T) {
	n, _ := connectionNode(t, "large-range")
	name := filepath.Join(n.getExport("files").cfg.Path, "sparse.bin")
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	const offset int64 = 64 << 30
	payload := []byte("synthetic range")
	if _, err := f.WriteAt(payload, offset); err != nil {
		f.Close()
		t.Fatal(err)
	}
	version, _, err := fileVersion(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	got, err := n.localRange(sourceRef{Node: n.cfg.NodeID, Share: "files", Path: "sparse.bin"}, shaHex([]byte(version)), offset, 1)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("range mismatch: %v", err)
	}
	receiver, _ := connectionNode(t, "large-receiver")
	if status, err := receiver.registerPeer(peerRegistration{n.identity, n.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := n.registerPeer(peerRegistration{receiver.identity, receiver.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	ref := sourceRef{Node: n.cfg.NodeID, Share: "files", Path: "sparse.bin"}
	meta := fileMeta{Size: offset + int64(len(payload)), Version: shaHex([]byte(version))}
	chunks, err := receiver.sourceRange(context.Background(), ref, meta, offset, 1, receiver.sourceIdentity(n.cfg.NodeID))
	if err != nil || len(chunks) != 1 || !bytes.Equal(chunks[0], payload) {
		t.Fatalf("peer range mismatch: %v", err)
	}
}

func TestLargeSparseFolderManifest(t *testing.T) {
	n, _ := connectionNode(t, "large-folder")
	root := filepath.Join(n.getExport("files").cfg.Path, "folder")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		f, err := os.OpenFile(filepath.Join(root, name), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate((32 << 30) + 1); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	manifest, err := n.localTree(context.Background(), sourceRef{Node: n.cfg.NodeID, Share: "files", Path: "folder"})
	if err != nil || manifest.Size != (64<<30)+2 || len(manifest.Files) != 2 {
		t.Fatalf("large folder manifest: size=%d files=%d error=%v", manifest.Size, len(manifest.Files), err)
	}
	receiver, _ := connectionNode(t, "large-folder-receiver")
	if status, err := receiver.registerPeer(peerRegistration{n.identity, n.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := n.registerPeer(peerRegistration{receiver.identity, receiver.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	ref := sourceRef{Node: n.cfg.NodeID, Share: "files", Path: "folder"}
	remote, err := receiver.sourceTree(context.Background(), ref, receiver.sourceIdentity(n.cfg.NodeID))
	if err != nil || remote.Size != manifest.Size || manifestHash(remote) != manifestHash(manifest) {
		t.Fatalf("peer folder manifest mismatch: %v", err)
	}
}
