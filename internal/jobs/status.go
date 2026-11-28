package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// JobStatus is the read-only view of one job (settings page, /v1/stats,
// `hachi admin jobs list`). Times are Unix milliseconds (D7), 0 = never.
type JobStatus struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule,omitempty"`
	// Running: a lease is held right now (by this process or another).
	Running        bool            `json:"running"`
	LockedBy       string          `json:"locked_by,omitempty"`
	LockedUntilMs  int64           `json:"locked_until_ms,omitempty"`
	LastStartedMs  int64           `json:"last_started_ms"`
	LastFinishedMs int64           `json:"last_finished_ms"`
	LastDurationMs int64           `json:"last_duration_ms,omitempty"`
	LastOK         bool            `json:"last_ok"`
	LastOKMs       int64           `json:"last_ok_ms"`
	LastError      string          `json:"last_error,omitempty"`
	NextRunMs      int64           `json:"next_run_ms,omitempty"` // only known inside `hachi serve`
	Cursor         json.RawMessage `json:"cursor,omitempty"`
}

// Status is a snapshot of every registered job, by name. It reads memory
// only: job_state as loaded at Run start plus this process's runs.
func (r *Runner) Status() []JobStatus {
	es := r.entries()
	out := make([]JobStatus, 0, len(es))
	for _, e := range es {
		e.mu.Lock()
		out = append(out, e.status)
		e.mu.Unlock()
	}
	return out
}

func (s *JobStatus) merge(o JobStatus) {
	sched, next := s.Schedule, s.NextRunMs
	*s = o
	s.Schedule, s.NextRunMs = sched, next
}

// LoadStates reads every job_state row (CLI and Runner start). The finish
// time is updated_at; a row whose lease has not expired is Running.
func LoadStates(ctx context.Context, pg *pgxpool.Pool) (map[string]JobStatus, error) {
	rows, err := pg.Query(ctx, `
SELECT name, cursor, last_run_at, last_ok_at, last_error, locked_by, locked_until, updated_at,
       locked_until IS NOT NULL AND locked_until > now()
FROM job_state ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("jobs: read job_state: %w", err)
	}
	defer rows.Close()
	out := map[string]JobStatus{}
	for rows.Next() {
		var (
			st                          JobStatus
			cursor                      []byte
			lastRun, lastOK, lockedTill *time.Time
			lastErr, lockedBy           *string
			updated                     time.Time
			running                     bool
		)
		if err := rows.Scan(&st.Name, &cursor, &lastRun, &lastOK, &lastErr, &lockedBy, &lockedTill, &updated, &running); err != nil {
			return nil, fmt.Errorf("jobs: read job_state: %w", err)
		}
		st.Running = running
		if running && lockedBy != nil {
			st.LockedBy = *lockedBy
			st.LockedUntilMs = lockedTill.UnixMilli()
		}
		st.LastStartedMs = ms(lastRun)
		st.LastOKMs = ms(lastOK)
		if lastErr != nil {
			st.LastError = *lastErr
		}
		finished := lastOK != nil || lastErr != nil
		if finished {
			st.LastFinishedMs = updated.UnixMilli()
			st.LastOK = lastErr == nil
			if lastRun != nil && !updated.Before(*lastRun) {
				st.LastDurationMs = updated.Sub(*lastRun).Milliseconds()
			}
		}
		if len(cursor) > 0 && string(cursor) != "{}" {
			st.Cursor = cursor
		}
		out[st.Name] = st
	}
	return out, rows.Err()
}

func ms(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.UnixMilli()
}
