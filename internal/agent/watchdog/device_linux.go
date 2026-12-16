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

package watchdog

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// From linux/watchdog.h: _IOWR('W', 6, int) and _IOR('W', 7, int).
const (
	wdiocSetTimeout = 0xC0045706
	wdiocGetTimeout = 0x80045707
)

func openDevice(path string, timeout time.Duration) (Device, time.Duration, error) {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if errors.Is(err, syscall.EBUSY) {
		return nil, 0, fmt.Errorf("%s is held by another process (systemd's RuntimeWatchdogSec?): %w", path, err)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("opening %s (is a watchdog driver such as softdog loaded?): %w", path, err)
	}
	fd := int(f.Fd())
	if err := unix.IoctlSetPointerInt(fd, wdiocSetTimeout, int(timeout.Seconds())); err != nil {
		_, _ = f.Write([]byte("V"))
		_ = f.Close()
		return nil, 0, fmt.Errorf("setting the timeout of %s: %w", path, err)
	}
	got := timeout
	if s, err := unix.IoctlGetInt(fd, wdiocGetTimeout); err == nil && s > 0 {
		got = time.Duration(s) * time.Second
	}
	return f, got, nil
}
