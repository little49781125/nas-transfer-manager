package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
)

func TestVerifiedWaveNegotiation(t *testing.T) {
	for _, mode := range []string{"current", "legacy", "corrupt", "missing", "interrupted", "interrupted-end"} {
		t.Run(mode, func(t *testing.T) {
			a, _ := connectionNode(t, "wave-a")
			b, healthy := connectionNode(t, "wave-b")
			for _, pair := range [][2]*node{{a, b}, {b, a}} {
				if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
					t.Fatal(status, err)
				}
			}
			data := make([]byte, 3*chunkSize+17)
			var want []byte
			for i := 0; i < 4; i++ {
				start := int64(i) * chunkSize
				data[start] = byte(i + 1)
				sum := sha256.Sum256(data[start:min(start+chunkSize, int64(len(data)))])
				want = append(want, sum[:]...)
			}
			if err := os.WriteFile(filepath.Join(b.getExport("files").cfg.Path, "sample.bin"), data, 0600); err != nil {
				t.Fatal(err)
			}
			ref := sourceRef{Node: b.cfg.NodeID, Share: "files", Path: "sample.bin"}
			meta, err := b.localMeta(context.Background(), ref)
			if err != nil {
				t.Fatal(err)
			}
			var interrupted atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if q.Get("checksums") != "chunks-v1" {
					t.Error("missing negotiation")
				}
				if mode == "legacy" {
					q.Del("checksums")
					r.URL.RawQuery = q.Encode()
				}
				if mode == "current" || mode == "legacy" {
					b.serveSourceRange(w, r)
					return
				}
				off, _ := strconv.Atoi(q.Get("offset"))
				part := data[off:min(off+2*int(chunkSize), len(data))]
				w.Header().Set("X-Range-Stream", "1")
				w.Header().Set("X-Range-Length", strconv.Itoa(len(part)))
				w.Header().Set("X-Range-Checksums", "chunks-v1")
				w.Header().Add("Trailer", "X-Range-Valid")
				w.Header().Add("Trailer", "X-Chunk-List-SHA256")
				if mode == "interrupted" {
					interrupted.Add(1)
					// Poison a full chunk and part of the next one. A fallback must
					// overwrite both the bytes and the previously computed hashes.
					_, _ = w.Write(bytes.Repeat([]byte{0xff}, int(chunkSize)+1))
					return
				}
				if mode == "interrupted-end" {
					interrupted.Add(1)
					_, _ = w.Write(part)
					w.(http.Flusher).Flush()
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					conn.Close()
					return
				}
				_, _ = w.Write(part)
				w.Header().Set("X-Range-Valid", "1")
				if mode == "corrupt" {
					w.Header().Set("X-Chunk-List-SHA256", shaHex([]byte("incorrect")))
				}
			}))
			server.TLS = b.tls.Clone()
			server.StartTLS()
			defer server.Close()
			a.peerMu.Lock()
			a.peerOrigins[b.cfg.NodeID] = []string{server.URL}
			if mode == "interrupted" || mode == "interrupted-end" {
				a.peerOrigins[b.cfg.NodeID] = []string{server.URL, healthy.URL}
			}
			a.peerMu.Unlock()
			var buf waveBuffer
			chunks, err := a.jobs.fetchWave(context.Background(), ref, meta, a.sourceIdentity(ref.Node), 0, 4, 2, &buf)
			records := buf.records
			if (mode == "interrupted" || mode == "interrupted-end") && interrupted.Load() != 1 {
				t.Fatal("interrupted path did not run exactly once")
			}
			if mode == "corrupt" || mode == "missing" {
				if err == nil || chunks != nil || err.Error() != "source checkpoint list SHA-256 mismatch" {
					t.Fatalf("bad checksum accepted or wrong error: %v", err)
				}
				return
			}
			if err != nil || !bytes.Equal(want, records) || !bytes.Equal(bytes.Join(chunks, nil), data) {
				t.Fatalf("verified batch mismatch: %v", err)
			}
			temp := t.TempDir()
			stage, err := os.Create(filepath.Join(temp, "stage"))
			if err != nil {
				t.Fatal(err)
			}
			defer stage.Close()
			checkpoint, err := os.Create(filepath.Join(temp, "checkpoint"))
			if err != nil {
				t.Fatal(err)
			}
			defer checkpoint.Close()
			if err := reserveStageWindow(stage, 0, meta.Size); err != nil {
				t.Fatal(err)
			}
			if info, err := stage.Stat(); err != nil || info.Size() != 0 {
				t.Fatal("reservation changed length")
			}
			if err := persistVerifiedChunks(stage, checkpoint, chunks, 0, records); err != nil {
				t.Fatal(err)
			}
			if n, err := committedBytes(context.Background(), checkpoint, stage, meta.Size); err != nil || n != meta.Size {
				t.Fatalf("invalid checkpoint %d: %v", n, err)
			}
		})
	}
}
