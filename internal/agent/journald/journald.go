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

// Package journald reads the files of the node's systemd journal.
package journald

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// Dir is where journald keeps a persistent journal, on the host. A journal
// in /run is in memory and takes no disk.
const Dir = "/var/log/journal"

// File is one journal file.
type File struct {
	Path string
	Size int64
	// Modified is the last write: for an archived file, when it was closed.
	Modified time.Time
	// Archived files are closed. journald writes to the others.
	Archived bool
}

var (
	// machineDir is a machine ID, with the name of a journal namespace.
	machineDir = regexp.MustCompile(`^[0-9a-f]{32}(\.[A-Za-z0-9_.-]+)?$`)
	// archived is a rotated file (name@seqnum-id-first-seqnum-first-time) or
	// one that was damaged and set aside (name@time-random.journal~), as
	// journalctl --vacuum-size tells them apart.
	archived = regexp.MustCompile(
		`^.+@([0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{16}\.journal|[0-9a-f]{16}-[0-9a-f]{16}\.journal~)$`)
)

// Files lists the journal's files under hostRoot, oldest first. A node
// without a persistent journal has none. Links are not followed.
func Files(hostRoot string) ([]File, error) {
	root := filepath.Join(hostRoot, Dir)
	dirs, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []File
	for _, d := range dirs {
		if !d.IsDir() || !machineDir.MatchString(d.Name()) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(root, d.Name()))
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			ext := filepath.Ext(e.Name())
			if !e.Type().IsRegular() || (ext != ".journal" && ext != ".journal~") {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				// journald removed it meanwhile.
				continue
			}
			out = append(out, File{Path: filepath.Join(root, d.Name(), e.Name()), Size: fi.Size(),
				Modified: fi.ModTime(), Archived: archived.MatchString(e.Name())})
		}
	}
	slices.SortStableFunc(out, func(a, b File) int { return a.Modified.Compare(b.Modified) })
	return out, nil
}

// Size is the size of all files together.
func Size(files []File) int64 {
	var n int64
	for _, f := range files {
		n += f.Size
	}
	return n
}
