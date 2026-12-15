package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestAllSourceRequestsRejectMissingOrStaleOperationIdentity(t *testing.T) {
	receiver, _ := connectionNode(t, "receiver")
	source, _ := connectionNode(t, "source")
	if status, err := receiver.registerPeer(peerRegistration{source.identity, source.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	var calls atomic.Int32
	receiver.peerMu.Lock()
	receiver.peers["source"].Transport = uploadCountingTransport{receiver.peers["source"].Transport, &calls}
	receiver.peerMu.Unlock()
	ref := sourceRef{Node: "source", Share: "files", Path: "source.txt"}
	for _, identity := range []string{"", shaHex([]byte("previous source registration"))} {
		_, metaErr := receiver.sourceMeta(context.Background(), ref, identity)
		_, chunkErr := receiver.sourceChunk(context.Background(), ref, fileMeta{Size: 1, Version: shaHex([]byte("version"))}, 0, identity)
		_, treeErr := receiver.sourceTree(context.Background(), ref, identity)
		for _, err := range []error{metaErr, chunkErr, treeErr} {
			if !errors.Is(err, errPeerIdentity) {
				t.Fatal("missing/stale operation identity was not rejected", err)
			}
		}
	}
	if calls.Load() != 0 {
		t.Fatal("source request reached a different registration", calls.Load())
	}
}

func TestCopyRejectsSourceRegistrationReplacementBetweenReads(t *testing.T) {
	for _, phase := range []string{"before_chunk", "before_final_metadata"} {
		t.Run(phase, func(t *testing.T) {
			receiver, _ := connectionNode(t, "receiver")
			original, _ := connectionNode(t, "source")
			replacement, _ := connectionNode(t, "source")
			for _, source := range []*node{original, replacement} {
				if status, err := source.registerPeer(peerRegistration{receiver.identity, receiver.identity.Fingerprint}); status != 200 || err != nil {
					t.Fatal(status, err)
				}
				if err := os.WriteFile(filepath.Join(source.getExport("files").cfg.Path, "source.txt"), []byte("synthetic source version"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if status, err := receiver.registerPeer(peerRegistration{original.identity, original.identity.Fingerprint}); status != 200 || err != nil {
				t.Fatal(status, err)
			}
			target := receiver.getExport("files")
			target.cfg.Writable = true
			if err := target.initStage(); err != nil {
				t.Fatal(err)
			}
			id := shaHex([]byte("source pin " + phase))
			if err := os.Mkdir(filepath.Join(receiver.jobs.dir, id), 0700); err != nil {
				t.Fatal(err)
			}
			item := job{Spec: jobSpec{ID: id, Source: sourceRef{Node: "source", Share: "files", Path: "source.txt"}, Target: "receiver", Share: "files", Name: "copy.txt"}, SourceIdentity: receiver.sourceIdentity("source")}
			var forwarded atomic.Int32
			changed := false
			report := func(current job, _ bool) error {
				if changed || (phase == "before_chunk" && current.Meta.Version == "") || (phase == "before_final_metadata" && current.Done != current.Meta.Size) {
					return nil
				}
				if status, err := receiver.removePeer("source", original.identity.Fingerprint, original.identity.Origin); status != 200 || err != nil {
					t.Fatal(status, err)
				}
				if status, err := receiver.registerPeer(peerRegistration{replacement.identity, replacement.identity.Fingerprint}); status != 200 || err != nil {
					t.Fatal(status, err)
				}
				receiver.peerMu.Lock()
				receiver.peers["source"].Transport = uploadCountingTransport{receiver.peers["source"].Transport, &forwarded}
				receiver.peerMu.Unlock()
				changed = true
				return nil
			}
			err := receiver.jobs.copyFile(context.Background(), &item, "", report)
			if !changed || err == nil || forwarded.Load() != 0 {
				t.Fatal("copy followed replacement source", phase, err, forwarded.Load())
			}
			if _, err := os.Lstat(filepath.Join(target.cfg.Path, "copy.txt")); !os.IsNotExist(err) {
				t.Fatal("unverified target published", err)
			}
		})
	}
}
