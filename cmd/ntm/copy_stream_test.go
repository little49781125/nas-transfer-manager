package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestStreamingCopyPendingManifestAndResume(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "resume", true: "changed"}[changed], func(t *testing.T) {
			receiver, _ := connectionNode(t, "stream-receiver")
			source, server := connectionNode(t, "stream-source")
			for _, pair := range [][2]*node{{receiver, source}, {source, receiver}} {
				if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
					t.Fatal(status, err)
				}
			}
			name := filepath.Join(source.getExport("files").cfg.Path, "large.bin")
			f, err := os.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Truncate(80 << 20); err != nil {
				t.Fatal(err)
			}
			f.Close()
			target := receiver.getExport("files")
			target.cfg.Writable = true
			if err := target.initStage(); err != nil {
				t.Fatal(err)
			}
			id := shaHex([]byte("streaming-copy"))
			if err := os.Mkdir(filepath.Join(receiver.jobs.dir, id), 0700); err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			original := server.Config.Handler
			server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/peer/source/meta" && r.URL.Query().Get("stat") != "1" {
					once.Do(func() { close(entered) })
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				original.ServeHTTP(w, r)
			})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			item := job{State: "running", Spec: jobSpec{ID: id, Source: sourceRef{Node: source.cfg.NodeID, Share: "files", Path: "large.bin"},
				Target: receiver.cfg.NodeID, Share: "files", Name: "copy.bin"}, SourceIdentity: receiver.sourceIdentity(source.cfg.NodeID)}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			err = receiver.jobs.copyFile(ctx, &item, "", func(j job, _ bool) error {
				if j.Done > 0 && j.PendingSource != nil {
					cancel()
				}
				return nil
			})
			if !errors.Is(err, context.Canceled) || item.PendingSource == nil || item.Done == 0 {
				t.Fatalf("expected durable pending checkpoint, done=%d err=%v", item.Done, err)
			}
			select {
			case <-entered:
			default:
				t.Fatal("manifest was not requested")
			}
			raw, _ := json.Marshal(item)
			if _, err := receiver.jobs.decodeSaved(id, raw); err != nil {
				t.Fatal("pending state cannot be restored", err)
			}
			if _, err := os.Stat(filepath.Join(target.cfg.Path, "copy.bin")); !os.IsNotExist(err) {
				t.Fatal("partial output published", err)
			}
			unblock()
			if changed {
				f, err := os.OpenFile(name, os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteAt([]byte{1}, 0)
				f.Close()
				if err != nil {
					t.Fatal(err)
				}
				err = receiver.jobs.copyFile(context.Background(), &item, "", func(job, bool) error { return nil })
				if !errors.Is(err, errSourceChanged) {
					t.Fatalf("changed source accepted: %v", err)
				}
			} else {
				if err := receiver.jobs.copyFile(context.Background(), &item, "", func(job, bool) error { return nil }); err != nil {
					t.Fatal("resume failed", err)
				}
				if item.PendingSource != nil || item.ResumedAt == 0 || item.ReceivedSHA256 != item.Meta.SHA256 {
					t.Fatal("resume did not verify the full file")
				}
			}
		})
	}
}
