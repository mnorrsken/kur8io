//go:build fault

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

package fault

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	imageDiskCheck    = "capacity-image-filesystem-filling"
	logsCheck         = "capacity-container-logs-large"
	removeImages      = "capacity-remove-unused-images"
	containerdRoot    = "/var/lib/containerd"
	journalDir        = "/var/log/journal/0123456789abcdef0123456789abcdef"
	archivedJournal   = journalDir + "/system@0123456789abcdef0123456789abcdef-0000000000000001-0000000000000001.journal"
	unusedImagePrefix = "kur8io-fault-unused"
)

// smallImageDisk moves the node's images to a filesystem of their own with
// size MiB, and back when the test ends.
func smallImageDisk(t *testing.T, node string, size int) {
	t.Helper()
	const img, tmp = "/var/lib/kur8io-fault-images.img", "/mnt/kur8io-fault-images"
	// Containers hold mounts in containerd's folder, so they all stop.
	stop := "systemctl stop kubelet && crictl pods -q | xargs -r crictl stopp >/dev/null 2>&1; " +
		"systemctl stop containerd; pkill -f '[c]ontainerd-shim'; sleep 2; "
	nodeExec(t, node, "sh", "-c", fmt.Sprintf("set -e; truncate -s %[1]dM %[2]s; mkfs.ext4 -q -F -m 0 %[2]s; mkdir -p %[3]s; "+
		"mount -o loop %[2]s %[3]s", size, img, tmp))
	t.Cleanup(func() {
		_, _ = onNode(node, "sh", "-c", stop+fmt.Sprintf("umount %[1]s; umount %[2]s; rm -f %[3]s; "+
			"systemctl start containerd kubelet", containerdRoot, tmp, img))
		eventually(t, "node ready again", 3*time.Minute, func() (bool, string) {
			return nodeReady(context.Background(), node), "not ready"
		})
	})
	nodeExec(t, node, "sh", "-c", stop+fmt.Sprintf("set -e; cp -a %[1]s/. %[2]s/; umount %[2]s; "+
		"mount -o loop %[3]s %[1]s; systemctl start containerd kubelet", containerdRoot, tmp, img))
	eventually(t, "node ready", 3*time.Minute, func() (bool, string) {
		return nodeReady(context.Background(), node), "not ready"
	})
}

// loadUnusedImage puts an image of mib MiB that no one uses on the node.
func loadUnusedImage(t *testing.T, node, name string, mib int) {
	t.Helper()
	dir := t.TempDir()
	if out, err := run("sh", "-c", fmt.Sprintf("dd if=/dev/urandom of=%s/blob bs=1048576 count=%d 2>&1", dir, mib)); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\nCOPY blob /blob\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := run("sh", "-c", fmt.Sprintf("docker build -q -t %[1]s %[2]s && docker save %[1]s | "+
		"docker exec -i %[3]s ctr -n k8s.io images import - && docker rmi %[1]s", name, dir, node)); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// diskUsed is how many percent of the filesystem at dir are used.
func diskUsed(t *testing.T, node, dir string) int {
	t.Helper()
	out := nodeExec(t, node, "sh", "-c", "df --output=size,avail -B1M "+dir+" | tail -1")
	f := strings.Fields(out)
	if len(f) != 2 {
		t.Fatalf("df: %q", out)
	}
	size, _ := strconv.Atoi(f[0])
	avail, _ := strconv.Atoi(f[1])
	return (size - avail) * 100 / size
}

func hasImage(t *testing.T, node, name string) bool {
	t.Helper()
	return strings.Contains(nodeExec(t, node, "crictl", "images"), name)
}

// TestCapacityImageDiskFilling: the disk with the node's images fills up
// slowly. Kuratio sees from the forecast that it will be full within a day,
// long before 80%, and removes the largest unused image; the disk is then
// below the target, so the smaller unused one stays, as does the image a
// running pod uses. The rule's 24 hours are 2 minutes here.
func TestCapacityImageDiskFilling(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	node := env.Cluster + "-worker2"
	defer dump(t)

	changeRunbook(t, removeImages, func(s *kur8iov1alpha1.RunbookSpec) {
		s.Steps[0].Action.RemoveUnusedImages.UnusedFor = metav1.Duration{Duration: 2 * time.Minute}
	})

	smallImageDisk(t, node, 10240)
	small, large := unusedImagePrefix+"-small:1", unusedImagePrefix+"-large:1"
	loadUnusedImage(t, node, small, 50)
	loadUnusedImage(t, node, large, 1000)
	// Other files up to 71%.
	nodeExec(t, node, "sh", "-c", fmt.Sprintf(
		"set -- $(df --output=size,avail -B1M %[1]s | tail -1); fallocate -l $(( $2 - $1 * 29 / 100 ))M %[1]s/kur8io-fault-fill",
		containerdRoot))
	t.Logf("start: %d%% used", diskUsed(t, node, containerdRoot))
	start := time.Now()
	// 10 MiB a minute: full in about five hours.
	nodeExec(t, node, "systemd-run", "--expand-environment=no", "--unit", "kur8io-fault-fill", "--collect", "sh", "-c",
		"i=0; while :; do i=$((i+1)); fallocate -l ${i}0M "+containerdRoot+"/kur8io-fault-grow; sleep 60; done")
	t.Cleanup(func() { _, _ = onNode(node, "systemctl", "stop", "kur8io-fault-fill") })
	time.Sleep(5 * time.Second)
	nodeExec(t, node, "ls", containerdRoot+"/kur8io-fault-grow")

	highest := 0
	find := func() *kur8iov1alpha1.KuratioIncident {
		highest = max(highest, diskUsed(t, node, containerdRoot))
		return incidentFor(ctx, imageDiskCheck, node)
	}
	rem := waitRemediated(ctx, t, find, start, 25*time.Minute)
	if rem.Spec.RunbookRef != removeImages {
		t.Fatalf("runbook %s ran", rem.Spec.RunbookRef)
	}
	if highest >= 80 {
		t.Errorf("the disk was %d%% full before the forecast was acted on", highest)
	}
	if hasImage(t, node, unusedImagePrefix+"-large") {
		t.Error("the large unused image is still there")
	}
	if msg := rem.Status.Steps[0].Message; !strings.Contains(msg, large) {
		t.Errorf("message %q does not name %s first", msg, large)
	}
	// Nothing in use was removed: every pod of the node still runs.
	var pods corev1.PodList
	if err := env.Client.List(ctx, &pods, client.MatchingFields{"spec.nodeName": node}); err != nil {
		t.Fatal(err)
	}
	images := nodeExec(t, node, "crictl", "images", "--no-trunc", "-o", "json")
	for _, p := range pods.Items {
		for _, c := range p.Status.ContainerStatuses {
			if id := c.ImageID[strings.LastIndex(c.ImageID, "@")+1:]; id != "" && !strings.Contains(images, id) {
				t.Errorf("image %s of pod %s was removed", c.ImageID, p.Name)
			}
		}
	}
}

// TestCapacityJournalVacuumed: an old journal of 1 GiB on the node's disk,
// which also holds the images. The check's limit is on the journal here: the
// disk of a kind node is the machine's, and others write to it too.
func TestCapacityJournalVacuumed(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	node := env.Cluster + "-worker"
	defer dump(t)

	nodeExec(t, node, "sh", "-c", fmt.Sprintf("mkdir -p %s && fallocate -l 1500M %s && touch -d '3 days ago' %s && "+
		"fallocate -l 10M %s/system.journal", journalDir, archivedJournal, archivedJournal, journalDir))
	t.Cleanup(func() { _, _ = onNode(node, "rm", "-rf", "/var/log/journal") })
	const check = "capacity-node-filesystem-filling"
	changeCheck(t, check, func(s *kur8iov1alpha1.CheckSpec) {
		s.FaultWhen = kur8iov1alpha1.CELExpression(fmt.Sprintf(
			"node.metadata.name == %q && result.journalBytes > %d", node, 1000<<20))
		s.For, s.Interval = metav1.Duration{Duration: time.Minute}, metav1.Duration{Duration: 15 * time.Second}
	})
	start := time.Now()
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, check, node) }, start,
		8*time.Minute)
	if rem.Spec.RunbookRef != "capacity-free-node-disk" {
		t.Fatalf("runbook %s ran", rem.Spec.RunbookRef)
	}
	if left := strings.TrimSpace(nodeExec(t, node, "ls", journalDir)); left != "system.journal" {
		t.Fatalf("journal files left: %q", left)
	}
}

// TestCapacityLargeLogs: a pod's log file grows past 1 GiB, as with log
// rotation off. Kuratio reports it, names the pod and deletes nothing.
func TestCapacityLargeLogs(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	changeCheck(t, logsCheck, func(s *kur8iov1alpha1.CheckSpec) {
		s.For, s.Interval = metav1.Duration{Duration: 30 * time.Second}, metav1.Duration{Duration: 15 * time.Second}
	})
	// In the folder of a pod that runs: the kubelet deletes other folders.
	d := busybox(t, "default", "kur8io-fault-logs", 1, corev1.ResourceRequirements{}, "sleep", "3600")
	var pod corev1.Pod
	eventually(t, "pod running", 3*time.Minute, func() (bool, string) {
		var pods corev1.PodList
		if err := env.Client.List(ctx, &pods, client.InNamespace("default"),
			client.MatchingLabels(d.Spec.Selector.MatchLabels)); err != nil || len(pods.Items) != 1 {
			return false, fmt.Sprintf("%d pods, %v", len(pods.Items), err)
		}
		pod = pods.Items[0]
		return pod.Status.Phase == corev1.PodRunning, string(pod.Status.Phase)
	})
	node := pod.Spec.NodeName
	log := fmt.Sprintf("/var/log/pods/default_%s_%s/main/0.log.old", pod.Name, pod.UID)
	nodeExec(t, node, "fallocate", "-l", "1100M", log)
	eventually(t, "large logs reported", 4*time.Minute, func() (bool, string) {
		inc := incidentForTarget(ctx, logsCheck, pod.Name)
		if inc == nil {
			return false, "no incident yet"
		}
		return inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed, string(inc.Status.Phase)
	})
	nodeExec(t, node, "ls", log)
}
