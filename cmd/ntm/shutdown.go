package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// Quiescing precedes HTTP draining so a finishing worker cannot start the next copy.
// It leaves SQLite and export handles open for in-flight operations to unwind.
func (s *jobStore) quiesce() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.cancel != nil {
		s.cancel()
	}
}

func (n *node) beginShutdown() {
	n.stopping.Store(true)
	if n.jobs != nil {
		n.jobs.quiesce()
	}
}

// Only call on a fully opened store, after stopping new work. A failed database
// load must never invoke this method or write partially decoded recovery state.
func (s *jobStore) drain() error {
	s.quiesce()
	s.worker.Wait()
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.persistFailed.Load() {
		return errJobPersistence
	}
	var changed []job
	for _, item := range s.items {
		if item.State != "queued" && item.State != "receiving" {
			continue
		}
		item.State, item.Rate, item.NextRetry = "paused", 0, time.Time{}
		item.Reason = "서비스가 종료돼 일시정지했습니다. 다시 시작한 뒤 검증된 위치에서 재개하세요."
		item.Updated = time.Now()
		changed = append(changed, item)
	}
	if len(changed) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return errors.New("종료 시 작업 상태를 저장하지 못했습니다. 부분 데이터와 상태 DB를 보존하세요.")
	}
	defer tx.Rollback()
	for _, item := range changed {
		raw, err := json.Marshal(item)
		if err != nil {
			return err
		}
		result, err := tx.Exec("UPDATE jobs SET record=? WHERE id=?", string(raw), item.Spec.ID)
		if err != nil {
			return errors.New("종료 시 작업 상태 저장에 실패했습니다. 부분 데이터와 상태 DB를 보존하세요.")
		}
		count, err := result.RowsAffected()
		if err != nil || count != 1 {
			return errors.New("종료 시 저장된 작업이 누락됐습니다. 상태 DB를 확인하세요.")
		}
	}
	if err := tx.Commit(); err != nil {
		return errors.New("종료 시 작업 상태 저장 결과가 불확실합니다. 부분 데이터와 상태 DB를 보존하세요.")
	}
	for _, item := range changed {
		s.items[item.Spec.ID] = item
	}
	return nil
}

func (n *node) shutdownHTTP(server *http.Server, grace time.Duration) error {
	n.beginShutdown()
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		// Close the remaining HTTP requests; durable chunks are retained. Filesystem
		// sync and device I/O may still block, so grace is not a process exit bound.
		if err := server.Close(); err != nil {
			return err
		}
	}
	return n.jobs.drain()
}
