package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
)

func TestPayloadHashMatchesStandard(t *testing.T) {
	for _, size := range []int{0, 1, 63, 64, 65, 65535, 65536, 1048576, 4194321} {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(i*37 + i/251)
		}
		want := sha256.Sum256(data)
		if got := shaHex(data); got != hex.EncodeToString(want[:]) {
			t.Fatalf("size %d: digest mismatch", size)
		}
		f, err := os.CreateTemp(t.TempDir(), "hash")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(data); err != nil {
			t.Fatal(err)
		}
		got, err := fileHash(context.Background(), f, int64(size))
		f.Close()
		if err != nil || got != hex.EncodeToString(want[:]) {
			t.Fatalf("size %d: file digest mismatch: %v", size, err)
		}
		if size > 0 && bytes.Equal(want[:], make([]byte, 32)) {
			t.Fatal("unexpected empty digest")
		}
	}
}
