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
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
)

// A node's mount table: a pod's CSI volume and a staging mount on an ext4
// that went read-only, a readOnly volume, a secret, the root filesystem, a
// local volume with a space in its path, also gone read-only, an ext4
// volume still read-write with errors counted (sdf, in testSys), and one
// with none (sdg).
const testMountInfo = `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw,errors=remount-ro
30 22 0:25 / /var/lib/kubelet/pods/uid-1/volumes/kubernetes.io~secret/token rw,relatime - tmpfs tmpfs rw,size=1024k
31 22 8:16 / /var/lib/kubelet/plugins/kubernetes.io/csi/rbd.csi.ceph.com/abc/globalmount rw,relatime - ext4 /dev/rbd0 ro,errors=remount-ro
32 22 8:16 / /var/lib/kubelet/pods/uid-1/volumes/kubernetes.io~csi/pvc-1/mount rw,relatime - ext4 /dev/rbd0 ro,errors=remount-ro
33 22 8:32 / /var/lib/kubelet/pods/uid-2/volumes/kubernetes.io~csi/pvc-2/mount ro,relatime - ext4 /dev/rbd1 ro
34 22 8:48 /data /var/lib/kubelet/pods/uid-3/volumes/kubernetes.io~local-volume/my\040disk rw,relatime shared:5 - xfs /dev/sdb ro
35 22 8:64 / /mnt/backup rw,relatime - ext4 /dev/sdc ro
36 22 8:80 / /var/lib/kubelet/pods/uid-4/volumes/kubernetes.io~csi/pvc-4/mount rw,relatime - ext4 /dev/sdf rw,errors=remount-ro
37 22 8:96 / /var/lib/kubelet/pods/uid-5/volumes/kubernetes.io~csi/pvc-5/mount rw,relatime - ext4 /dev/sdg rw
`

// testSys makes a sysfs with the block devices sdf (2 errors since
// 2026-12-20 12:00 UTC) and sdg (none).
func testSys(t *testing.T) string {
	t.Helper()
	sys := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(sys, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sys, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(sys, "dev", "block"), 0o755); err != nil {
		t.Fatal(err)
	}
	for mm, dev := range map[string]string{"8:80": "sdf", "8:96": "sdg"} {
		if err := os.Symlink("../../devices/pci0000:00/block/"+dev, filepath.Join(sys, "dev", "block", mm)); err != nil {
			t.Fatal(err)
		}
	}
	write("fs/ext4/sdf/errors_count", "2\n")
	write("fs/ext4/sdf/first_error_time", "1797768000\n")
	write("fs/ext4/sdg/errors_count", "0\n")
	return sys
}

func TestVolumeMounts(t *testing.T) {
	root := t.TempDir()
	src := &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeVolumeMounts}
	env := &Env{HostRoot: root, SysRoot: testSys(t)}

	r := Run(context.Background(), env, src)
	if r["ok"] != false || r["failedCount"] != int64(0) {
		t.Fatalf("without a mount table: %v", r)
	}

	if err := os.MkdirAll(filepath.Join(root, "proc", "1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "proc", "1", "mountinfo"), []byte(testMountInfo), 0o644); err != nil {
		t.Fatal(err)
	}
	r = Run(context.Background(), env, src)
	if r["ok"] != false || r["volumes"] != int64(7) || r["failedCount"] != int64(4) {
		t.Fatalf("result %v; want 7 volumes, 4 failed", r)
	}
	list := r["failed"].([]any)
	want := []struct {
		mountPoint, podUID, volume, reason string
		errors                             int64
	}{
		{"/var/lib/kubelet/plugins/kubernetes.io/csi/rbd.csi.ceph.com/abc/globalmount", "", "", reasonReadOnly, 0},
		{"/var/lib/kubelet/pods/uid-1/volumes/kubernetes.io~csi/pvc-1/mount", "uid-1", "pvc-1", reasonReadOnly, 0},
		{"/var/lib/kubelet/pods/uid-3/volumes/kubernetes.io~local-volume/my disk", "uid-3", "my disk", reasonReadOnly, 0},
		{"/var/lib/kubelet/pods/uid-4/volumes/kubernetes.io~csi/pvc-4/mount", "uid-4", "pvc-4", reasonErrors, 2},
	}
	for i, w := range want {
		got := list[i].(map[string]any)
		if got["mountPoint"] != w.mountPoint || got["podUID"] != w.podUID || got["volume"] != w.volume ||
			got["reason"] != w.reason || got["errors"] != w.errors {
			t.Errorf("failed[%d] = %v; want %+v", i, got, w)
		}
	}
	if got := list[3].(map[string]any)["firstError"]; got != "2026-12-20T12:00:00Z" {
		t.Errorf("firstError = %v", got)
	}

	e, err := engine.New()
	if err != nil {
		t.Fatal(err)
	}
	ok, err := e.EvalBool(context.Background(), engine.KindCheckNode,
		"result.failedCount > 0 && result.failed.exists(m, m.volume == 'pvc-4' && m.errors > 1)",
		map[string]any{varResult: map[string]any(r), "node": map[string]any{}, "maintenanceNodes": []string{}})
	if err != nil || !ok {
		t.Fatalf("CEL on the result: %v %v", ok, err)
	}

	// A kubelet with another root directory.
	env.KubeletDir = "/srv/kubelet"
	if r = Run(context.Background(), env, src); r["volumes"] != int64(0) || r["ok"] != true {
		t.Fatalf("other kubelet dir: %v", r)
	}
}

// varResult is the CEL variable that holds a probe's result.
const varResult = "result"

func TestParseMountInfoMalformed(t *testing.T) {
	if _, err := parseMountInfo(strings.NewReader("22 1 8:1 / / rw\n")); err == nil {
		t.Fatal("no error for a line without its separator")
	}
}
