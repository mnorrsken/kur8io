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
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// DefaultKubeletDir is the kubelet's root directory on kubeadm and k3s.
const DefaultKubeletDir = "/var/lib/kubelet"

// maxFailedMounts is how many failed mounts a VolumeMounts result lists.
const maxFailedMounts = 20

// Why a VolumeMounts mount failed.
const (
	// reasonReadOnly: the kubelet mounted it read-write, and its
	// filesystem is now read-only.
	reasonReadOnly = "read-only"
	// reasonErrors: ext4 recorded errors on it since its last fsck.
	reasonErrors = "errors"
)

// volumeMounts reads the node's mount table (its init process's
// mountinfo, under HostRoot/proc) and looks at the kubelet's volume mounts:
// those under the kubelet's pods and plugins directories. One has failed
// when:
//
//   - the kubelet mounted it read-write and its filesystem is now read-only,
//     which btrfs does, and ext4 with errors=remount-ro did before Linux 6.6,
//     after an I/O or metadata error. Mounts made read-only on purpose
//     (readOnly volumes, ReadOnlyMany claims) are read-only per mount, and
//     are left out.
//   - it is ext2, ext3 or ext4 and the filesystem counts errors since its
//     last fsck (SysRoot/fs/ext4/<device>/errors_count). Since Linux 6.6
//     ext4 with errors=remount-ro no longer turns read-only after an
//     error: it shuts down and returns EIO, and the mount table still
//     says read-write.
//
// It adds:
//
//	volumes      int, the kubelet volume mounts seen
//	failed       list of {mountPoint, source, fsType, podUID, volume,
//	             reason string, errors int, firstError string (RFC 3339,
//	             empty if none)}, the first 20; reason is read-only or
//	             errors; podUID and volume are empty for a CSI driver's
//	             staging mount
//	failedCount  int, how many there are
//
// ok is false when one has failed, or when the mount table cannot be read.
func volumeMounts(env *Env, r Result) {
	r["volumes"] = int64(0)
	r["failed"] = []any{}
	r["failedCount"] = int64(0)
	kubelet := env.KubeletDir
	if kubelet == "" {
		kubelet = DefaultKubeletDir
	}
	sys := env.SysRoot
	if sys == "" {
		sys = "/sys"
	}
	f, err := os.Open(filepath.Join(env.HostRoot, "proc", "1", "mountinfo"))
	if err != nil {
		r.fail(fmt.Errorf("reading the node's mount table: %w", err))
		return
	}
	defer func() { _ = f.Close() }()
	mounts, err := parseMountInfo(f)
	if err != nil {
		r.fail(fmt.Errorf("reading the node's mount table: %w", err))
		return
	}
	var count, seen int64
	list := []any{}
	for _, m := range mounts {
		podUID, volume, ok := kubeletVolume(kubelet, m.mountPoint)
		if !ok {
			continue
		}
		seen++
		reason := ""
		errs, first := ext4Errors(sys, m)
		switch {
		case slices.Contains(m.mountOptions, "rw") && slices.Contains(m.superOptions, "ro"):
			reason = reasonReadOnly
		case errs > 0:
			reason = reasonErrors
		default:
			continue
		}
		count++
		if len(list) < maxFailedMounts {
			list = append(list, map[string]any{"mountPoint": m.mountPoint, "source": m.source, "fsType": m.fsType,
				"podUID": podUID, "volume": volume, "reason": reason, "errors": errs, "firstError": first})
		}
	}
	r["volumes"], r["failed"], r["failedCount"] = seen, list, count
	if count > 0 {
		r.fail(fmt.Errorf("%d volume mounts are on a filesystem that failed", count))
	}
}

// ext4Errors reads how many errors an ext2, ext3 or ext4 filesystem has
// counted since its last fsck, and when the first was (RFC 3339). Other
// filesystems, and one whose counters cannot be read, give 0.
func ext4Errors(sys string, m mountInfo) (int64, string) {
	if m.fsType != "ext4" && m.fsType != "ext3" && m.fsType != "ext2" {
		return 0, ""
	}
	link, err := os.Readlink(filepath.Join(sys, "dev", "block", m.majorMinor))
	if err != nil {
		return 0, ""
	}
	dir := filepath.Join(sys, "fs", "ext4", filepath.Base(link))
	n, err := readInt(filepath.Join(dir, "errors_count"))
	if err != nil || n == 0 {
		return 0, ""
	}
	first := ""
	if t, err := readInt(filepath.Join(dir, "first_error_time")); err == nil && t > 0 {
		first = time.Unix(t, 0).UTC().Format(time.RFC3339)
	}
	return n, first
}

// readInt reads a file that holds one decimal number.
func readInt(path string) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
}

// kubeletVolume says whether mountPoint is one of the kubelet's volume
// mounts: a pod's volume (pods/<uid>/volumes/<plugin>/<name>, and a CSI
// volume's .../<name>/mount), or a CSI driver's staging mount under
// plugins/. For a pod's volume it returns the pod's UID and the volume's
// name (the PersistentVolume's for a CSI volume).
func kubeletVolume(kubelet, mountPoint string) (podUID, volume string, ok bool) {
	rel, found := strings.CutPrefix(mountPoint, strings.TrimSuffix(kubelet, "/")+"/")
	if !found {
		return "", "", false
	}
	parts := strings.Split(rel, "/")
	switch {
	case len(parts) >= 5 && parts[0] == "pods" && parts[2] == "volumes":
		return parts[1], parts[4], true
	case len(parts) >= 3 && parts[0] == "plugins" && strings.HasPrefix(parts[1], "kubernetes.io") &&
		parts[len(parts)-1] == "globalmount":
		return "", "", true
	}
	return "", "", false
}

// mountInfo is one line of /proc/<pid>/mountinfo.
type mountInfo struct {
	majorMinor, mountPoint, fsType, source string
	mountOptions, superOptions             []string
}

// parseMountInfo reads a mountinfo file: ID, parent ID, major:minor, root,
// mount point, mount options, optional fields up to "-", then the
// filesystem type, the source and the superblock's options.
func parseMountInfo(r io.Reader) ([]mountInfo, error) {
	var out []mountInfo
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for s.Scan() {
		fields := strings.Fields(s.Text())
		sep := slices.Index(fields, "-")
		if sep < 6 || len(fields) < sep+4 {
			return nil, fmt.Errorf("malformed mountinfo line %q", s.Text())
		}
		out = append(out, mountInfo{
			majorMinor:   fields[2],
			mountPoint:   unescapeMount(fields[4]),
			mountOptions: strings.Split(fields[5], ","),
			fsType:       fields[sep+1],
			source:       unescapeMount(fields[sep+2]),
			superOptions: strings.Split(fields[sep+3], ","),
		})
	}
	return out, s.Err()
}

// unescapeMount undoes the octal escapes (\040 for a space) of mountinfo.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
