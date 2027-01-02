package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareCopyPrefetchVerifiedManifest(t *testing.T) {
	receiver, _ := connectionNode(t, "prefetch-receiver")
	source, _ := connectionNode(t, "prefetch-source")
	file, err := os.Create(filepath.Join(source.cfg.Exports[0].Path, "large.bin"))
	if err != nil {
		t.Fatal(err)
	}
	block := bytes.Repeat([]byte("synthetic-prefetch-"), 65536)
	digest := sha256.New()
	var size int64
	for size < 65<<20 {
		n, err := file.Write(block)
		if err != nil {
			t.Fatal(err)
		}
		digest.Write(block[:n])
		size += int64(n)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]*node{{receiver, source}, {source, receiver}} {
		if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
	}
	item := job{Spec: jobSpec{Source: sourceRef{Node: source.cfg.NodeID, Share: "files", Path: "large.bin"}},
		SourceIdentity: receiver.sourceIdentity(source.cfg.NodeID)}
	meta, chunks, err := receiver.jobs.prepareCopy(context.Background(), &item, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) == 0 || meta.Size != size || meta.SHA256 != hex.EncodeToString(digest.Sum(nil)) {
		t.Fatal("missing or incorrect verified prefetch")
	}
	var prefix int64
	for _, c := range chunks {
		prefix += int64(len(c))
	}
	if prefix > 128<<20 || prefix > size {
		t.Fatal("prefetch exceeds budget")
	}
}
