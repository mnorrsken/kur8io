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

package probe

import (
	"errors"

	"golang.org/x/sys/unix"
)

// inotifySpare is how many inotify instances must still be free. The agent
// has them open for a moment.
const inotifySpare = 5

// tryInotify reports whether root can no longer open inotifySpare inotify
// instances, or add a watch.
func tryInotify() (noInstances, noWatches bool, err error) {
	for i := range inotifySpare {
		fd, err := unix.InotifyInit1(unix.IN_CLOEXEC)
		if errors.Is(err, unix.EMFILE) {
			return true, false, nil
		}
		if err != nil {
			return false, false, err
		}
		defer func() { _ = unix.Close(fd) }()
		if i > 0 {
			continue
		}
		switch _, err := unix.InotifyAddWatch(fd, "/", unix.IN_DELETE_SELF); {
		case errors.Is(err, unix.ENOSPC):
			noWatches = true
		case err != nil:
			return false, false, err
		}
	}
	return false, noWatches, nil
}

// clockSynchronized reports whether a service on the node tells the kernel
// that the clock is synchronized. Reading that needs no privilege.
func clockSynchronized() bool {
	var t unix.Timex
	state, err := unix.Adjtimex(&t)
	return err == nil && state != unix.TIME_ERROR && t.Status&unix.STA_UNSYNC == 0
}
