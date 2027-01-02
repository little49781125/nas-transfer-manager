package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestBatchedCheckpointDurability(t *testing.T) {
	dir := t.TempDir()
	stage, err := os.Create(filepath.Join(dir, "stage"))
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	checkpoint, err := os.Create(filepath.Join(dir, "checkpoint"))
	if err != nil {
		t.Fatal(err)
	}
	defer checkpoint.Close()
	chunks := make([][]byte, 19)
	for i := range chunks {
		length := int(chunkSize)
		if i == len(chunks)-1 {
			length = 17
		}
		chunks[i] = bytes.Repeat([]byte{byte(i + 1)}, length)
	}
	if err := persistChunks(stage, checkpoint, chunks, 0); err != nil {
		t.Fatal(err)
	}
	size := 18*chunkSize + 17
	if got, err := committedBytes(context.Background(), checkpoint, stage, size); err != nil || got != size {
		t.Fatalf("checkpoint %d: %v", got, err)
	}
	if _, err := stage.WriteAt([]byte{255}, 3*chunkSize); err != nil {
		t.Fatal(err)
	}
	if _, err := committedBytes(context.Background(), checkpoint, stage, size); err == nil {
		t.Fatal("damaged stage accepted")
	}
}
