package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestStageDigestReadback(t *testing.T) {
	for _, mode := range []string{"resume", "disk-changed", "short", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			f, err := os.Create(filepath.Join(t.TempDir(), "stage"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			data := make([]byte, 3*chunkSize+17)
			for i := range data {
				data[i] = byte(i % 251)
			}
			want := sha256.Sum256(data)
			if mode == "disk-changed" {
				data[0] ^= 1
			}
			if _, err = f.Write(data); err != nil {
				t.Fatal(err)
			}
			if err = f.Sync(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "canceled" {
				cancel()
			}
			prefix := chunkSize
			if mode == "short" {
				prefix = int64(len(data)) + 1
			}
			d := startStageDigest(ctx, f, prefix)
			defer d.stop()
			if mode == "short" || mode == "canceled" {
				_, err = d.finish()
				if err == nil {
					t.Fatal("invalid stage accepted")
				}
				if mode == "canceled" && !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				return
			}
			for _, end := range []int64{2 * chunkSize, int64(len(data))} {
				if err = d.advance(ctx, end); err != nil {
					t.Fatal(err)
				}
			}
			got, err := d.finish()
			if err != nil {
				t.Fatal(err)
			}
			if (got == hex.EncodeToString(want[:])) != (mode == "resume") {
				t.Fatal("digest did not represent disk contents")
			}
		})
	}
}
