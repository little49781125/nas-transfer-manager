package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestCopyRateValidationAndLegacyDefault(t *testing.T) {
	spec := legacyJob().Spec
	for _, rate := range []int64{0, minCopyRate, 1 << 20, maxCopyRate} {
		spec.MaxBytesPerSecond = rate
		if !savedSpec(spec, spec.Target) {
			t.Fatal("rejected valid rate", rate)
		}
	}
	for _, rate := range []int64{-1, 1, minCopyRate - 1, maxCopyRate + 1, 1<<63 - 1} {
		spec.MaxBytesPerSecond = rate
		if savedSpec(spec, spec.Target) {
			t.Fatal("accepted invalid rate", rate)
		}
	}
	var legacy jobSpec
	raw, _ := json.Marshal(legacyJob().Spec)
	if err := json.Unmarshal(raw, &legacy); err != nil || legacy.MaxBytesPerSecond != 0 || !savedSpec(legacy, legacy.Target) {
		t.Fatal("legacy jobs must remain unlimited", err)
	}
	upload := legacy
	upload.Upload, upload.Source, upload.MaxBytesPerSecond = true, sourceRef{}, minCopyRate
	if savedSpec(upload, upload.Target) {
		t.Fatal("copy-only setting was accepted for an upload")
	}
}

func TestCopyPacerChargesPayloadAndCancellationInterruptsWait(t *testing.T) {
	ctx := withCopyPacer(context.Background(), 1<<20)
	if withCopyPacer(ctx, 1<<20) != ctx {
		t.Fatal("reconnect or child reset the shared pacer")
	}
	started := time.Now()
	for i := 0; i < 2; i++ {
		if err := waitCopyPayload(ctx, 64<<10); err != nil {
			t.Fatal(err)
		}
	}
	if elapsed := time.Since(started); elapsed < 125*time.Millisecond {
		t.Fatal("requested payload before paying the rate budget", elapsed)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	go func() { time.Sleep(10 * time.Millisecond); cancel() }()
	started = time.Now()
	if err := waitCopyPayload(cancelCtx, chunkSize); !errors.Is(err, context.Canceled) {
		t.Fatal("pause did not interrupt throttle", err)
	}
	if time.Since(started) > 500*time.Millisecond {
		t.Fatal("pause waited for a full chunk budget")
	}
	if err := waitCopyPayload(withCopyPacer(context.Background(), 0), chunkSize); err != nil {
		t.Fatal(err)
	}
}

func TestCopyRatePersistsAndJobIdentifierCannotChangeItsLimit(t *testing.T) {
	n := databaseNode(t)
	s, err := openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	item := legacyJob()
	item.State, item.Spec.MaxBytesPerSecond = "paused", 1<<20
	if err := s.save(item); err != nil {
		t.Fatal(err)
	}
	s.close()
	s, err = openJobStore(n)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if s.items[item.Spec.ID].Spec.MaxBytesPerSecond != 1<<20 {
		t.Fatal("lost saved rate across restart")
	}
	changed := item.Spec
	changed.MaxBytesPerSecond = 0
	if _, err := s.submit(changed); err == nil {
		t.Fatal("same ID silently changed rate")
	}
	parent := item.Spec
	parent.Directory = true
	if child := childTreeSpec(parent, "nested/file"); child.MaxBytesPerSecond != parent.MaxBytesPerSecond {
		t.Fatal("folder child lost parent rate")
	}
}

func TestJobListSuppressesStaleSpeed(t *testing.T) {
	now := time.Now()
	store := &jobStore{items: map[string]job{
		"active":  {Rate: 2048, Updated: now},
		"stalled": {Rate: 4096, Updated: now.Add(-4 * time.Second)},
	}}
	items := store.list()
	if len(items) != 2 || items[0].Rate != 2048 || items[1].Rate != 0 {
		t.Fatalf("unexpected displayed speeds: %+v", items)
	}
	if store.items["stalled"].Rate != 4096 {
		t.Fatal("listing changed the persisted job state")
	}
}
