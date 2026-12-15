package main

import (
	"context"
	"time"
)

const minCopyRate int64 = 64 << 10
const maxCopyRate int64 = 1 << 30

func validCopyRate(rate int64) bool {
	return rate == 0 || rate >= minCopyRate && rate <= maxCopyRate
}

type copyPacerKey struct{}

// One worker owns a pacer across all files and reconnect attempts of a job.
// Idle time never earns credit for a subsequent burst. This paces logical
// payload requests, not total NIC traffic, hashing, or other applications.
type copyPacer struct {
	rate int64
	next time.Time
}

func withCopyPacer(ctx context.Context, rate int64) context.Context {
	if existing, _ := ctx.Value(copyPacerKey{}).(*copyPacer); existing != nil && existing.rate == rate {
		return ctx
	}
	return context.WithValue(ctx, copyPacerKey{}, &copyPacer{rate: rate})
}

func waitCopyPayload(ctx context.Context, length int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	pacer, _ := ctx.Value(copyPacerKey{}).(*copyPacer)
	if pacer == nil || pacer.rate == 0 || length == 0 {
		return nil
	}
	// The caller supplies one bounded chunk; round up to avoid undercharging.
	delay := time.Duration((length*int64(time.Second) + pacer.rate - 1) / pacer.rate)
	pacer.next = maxTime(time.Now(), pacer.next).Add(delay)
	timer := time.NewTimer(time.Until(pacer.next))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
