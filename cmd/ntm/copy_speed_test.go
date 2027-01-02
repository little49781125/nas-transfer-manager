package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// This is a full TLS copy on one PC. It does not measure physical LAN speed.
func TestLargeCopyThroughput(t *testing.T) {
	if os.Getenv("NTM_MEASURE_COPY") != "1" {
		t.Skip("opt in to a 256 MiB loopback transfer")
	}
	dst, _ := connectionNode(t, "speed-dst")
	src, primary := connectionNode(t, "speed-src")
	for _, pair := range [][2]*node{{dst, src}, {src, dst}} {
		if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); err != nil || status != 200 {
			t.Fatal(status, err)
		}
	}
	var secondaryReads atomic.Int64
	dual := os.Getenv("NTM_MEASURE_DUAL") == "1"
	if dual {
		secondary := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/peer/source/range" {
				secondaryReads.Add(1)
			}
			primary.Config.Handler.ServeHTTP(w, r)
		}))
		secondary.TLS = src.tls.Clone()
		secondary.StartTLS()
		defer secondary.Close()
		dst.peerMu.Lock()
		dst.peerOrigins[src.cfg.NodeID] = []string{primary.URL, secondary.URL}
		dst.peerMu.Unlock()
		// Exercise many buffer swaps and a final unaligned tail on two lanes.
		dst.cfg.TransferBufferMiB = 32
	}
	target := dst.getExport("files")
	target.cfg.Writable = true
	if err := target.initStage(); err != nil {
		t.Fatal(err)
	}
	id := shaHex([]byte("speed"))
	if err := os.Mkdir(filepath.Join(dst.jobs.dir, id), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(src.getExport("files").cfg.Path, "speed.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	block := make([]byte, chunkSize)
	expected := sha256.New()
	for i := 0; i <= 256; i++ {
		block[0] = byte(i)
		if i == 256 {
			block = block[:17]
		}
		if _, err = f.Write(block); err != nil {
			t.Fatal(err)
		}
		expected.Write(block)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	item := job{State: "running", Spec: jobSpec{ID: id, Source: sourceRef{Node: src.cfg.NodeID, Share: "files", Path: "speed.bin"}, Target: dst.cfg.NodeID, Share: "files", Name: "out.bin"}, SourceIdentity: dst.sourceIdentity(src.cfg.NodeID)}
	var initial, final runtime.MemStats
	runtime.ReadMemStats(&initial)
	start := time.Now()
	if err := dst.jobs.copyFile(context.Background(), &item, "", func(job, bool) error { return nil }); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if dual && secondaryReads.Load() < 4 {
		t.Fatal("second stream not used")
	}
	runtime.ReadMemStats(&final)
	t.Logf("combined allocations during copy %.1f MiB", float64(final.TotalAlloc-initial.TotalAlloc)/(1<<20))
	if item.ReceivedSHA256 != hex.EncodeToString(expected.Sum(nil)) || item.Meta.SHA256 != item.ReceivedSHA256 || item.Done != 256*chunkSize+17 {
		t.Fatal("invalid copy receipt")
	}
	t.Logf("verified copy %.1f MB/s, %s", float64(item.Done)*1e-6/elapsed.Seconds(), elapsed)
}
