package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// historyLimit caps how many past runs are kept in state.json.
const historyLimit = 30

// State is what survives a restart: enough to know whether tonight's run has
// already happened, plus the recent history shown in the UI.
type State struct {
	// LastRunDate is the local calendar day of the last completed scheduled
	// run, as "2006-01-02". Manual runs do not set it.
	LastRunDate string   `json:"last_run_date"`
	History     []Result `json:"history"`
}

// StateStore persists State atomically.
type StateStore struct {
	path string

	mu    sync.RWMutex
	state State
}

// NewStateStore loads the state at path, starting empty if it does not exist.
func NewStateStore(path string) (*StateStore, error) {
	s := &StateStore{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	if err := json.Unmarshal(data, &s.state); err != nil {
		// A corrupt state file must not stop the service from starting; the
		// worst case is one redundant backup run.
		return s, nil
	}
	return s, nil
}

// Get returns a copy of the current state.
func (s *StateStore) Get() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := s.state
	out.History = append([]Result(nil), s.state.History...)
	return out
}

// LastRunDate returns the calendar day of the last scheduled run.
func (s *StateStore) LastRunDate() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.LastRunDate
}

// Record prepends r to the history and, for scheduled runs, marks the day as
// done.
func (s *StateStore) Record(r Result) error {
	s.mu.Lock()
	if r.Trigger == TriggerSchedule {
		s.state.LastRunDate = r.StartedAt.Format("2006-01-02")
	}
	s.state.History = append([]Result{r}, s.state.History...)
	if len(s.state.History) > historyLimit {
		s.state.History = s.state.History[:historyLimit]
	}
	snapshot := s.state
	s.mu.Unlock()

	return s.persist(snapshot)
}

func (s *StateStore) persist(st State) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(s.path)+".tmp*")
	if err != nil {
		return fmt.Errorf("create temp state: %w", err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp state: %w", err)
	}
	if err := tmp.Chmod(0o640); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temp state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp state: %w", err)
	}
	return os.Rename(tmp.Name(), s.path)
}

// MarkScheduledDay records that the given day's scheduled slot was handled,
// used when a run is skipped because nothing is selected.
func (s *StateStore) MarkScheduledDay(t time.Time) error {
	s.mu.Lock()
	s.state.LastRunDate = t.Format("2006-01-02")
	snapshot := s.state
	s.mu.Unlock()
	return s.persist(snapshot)
}
