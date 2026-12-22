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
*/

package nodeops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/journald"
)

// journalKeep is how long a journal file is kept whatever its size: the
// last day is what a human reads after a fault.
const journalKeep = 24 * time.Hour

// defaultJournalMiB matches the CRD's default.
const defaultJournalMiB = 500

// VacuumJournal deletes the oldest archived journal files until the journal
// is no larger than maxMiB, as journalctl --vacuum-size does: journald has
// no call for it, and deleting its archived files is what journalctl does
// itself. A journal that is small enough already is a success: the step may
// be the first of several.
func (o *Ops) VacuumJournal(_ context.Context, p kur8iov1alpha1.VacuumJournalAction, now time.Time,
	dryRun bool) (string, error) {
	limit := int64(p.MaxMiB) << 20
	if limit <= 0 {
		limit = defaultJournalMiB << 20
	}
	files, err := journald.Files(o.HostRoot)
	if err != nil {
		return "", fmt.Errorf("reading the journal: %w", err)
	}
	size := journald.Size(files)
	was := size
	n := 0
	var errs []error
	for _, f := range files {
		if size <= limit {
			break
		}
		if !f.Archived || now.Sub(f.Modified) < journalKeep {
			continue
		}
		if !dryRun {
			if err := os.Remove(f.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, fmt.Errorf("deleting %s: %w", filepath.Base(f.Path), err))
				continue
			}
		}
		size -= f.Size
		n++
	}
	switch {
	case n == 0 && len(errs) > 0:
		return "", errors.Join(errs...)
	case n == 0:
		return fmt.Sprintf("the journal has %d MiB and no file to delete (limit %d MiB; files of the last day stay)",
			was>>20, limit>>20), nil
	}
	verb := "deleted"
	if dryRun {
		verb = "dry run: would delete"
	}
	return fmt.Sprintf("%s %d archived journal files, %d MiB; %d MiB left", verb, n, (was-size)>>20, size>>20),
		errors.Join(errs...)
}
