package main

import (
	"context"
	"errors"
	"time"
)

// An attempt rechecks source identity and every committed chunk before writing.
func reconnectTransfer(ctx context.Context, item *job, attempt func(context.Context, *job) error,
	save func(job) error, delays []time.Duration) error {
	err := attempt(ctx, item)
	if !errors.Is(err, errPeerUnavailable) || ctx.Err() != nil {
		return err
	}
	attemptCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for retry, delay := range delays {
		item.State, item.Rate = "reconnecting", 0
		item.Reason = "원본 서버 연결을 기다리고 있습니다."
		item.RetryCount = retry + 1
		item.NextRetry = time.Now().Add(delay)
		if err := save(*item); err != nil {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-attemptCtx.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("automatic reconnection time budget exhausted; resume manually")
		case <-timer.C:
		}
		item.State, item.Reason, item.NextRetry = "running", "", time.Time{}
		if err := save(*item); err != nil {
			return err
		}
		err = attempt(attemptCtx, item)
		if ctx.Err() == nil && attemptCtx.Err() != nil {
			return errors.New("automatic reconnection time budget exhausted; resume manually")
		}
		if !errors.Is(err, errPeerUnavailable) || ctx.Err() != nil {
			return err
		}
	}
	return err
}
