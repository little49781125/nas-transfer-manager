package main

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"os"

	fastsha256 "github.com/minio/sha256-simd"
)

// Read back already synced bytes in order while subsequent ranges arrive.
// This reader never hashes the network buffer. A bounded queue keeps it close
// to the durable write, and completion still requires the whole stage digest.
type stageDigest struct {
	boundaries chan int64
	done       chan struct{}
	cancel     context.CancelFunc
	digest     string
	err        error
}

func startStageDigest(ctx context.Context, file *os.File, prefix int64) *stageDigest {
	ctx, cancel := context.WithCancel(ctx)
	d := &stageDigest{boundaries: make(chan int64, 1), done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(d.done)
		hash := fastsha256.New()
		buf := make([]byte, 1<<20)
		var offset int64
		readTo := func(end int64) error {
			if end < offset {
				return errors.New("invalid verification boundary")
			}
			n, err := io.CopyBuffer(hash, contextReader{ctx, io.NewSectionReader(file, offset, end-offset)}, buf)
			if err != nil {
				return err
			}
			if n != end-offset {
				return errors.New("verified stage is shorter than checkpoint")
			}
			offset = end
			return nil
		}
		if d.err = readTo(prefix); d.err != nil {
			return
		}
		for {
			select {
			case <-ctx.Done():
				d.err = ctx.Err()
				return
			case end, ok := <-d.boundaries:
				if !ok {
					info, err := file.Stat()
					if err != nil {
						d.err = err
						return
					}
					if info.Size() != offset {
						d.err = errors.New("verified stage length changed")
						return
					}
					d.digest = hex.EncodeToString(hash.Sum(nil))
					return
				}
				if d.err = readTo(end); d.err != nil {
					return
				}
			}
		}
	}()
	return d
}

func (d *stageDigest) advance(ctx context.Context, end int64) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-d.done:
		return d.err
	case d.boundaries <- end:
		return nil
	}
}

func (d *stageDigest) finish() (string, error) {
	close(d.boundaries)
	<-d.done
	return d.digest, d.err
}

func (d *stageDigest) stop() {
	d.cancel()
	<-d.done
}
