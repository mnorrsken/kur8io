/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/ // Package journal is the node agent's local, append-only record: what it
// observed and what it did, one JSON object per line. It is written whether
// or not the API server can be reached, so it survives an outage, and the
// agent reads it back to never repeat an action it may already have done.
package journal

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Kinds of entries.
const (
	KindStart       = "start"        // the agent started
	KindFault       = "fault"        // a check found a fault
	KindEvidence    = "evidence"     // the evidence of a fault that no incident could be written for
	KindClear       = "clear"        // the fault is gone
	KindProbeError  = "probe-error"  // a check could not be evaluated
	KindSyncFailed  = "sync-failed"  // an observation could not be written to the API
	KindSynced      = "synced"       // writing to the API works again
	KindActionStart = "action-start" // a node-side step is about to run
	KindActionEnd   = "action-end"   // it finished; Error is empty on success
	KindAPIDown     = "api-down"     // the manager lost the API server
	KindOffline     = "offline"      // what the agent did, or not, on its own without the API
)

// FileName of the current journal. The previous one is FileName + ".1".
const FileName = "journal.jsonl"

// DefaultMaxBytes is when the journal is rotated.
const DefaultMaxBytes = 10 << 20

// Entry is one line.
type Entry struct {
	Time           time.Time `json:"time"`
	Kind           string    `json:"kind"`
	Check          string    `json:"check,omitempty"`
	Remediation    string    `json:"remediation,omitempty"`
	RemediationUID string    `json:"remediationUID,omitempty"`
	Step           string    `json:"step,omitempty"`
	Action         string    `json:"action,omitempty"`
	Unit           string    `json:"unit,omitempty"`
	DryRun         bool      `json:"dryRun,omitempty"`
	Message        string    `json:"message,omitempty"`
	Error          string    `json:"error,omitempty"`
}

// Journal appends entries to a file, rotating it at a size limit.
type Journal struct {
	mu       sync.Mutex
	dir      string
	maxBytes int64
	f        *os.File
	size     int64
}

// Open opens or creates the journal in dir.
func Open(dir string, maxBytes int64) (*Journal, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating journal directory: %w", err)
	}
	j := &Journal{dir: dir, maxBytes: maxBytes}
	if err := j.open(); err != nil {
		return nil, err
	}
	return j, nil
}

func (j *Journal) path() string { return filepath.Join(j.dir, FileName) }

func (j *Journal) open() error {
	f, err := os.OpenFile(j.path(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("opening journal: %w", err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("reading journal size: %w", err)
	}
	j.f, j.size = f, st.Size()
	return nil
}

// Append writes one entry and flushes it to disk, so an action recorded as
// started is on disk before the action runs.
func (j *Journal) Append(e Entry) error {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encoding journal entry: %w", err)
	}
	line = append(line, '\n')

	j.mu.Lock()
	defer j.mu.Unlock()
	if j.size+int64(len(line)) > j.maxBytes {
		if err := j.rotate(); err != nil {
			return err
		}
	}
	n, err := j.f.Write(line)
	j.size += int64(n)
	if err != nil {
		return fmt.Errorf("writing journal: %w", err)
	}
	if err := j.f.Sync(); err != nil {
		return fmt.Errorf("syncing journal: %w", err)
	}
	return nil
}

func (j *Journal) rotate() error {
	if err := j.f.Close(); err != nil {
		return fmt.Errorf("closing journal: %w", err)
	}
	if err := os.Rename(j.path(), j.path()+".1"); err != nil {
		return fmt.Errorf("rotating journal: %w", err)
	}
	return j.open()
}

// Close closes the file.
func (j *Journal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.f.Close()
}

// Action is what the journal knows about one node-side step.
type Action struct {
	// Type is the action type of the start entry.
	Type    string
	Started bool
	Ended   bool
	// Error of the end entry; empty when the action succeeded.
	Error   string
	Message string
}

// ActionKey names a step of a remediation.
func ActionKey(remediationUID, step string) string { return remediationUID + "/" + step }

// Actions reads both files and returns the state of every action, by
// ActionKey. A started action without an end may or may not have run.
func (j *Journal) Actions() (map[string]Action, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := map[string]Action{}
	for _, p := range []string{j.path() + ".1", j.path()} {
		if err := readActions(p, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func readActions(path string, out map[string]Action) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading journal: %w", err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			// A line cut short by a crash; skip it.
			continue
		}
		key := ActionKey(e.RemediationUID, e.Step)
		switch e.Kind {
		case KindActionStart:
			a := out[key]
			a.Started, a.Type = true, e.Action
			out[key] = a
		case KindActionEnd:
			out[key] = Action{Type: e.Action, Started: true, Ended: true, Error: e.Error, Message: e.Message}
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("reading journal: %w", err)
	}
	return nil
}
