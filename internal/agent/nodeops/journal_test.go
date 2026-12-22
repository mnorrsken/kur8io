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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

func TestVacuumJournal(t *testing.T) {
	const (
		machine = "var/log/journal/0123456789abcdef0123456789abcdef/"
		seq     = "@0123456789abcdef0123456789abcdef-0000000000000001-"
	)
	now := time.Now()
	root := t.TempDir()
	put := func(name string, age time.Duration) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if err := f.Truncate(100 << 20); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(root, name))
		return err == nil
	}
	oldest, damaged := machine+"system"+seq+"0000000000000001.journal", machine+"system@0006000000000000-0123456789abcdef.journal~"
	third, today := machine+"user-1000"+seq+"0000000000000002.journal", machine+"system"+seq+"0000000000000003.journal"
	active, stale := machine+"system.journal", machine+"user-1000.journal"
	foreign, elsewhere := machine+"notes@1.txt", "var/log/journal/remote/system"+seq+"0000000000000001.journal"
	put(oldest, 96*time.Hour)
	put(damaged, 72*time.Hour)
	put(third, 48*time.Hour)
	put(today, time.Hour)
	put(active, 0)
	put(stale, 200*time.Hour)
	put(foreign, 200*time.Hour)
	put(elsewhere, 200*time.Hour)

	o := &Ops{HostRoot: root}
	ctx := context.Background()
	limit := func(mib int32) kur8iov1alpha1.VacuumJournalAction {
		return kur8iov1alpha1.VacuumJournalAction{MaxMiB: mib}
	}
	// Six journal files of 100 MiB.
	msg, err := o.VacuumJournal(ctx, limit(400), now, true)
	if err != nil || !strings.Contains(msg, "would delete 2 archived") || !exists(oldest) {
		t.Fatalf("dry run: %q %v", msg, err)
	}
	if msg, err = o.VacuumJournal(ctx, limit(400), now, false); err != nil || !strings.Contains(msg, "400 MiB left") {
		t.Fatalf("%q %v", msg, err)
	}
	if exists(oldest) || exists(damaged) || !exists(third) {
		t.Fatal("not the two oldest archived files were deleted")
	}
	// The files in use and of the last day stay, whatever the limit.
	if msg, err = o.VacuumJournal(ctx, limit(50), now, false); err != nil || !strings.Contains(msg, "300 MiB left") {
		t.Fatalf("%q %v", msg, err)
	}
	for _, f := range []string{today, active, stale, foreign, elsewhere} {
		if !exists(f) {
			t.Errorf("%s was deleted", f)
		}
	}
	if msg, err = o.VacuumJournal(ctx, limit(50), now, false); err != nil || !strings.Contains(msg, "no file to delete") {
		t.Fatalf("%q %v", msg, err)
	}
	// A node that keeps its journal in memory.
	if msg, err = (&Ops{HostRoot: t.TempDir()}).VacuumJournal(ctx, limit(50), now, false); err != nil {
		t.Fatalf("%q %v", msg, err)
	}
}
