package main

import (
	"context"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

type pacedRangeReader struct{}

func (pacedRangeReader) Read(p []byte) (int, error) {
	time.Sleep(10 * time.Second)
	p[0] = 1
	return 1, nil
}

func TestRangeIdleDeadline(t *testing.T) {
	if got := connectionError(context.Background(), context.Canceled); got != errPeerUnavailable {
		t.Fatal("idle request cannot reconnect", got)
	}
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if got := connectionError(canceled, context.Canceled); got != context.Canceled {
		t.Fatal("user cancellation became a reconnect", got)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		timer := time.AfterFunc(20*time.Second, cancel)
		body := rangeIdleBody{io.NopCloser(pacedRangeReader{}), timer, 20 * time.Second}
		for i := 0; i < 6; i++ {
			var b [1]byte
			if n, err := body.Read(b[:]); n != 1 || err != nil {
				t.Fatal(n, err)
			}
			if ctx.Err() != nil {
				t.Fatal("active range canceled")
			}
		}
		if err := body.Close(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(21 * time.Second)
		if ctx.Err() != nil {
			t.Fatal("closed body retained its idle timer")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		timer := time.AfterFunc(20*time.Second, cancel)
		defer timer.Stop()
		time.Sleep(21 * time.Second)
		if ctx.Err() != context.Canceled {
			t.Fatal("stalled range was not canceled")
		}
	})
}
