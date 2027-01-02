package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestTransferMethodComparison is a repeatable local comparison harness. It
// intentionally reports timings instead of asserting a winner: loopback TLS
// and the host page cache are not a NAS HDD benchmark. Run with -v to see the
// three strategies on the same synthetic file.
func TestTransferMethodComparison(t *testing.T) {
	source, _ := connectionNode(t, "method-source")
	receiver, _ := connectionNode(t, "method-receiver")
	if status, err := receiver.registerPeer(peerRegistration{source.identity, source.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := source.registerPeer(peerRegistration{receiver.identity, receiver.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	const size = 16*chunkSize + 17
	data := make([]byte, size)
	for index := range data {
		data[index] = byte(index % 251)
	}
	if err := os.WriteFile(filepath.Join(source.getExport("files").cfg.Path, "method.bin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	ref := sourceRef{Node: source.cfg.NodeID, Share: "files", Path: "method.bin"}
	meta, err := source.localMeta(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	identity := receiver.sourceIdentity(source.cfg.NodeID)
	measure := func(name string, read func() (int64, error)) {
		started := time.Now()
		got, err := read()
		if err != nil || got != size {
			t.Fatalf("%s read %d bytes, want %d: %v", name, got, size, err)
		}
		rate := float64(got) / time.Since(started).Seconds() / (1 << 20)
		t.Logf("%s: %.2f MiB/s", name, rate)
	}
	measure("individual-1MiB", func() (int64, error) {
		var total int64
		for offset := int64(0); offset < meta.Size; offset += chunkSize {
			chunk, err := receiver.sourceChunk(context.Background(), ref, meta, offset, identity)
			if err != nil {
				return total, err
			}
			total += int64(len(chunk))
		}
		return total, nil
	})
	measure("range-4MiB", func() (int64, error) {
		var total int64
		for offset := int64(0); offset < meta.Size; {
			count := int((meta.Size - offset + chunkSize - 1) / chunkSize)
			if count > maxRangeChunks {
				count = maxRangeChunks
			}
			chunks, err := receiver.sourceRange(context.Background(), ref, meta, offset, count, identity)
			if err != nil {
				return total, err
			}
			for _, chunk := range chunks {
				total += int64(len(chunk))
			}
			offset += int64(len(chunks)) * chunkSize
		}
		return total, nil
	})
	measure("single-stream", func() (int64, error) {
		path := "/peer/download?" + url.Values{"share": {ref.Share}, "path": {ref.Path}}.Encode()
		response, err := receiver.requestPinned(context.Background(), source.cfg.NodeID, "GET", path, nil, nil, identity)
		if err != nil {
			return 0, err
		}
		defer response.Body.Close()
		if response.StatusCode != 200 {
			return 0, fmt.Errorf("HTTP %d", response.StatusCode)
		}
		return io.Copy(io.Discard, response.Body)
	})
}

// Local HTTPS/cache comparison only; it is not a physical NIC or NAS test.
func TestSinglePathRangeConcurrencyComparison(t *testing.T) {
	source, _ := connectionNode(t, "single-source")
	receiver, _ := connectionNode(t, "single-receiver")
	if status, err := receiver.registerPeer(peerRegistration{source.identity, source.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	if status, err := source.registerPeer(peerRegistration{receiver.identity, receiver.identity.Fingerprint}); status != 200 || err != nil {
		t.Fatal(status, err)
	}
	data := make([]byte, 32*chunkSize)
	for i := range data {
		data[i] = byte(i % 251)
	}
	if err := os.WriteFile(filepath.Join(source.getExport("files").cfg.Path, "single.bin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	ref := sourceRef{Node: source.cfg.NodeID, Share: "files", Path: "single.bin"}
	meta, err := source.localMeta(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	identity := receiver.sourceIdentity(source.cfg.NodeID)
	for _, parallel := range []int{1, 4} {
		start := time.Now()
		var total int64
		for offset := int64(0); offset < meta.Size; {
			count := int(min(int64(parallel*4), (meta.Size-offset+chunkSize-1)/chunkSize))
			chunks, err := receiver.jobs.fetchChunks(context.Background(), ref, meta, identity, offset, count, 4)
			if err != nil {
				t.Fatal(err)
			}
			for _, chunk := range chunks {
				total += int64(len(chunk))
				offset += int64(len(chunk))
			}
		}
		if total != meta.Size {
			t.Fatalf("parallel %d read %d bytes, want %d", parallel, total, meta.Size)
		}
		t.Logf("parallel=%d: %.2f MiB/s", parallel, float64(total)/time.Since(start).Seconds()/(1<<20))
	}
}
