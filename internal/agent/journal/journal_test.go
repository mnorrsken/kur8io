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
*/package journal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const stepRestart = "restart"

func TestActions(t *testing.T) {
	dir := t.TempDir()
	j, err := Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	for _, e := range []Entry{
		{Kind: KindStart},
		{Kind: KindActionStart, RemediationUID: "u1", Step: stepRestart},
		{Kind: KindActionEnd, RemediationUID: "u1", Step: stepRestart, Message: "restarted"},
		{Kind: KindActionStart, RemediationUID: "u2", Step: stepRestart},
		{Kind: KindActionStart, RemediationUID: "u3", Step: stepRestart},
		{Kind: KindActionEnd, RemediationUID: "u3", Step: stepRestart, Error: "job failed"},
	} {
		if err := j.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	// A line cut short by a crash is skipped.
	f, _ := os.OpenFile(filepath.Join(dir, FileName), os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(`{"kind":"action-end","remediationUID":"u2"`)
	_ = f.Close()

	got, err := j.Actions()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Action{
		ActionKey("u1", stepRestart): {Started: true, Ended: true, Message: "restarted"},
		ActionKey("u2", stepRestart): {Started: true},
		ActionKey("u3", stepRestart): {Started: true, Ended: true, Error: "job failed"},
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %+v, want %+v", k, got[k], w)
		}
	}
}

func TestRotate(t *testing.T) {
	dir := t.TempDir()
	j, err := Open(dir, 300)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Entry{Kind: KindActionStart, RemediationUID: "old", Step: "s"}); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if err := j.Append(Entry{Kind: KindFault, Check: "kubelet-healthz", Message: strings.Repeat("x", 50)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, FileName+".1")); err != nil {
		t.Fatalf("no rotated file: %v", err)
	}
	st, _ := os.Stat(filepath.Join(dir, FileName))
	if st.Size() > 300 {
		t.Fatalf("journal is %d bytes, limit 300", st.Size())
	}
	_ = j.Close()

	// Reopening keeps appending.
	j, err = Open(dir, 300)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	if err := j.Append(Entry{Kind: KindStart}); err != nil {
		t.Fatal(err)
	}
}
