package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

type copyBatchAction struct {
	IDs    []string `json:"ids"`
	Action string   `json:"action"`
}

type copyBatchResult struct {
	Node              string `json:"node"`
	Action            string `json:"action"`
	Changed           int    `json:"changed"`
	Skipped           int    `json:"skipped"`
	CancellationAsked bool   `json:"active_cancellation_requested"`
}

// Only explicit copy IDs are affected. Uploads require reselecting the PC file.
// Queued state changes commit together before cancellation can advance the queue.
func (s *jobStore) commandCopies(input copyBatchAction) (copyBatchResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := copyBatchResult{Node: s.node.cfg.NodeID, Action: input.Action}
	if s.persistFailed.Load() {
		return result, errJobPersistence
	}
	if s.closed || len(input.IDs) == 0 || len(input.IDs) > 100 || (input.Action != "pause" && input.Action != "resume") {
		return result, errors.New("복사 작업 1~100개와 중단 또는 재개 동작을 지정하세요.")
	}
	seen := make(map[string]bool)
	for _, id := range input.IDs {
		item, ok := s.items[id]
		if !hexDigest(id) || seen[id] || !ok || item.Spec.Upload {
			return result, errors.New("작업 목록이 유효하지 않습니다. PC 업로드는 별도로 관리하세요.")
		}
		seen[id] = true
	}
	changes := make([]job, 0, len(input.IDs))
	now := time.Now()
	for _, id := range input.IDs {
		item := s.items[id]
		if input.Action == "pause" && id == s.active {
			result.CancellationAsked = true
			continue
		}
		if input.Action == "pause" && item.State == "queued" {
			item.State, item.Reason = "paused", "일괄 중단했습니다. 검증된 위치에서 재개할 수 있습니다."
		} else if input.Action == "resume" && item.State == "paused" {
			item.State, item.Reason = "queued", ""
		} else {
			result.Skipped++
			continue
		}
		item.Rate, item.NextRetry = 0, time.Time{}
		item.Updated = now.Add(time.Duration(len(changes)))
		changes = append(changes, item)
	}
	if len(changes) > 0 {
		s.persistMu.Lock()
		err := func() error {
			if s.persistFailed.Load() {
				return errJobPersistence
			}
			tx, err := s.db.Begin()
			if err != nil {
				return err
			}
			defer tx.Rollback()
			for _, item := range changes {
				raw, err := json.Marshal(item)
				if err != nil {
					return err
				}
				updated, err := tx.Exec("UPDATE jobs SET record=? WHERE id=?", string(raw), item.Spec.ID)
				if err != nil {
					return err
				}
				count, err := updated.RowsAffected()
				if err != nil || count != 1 {
					return errors.New("saved copy record is missing")
				}
			}
			return tx.Commit()
		}()
		if err != nil {
			s.persistFailed.Store(true)
		}
		s.persistMu.Unlock()
		if err != nil {
			s.closed = true
			if s.cancel != nil {
				s.cancel()
			}
			return copyBatchResult{}, errors.New("일괄 상태 저장 결과가 불확실합니다. 추가 복사를 중지했습니다. 기록을 확인하세요.")
		}
		for _, item := range changes {
			s.items[item.Spec.ID] = item
		}
	}
	result.Changed = len(changes)
	if result.CancellationAsked && s.cancel != nil {
		s.cancel()
	}
	if input.Action == "resume" {
		s.advanceQueueLocked()
	}
	if s.closed {
		return copyBatchResult{}, errors.New("작업 시작 상태를 저장하지 못했습니다. 추가 복사를 중지했습니다. 기록을 확인하세요.")
	}
	return result, nil
}

func (n *node) copyBatchRoutes(admin, peer func(string, http.HandlerFunc)) {
	action := func(w http.ResponseWriter, r *http.Request, local bool) {
		var input copyBatchAction
		if !readJSON(w, r, &input) {
			return
		}
		id := r.URL.Query().Get("node")
		var result copyBatchResult
		var err error
		if !local {
			pin := r.Header.Get("X-NTM-Target-Identity")
			if !hexDigest(pin) || pin != n.uploadTargetIdentity(id) {
				fail(w, 409, "서버 등록 정보가 바뀌었습니다. 작업 목록을 다시 확인하세요.")
				return
			}
			if id != n.cfg.NodeID {
				err = n.peerJSONPinned(r.Context(), id, "POST", "/peer/jobs/batch", input, &result, pin)
			} else {
				result, err = n.jobs.commandCopies(input)
			}
		} else {
			result, err = n.jobs.commandCopies(input)
		}
		if err != nil {
			fail(w, 409, publicJobError(err))
			return
		}
		sendJSON(w, 200, result)
	}
	admin("POST /api/jobs/batch", func(w http.ResponseWriter, r *http.Request) { action(w, r, false) })
	peer("POST /peer/jobs/batch", func(w http.ResponseWriter, r *http.Request) { action(w, r, true) })
}
