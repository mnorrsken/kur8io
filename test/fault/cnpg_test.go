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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/plugins/cnpg"
)

// The CloudNativePG rules (charts/kur8io/rules/database/cnpg.yaml) on kind
// with the CloudNativePG operator (`make test-fault-cnpg`). The checks wait
// 10 minutes and more, so the first test breaks a database cluster for each
// of them, all at once, and each test then looks at its own.

const (
	topologyCNPG     = "cnpg"
	cnpgNamespace    = "databases"
	cnpgReplicaCheck = "database-cnpg-replica-broken"
	cnpgRecreate     = "database-cnpg-recreate-%s-replica"
	cnpgFenced       = "cnpg.io/fencedInstances"

	pgDamaged  = "damaged"
	pgOutdated = "outdated"
	pgDiverged = "diverged"
	pgStuck    = "stuck"
	pgPrimary  = "noprimary"
	pgArchive  = "archive"
	pgBlocked  = "blocked"
	pgOperator = "fault-operator"
)

var pgClusterKind = schema.GroupVersionKind{Group: "postgresql.cnpg.io", Version: "v1", Kind: "Cluster"}

var (
	cnpgOnce sync.Once
	// cnpgBroken is when the clusters were broken; zero if that failed.
	cnpgBroken time.Time
	// cnpgBefore are the instances' pods and volumes right after that.
	cnpgBefore map[string]instanceIDs
)

type instanceIDs struct{ pod, pvc types.UID }

// needCNPG breaks the database clusters once, and returns when.
func needCNPG(t *testing.T) time.Time {
	t.Helper()
	needTopology(t, topologyCNPG)
	cnpgOnce.Do(func() { breakCNPG(context.Background(), t) })
	if cnpgBroken.IsZero() {
		t.Fatal("the database clusters could not be broken")
	}
	return cnpgBroken
}

func pgCluster(name string, instances int64, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"instances": instances, "storage": map[string]any{"size": "1Gi"}}}}
	u.SetGroupVersionKind(pgClusterKind)
	u.SetNamespace(cnpgNamespace)
	u.SetName(name)
	for k, v := range spec {
		u.Object["spec"].(map[string]any)[k] = v
	}
	return u
}

// psql runs SQL in an instance.
func psql(pod string, sql ...string) (string, error) {
	args := []string{"--context", env.Context, "-n", cnpgNamespace, "exec", pod, "-c", "postgres", "--",
		"psql", "-qAt", "-v", "ON_ERROR_STOP=1"}
	for _, s := range sql {
		args = append(args, "-c", s)
	}
	out, err := run("kubectl", args...)
	return strings.TrimSpace(out), err
}

func mustPSQL(t *testing.T, pod string, sql ...string) string {
	t.Helper()
	out, err := psql(pod, sql...)
	if err != nil {
		t.Fatalf("psql in %s: %v: %s", pod, err, out)
	}
	return out
}

func pgPod(ctx context.Context, t *testing.T, name string) *corev1.Pod {
	t.Helper()
	var p corev1.Pod
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: cnpgNamespace, Name: name}, &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

// ids are the UIDs of an instance's pod and volume claim, empty when gone.
func ids(ctx context.Context, name string) instanceIDs {
	var p corev1.Pod
	var c corev1.PersistentVolumeClaim
	key := client.ObjectKey{Namespace: cnpgNamespace, Name: name}
	_ = env.Client.Get(ctx, key, &p)
	_ = env.Client.Get(ctx, key, &c)
	return instanceIDs{pod: p.UID, pvc: c.UID}
}

// clusterStatus reads a field of a Cluster's status.
func clusterStatus(ctx context.Context, name string, path ...string) any {
	u := pgCluster(name, 0, nil)
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(u), u); err != nil {
		return nil
	}
	v, _, _ := unstructured.NestedFieldNoCopy(u.Object, append([]string{"status"}, path...)...)
	return v
}

func fence(ctx context.Context, t *testing.T, cluster string, instances ...string) {
	t.Helper()
	var value any
	if len(instances) > 0 {
		b, _ := json.Marshal(instances)
		value = string(b)
	}
	b, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{cnpgFenced: value}}})
	if err := env.Client.Patch(ctx, pgCluster(cluster, 0, nil), client.RawPatch(types.MergePatchType, b)); err != nil {
		t.Fatal(err)
	}
}

// serverPID is the process of the instance's container, as its node sees it.
func serverPID(t *testing.T, p *corev1.Pod) string {
	t.Helper()
	return nodeExec(t, p.Spec.NodeName, "sh", "-c", fmt.Sprintf(
		"crictl inspect -o go-template --template '{{.info.pid}}' $(crictl ps -q --name postgres --label io.kubernetes.pod.uid=%s)", p.UID))
}

// cutOff keeps an instance from reaching any other one's server, until its
// pod is replaced.
func cutOff(t *testing.T, p *corev1.Pod) {
	t.Helper()
	nodeExec(t, p.Spec.NodeName, "nsenter", "-t", serverPID(t, p), "-n",
		"iptables", "-A", "OUTPUT", "-p", "tcp", "--dport", "5432", "-j", "DROP")
}

// onControlFile runs a command on the control file of an instance, $f.
func onControlFile(ctx context.Context, t *testing.T, p *corev1.Pod, command string) {
	t.Helper()
	var c corev1.PersistentVolumeClaim
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(p), &c); err != nil {
		t.Fatal(err)
	}
	nodeExec(t, p.Spec.NodeName, "sh", "-c", fmt.Sprintf(
		"f=$(ls -d /var/local-path-provisioner/%s_*)/pgdata/global/pg_control && %s", c.Spec.VolumeName, command))
}

// killServer is the command that kills the instance's server and its manager.
func killServer(t *testing.T, p *corev1.Pod) string {
	t.Helper()
	pid := serverPID(t, p)
	return fmt.Sprintf("kill -9 $(pgrep -P %s) %s", pid, pid)
}

// wipeControlFile kills the server and empties its control file, as a power
// loss can leave it.
func wipeControlFile(ctx context.Context, t *testing.T, p *corev1.Pod) {
	t.Helper()
	onControlFile(ctx, t, p, killServer(t, p)+" && dd if=/dev/zero of=$f bs=8192 count=1 conv=notrunc && sync $f")
}

// diverge makes the primary fail over to a replica that had less of its WAL
// than the other one.
func diverge(ctx context.Context, t *testing.T) {
	t.Helper()
	old, next, ahead := pgDiverged+"-1", pgDiverged+"-2", pgDiverged+"-3"
	cutOff(t, pgPod(ctx, t, next))
	eventually(t, "replica cut off", 5*time.Minute, func() (bool, string) {
		out, err := psql(old, "select application_name from pg_stat_replication")
		return err == nil && out == ahead, out
	})
	mustPSQL(t, old, "create table t as select generate_series(1, 1000) as a")
	eventually(t, "the other replica has it", time.Minute, func() (bool, string) {
		out, err := psql(ahead, "select count(*) from t")
		return err == nil && out == "1000", out
	})
	// Off, so that it is not the one that is promoted.
	fence(ctx, t, pgDiverged, ahead)
	eventually(t, "it is off", 5*time.Minute, func() (bool, string) {
		out, err := psql(old, "select application_name from pg_stat_replication")
		return err == nil && out == "", out
	})
	primary := pgPod(ctx, t, old)
	onControlFile(ctx, t, primary, "mv $f $f.away && "+killServer(t, primary))
	eventually(t, "failover", 5*time.Minute, func() (bool, string) {
		p := clusterStatus(ctx, pgDiverged, "currentPrimary")
		return p == next, fmt.Sprintf("%v, %v", p, clusterStatus(ctx, pgDiverged, "phase"))
	})
	onControlFile(ctx, t, pgPod(ctx, t, old), "mv $f.away $f")
	fence(ctx, t, pgDiverged)
}

func breakCNPG(ctx context.Context, t *testing.T) {
	t.Helper()
	if err := env.Client.Create(ctx, &corev1.Namespace{Name: cnpgNamespace}); err != nil {
		t.Fatal(err)
	}
	// The primary keeps 32 MB of WAL for a replica that is away.
	small := map[string]any{"postgresql": map[string]any{"parameters": map[string]any{"max_slot_wal_keep_size": "32MB",
		"wal_keep_size": "16MB", "max_wal_size": "64MB", "min_wal_size": "32MB"}}}
	healthy := map[string]int64{pgDamaged: 2, pgOutdated: 2, pgDiverged: 3, pgStuck: 2, pgPrimary: 2, pgArchive: 1}
	for name, n := range healthy {
		var spec map[string]any
		switch name {
		case pgOutdated:
			spec = small
		case pgArchive:
			// Nothing listens there.
			key := map[string]any{"name": "s3", "key": "key"}
			spec = map[string]any{"backup": map[string]any{"barmanObjectStore": map[string]any{
				"destinationPath": "s3://x/", "endpointURL": "http://127.0.0.1:1",
				"s3Credentials": map[string]any{"accessKeyId": key, "secretAccessKey": key}}}}
			if err := env.Client.Create(ctx, &corev1.Secret{Name: "s3", Namespace: cnpgNamespace,
				StringData: map[string]string{"key": "none"}}); err != nil {
				t.Fatal(err)
			}
		}
		if err := env.Client.Create(ctx, pgCluster(name, n, spec)); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "database clusters ready", 15*time.Minute, func() (bool, string) {
		ok, msg := true, []string{}
		for name, n := range healthy {
			ready, _ := clusterStatus(ctx, name, "readyInstances").(int64)
			ok = ok && ready == n
			msg = append(msg, fmt.Sprintf("%s %d/%d", name, ready, n))
		}
		slices.Sort(msg)
		return ok, strings.Join(msg, ", ")
	})
	for name := range healthy {
		if p := clusterStatus(ctx, name, "currentPrimary"); p != name+"-1" {
			t.Fatalf("primary of %s is %v", name, p)
		}
	}
	mustPSQL(t, pgDamaged+"-1", "create table t as select 42 as a")

	// A replica that is away while the primary writes more than it keeps.
	fence(ctx, t, pgOutdated, pgOutdated+"-2")
	eventually(t, "replica fenced", 5*time.Minute, func() (bool, string) {
		out, err := psql(pgOutdated+"-1", "select count(*) from pg_stat_replication")
		return err == nil && out == "0", out
	})
	mustPSQL(t, pgOutdated+"-1", "create table t (a text)")
	eventually(t, "WAL thrown away", 5*time.Minute, func() (bool, string) {
		out, err := psql(pgOutdated+"-1", "insert into t select repeat(md5(i::text), 30) from generate_series(1, 60000) i",
			"select from pg_switch_wal()", "checkpoint", "select wal_status from pg_replication_slots")
		return err == nil && strings.HasSuffix(out, "lost"), out
	})
	fence(ctx, t, pgOutdated)

	diverge(ctx, t)

	// A replica whose connection is dead.
	cutOff(t, pgPod(ctx, t, pgStuck+"-2"))

	wipeControlFile(ctx, t, pgPod(ctx, t, pgDamaged+"-2"))

	// The same, while the primary is down too.
	wipeControlFile(ctx, t, pgPod(ctx, t, pgPrimary+"-2"))
	fence(ctx, t, pgPrimary, pgPrimary+"-1")

	// It has no place for backups. One of pgArchive would wait for its archive.
	backup := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"cluster": map[string]any{"name": pgStuck}, "method": "barmanObjectStore"}}}
	backup.SetGroupVersionKind(pgClusterKind.GroupVersion().WithKind("Backup"))
	backup.SetNamespace(cnpgNamespace)
	backup.SetName(pgStuck)
	catalog := pgCluster(pgBlocked, 1, map[string]any{"imageCatalogRef": map[string]any{
		"apiGroup": pgClusterKind.Group, "kind": "ImageCatalog", "name": "none", "major": int64(18)}})
	labels := map[string]string{"app.kubernetes.io/name": "cloudnative-pg", "fault": "test"}
	operator := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: pgOperator, Namespace: cnpgNamespace, Labels: labels},
		Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "x", Image: "none.invalid/x"}}}}}}
	for _, o := range []client.Object{backup, catalog, operator} {
		if err := env.Client.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	// It waits an hour, which is too long for a test.
	var chk kur8iov1alpha1.KuratioCheck
	if err := env.Client.Get(ctx, client.ObjectKey{Name: "database-cnpg-instances-missing"}, &chk); err != nil {
		t.Fatal(err)
	}
	chk.Spec.For = metav1.Duration{Duration: 10 * time.Minute}
	if err := env.Client.Update(ctx, &chk); err != nil {
		t.Fatal(err)
	}

	eventually(t, "diverged replica found by CloudNativePG", 5*time.Minute, func() (bool, string) {
		d, _ := clusterStatus(ctx, pgDiverged, "divergedInstances").(map[string]any)
		return d[pgDiverged+"-3"] != nil, fmt.Sprintf("%v; primary %v", d, clusterStatus(ctx, pgDiverged, "currentPrimary"))
	})
	cnpgBefore = map[string]instanceIDs{}
	for _, name := range []string{pgDamaged + "-2", pgOutdated + "-2", pgDiverged + "-3", pgStuck + "-2", pgPrimary + "-2"} {
		cnpgBefore[name] = ids(ctx, name)
	}
	cnpgBroken = time.Now()
}

func dumpCNPG(t *testing.T) {
	t.Helper()
	if !t.Failed() {
		return
	}
	out, _ := run("kubectl", "--context", env.Context, "-n", cnpgNamespace, "get", "clusters.postgresql.cnpg.io,pods,pvc", "-o", "wide")
	t.Logf("databases:\n%s", out)
	out, _ = run("kubectl", "--context", env.Context, "-n", namespace, "logs", "-l", "app.kubernetes.io/component=plugin-cnpg", "--tail=30")
	t.Logf("plugin:\n%s", out)
	dump(t)
}

// follows waits until the replica gets the primary's WAL.
func follows(t *testing.T, primary, replica string) {
	t.Helper()
	eventually(t, replica+" follows "+primary, 10*time.Minute, func() (bool, string) {
		out, err := psql(primary, "select state from pg_stat_replication where application_name = '"+replica+"'")
		return err == nil && out == "streaming", out
	})
}

// recreated checks that the replica has a new pod and a new volume, and
// follows.
func recreated(ctx context.Context, t *testing.T, primary, replica string) {
	t.Helper()
	follows(t, primary, replica)
	if now, was := ids(ctx, replica), cnpgBefore[replica]; now.pod == was.pod || now.pvc == was.pvc || now.pvc == "" {
		t.Errorf("%s: pod and volume %+v, before %+v", replica, now, was)
	}
}

func replicaIncident(ctx context.Context, name string) func() *kur8iov1alpha1.KuratioIncident {
	return func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, cnpgReplicaCheck, name) }
}

// TestCNPGReplicaDamaged: a replica's control file is empty after a crash.
// The Policy lets its runbook run without asking, and it is made again.
func TestCNPGReplicaDamaged(t *testing.T) {
	since, ctx, name := needCNPG(t), context.Background(), pgDamaged+"-2"
	defer dumpCNPG(t)
	rem := waitRemediated(ctx, t, replicaIncident(ctx, name), since, 45*time.Minute)
	if want := fmt.Sprintf(cnpgRecreate, cnpg.ClassDamaged); rem.Spec.RunbookRef != want {
		t.Errorf("runbook %s, want %s", rem.Spec.RunbookRef, want)
	}
	recreated(ctx, t, pgDamaged+"-1", name)
	if out := mustPSQL(t, name, "select a from t"); out != "42" {
		t.Errorf("the new replica has %q", out)
	}
}

// approveReplica checks that nothing happens to a replica until a human
// approves its runbook, and that it is made again then.
func approveReplica(t *testing.T, primary, name, reason string) {
	t.Helper()
	since, ctx := needCNPG(t), context.Background()
	defer dumpCNPG(t)
	rem := awaitingApproval(ctx, t, replicaIncident(ctx, name), fmt.Sprintf(cnpgRecreate, reason), since, 45*time.Minute)
	if now := ids(ctx, name); now != cnpgBefore[name] {
		t.Fatalf("%s was replaced without approval: %+v, before %+v", name, now, cnpgBefore[name])
	}
	approve(ctx, t, rem)
	if phase := remediationEnds(ctx, t, rem); phase != kur8iov1alpha1.RemediationSucceeded {
		t.Fatalf("remediation %s: %v", phase, rem.Status.Conditions)
	}
	recreated(ctx, t, primary, name)
}

// TestCNPGReplicaOutdated: the primary has thrown away WAL the replica
// needs. Its pod is ready and CloudNativePG calls the cluster healthy.
func TestCNPGReplicaOutdated(t *testing.T) {
	needTopology(t, topologyCNPG)
	approveReplica(t, pgOutdated+"-1", pgOutdated+"-2", cnpg.ClassOutdated)
}

// TestCNPGReplicaDiverged: the replica had replayed more than the one that
// was promoted.
func TestCNPGReplicaDiverged(t *testing.T) {
	needTopology(t, topologyCNPG)
	approveReplica(t, pgDiverged+"-2", pgDiverged+"-3", cnpg.ClassDiverged)
}

// TestCNPGReplicaStuck: a replica cannot reach the primary, and nothing says
// that its data is bad. A new pod helps, and the volume stays.
func TestCNPGReplicaStuck(t *testing.T) {
	since, ctx, name := needCNPG(t), context.Background(), pgStuck+"-2"
	defer dumpCNPG(t)
	rem := waitRemediated(ctx, t, replicaIncident(ctx, name), since, 45*time.Minute)
	if want := "database-cnpg-restart-replica"; rem.Spec.RunbookRef != want {
		t.Errorf("runbook %s, want %s", rem.Spec.RunbookRef, want)
	}
	follows(t, pgStuck+"-1", name)
	if now, was := ids(ctx, name), cnpgBefore[name]; now.pod == was.pod || now.pvc != was.pvc {
		t.Errorf("pod and volume %+v, before %+v", now, was)
	}
}

// TestCNPGDetect: the faults that are only reported.
func TestCNPGDetect(t *testing.T) {
	since, ctx := needCNPG(t), context.Background()
	defer dumpCNPG(t)
	for _, c := range []struct{ check, target string }{
		{"no-primary", pgPrimary}, {"blocked", pgBlocked}, {"instances-missing", pgBlocked},
		{"archiving-failing", pgArchive}, {"backup-failed", pgStuck}, {"operator-down", pgOperator},
	} {
		eventually(t, c.check, 45*time.Minute, func() (bool, string) {
			inc := incidentForTarget(ctx, "database-cnpg-"+c.check, c.target)
			if inc == nil {
				return false, "no incident yet"
			}
			return inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed, fmt.Sprintf("%s after %s: %v", inc.Status.Phase,
				time.Since(since).Round(time.Second), inc.Status.Evidence)
		})
	}
	for _, target := range []string{pgDamaged, pgOutdated, pgStuck} {
		// There is a short one from before the cluster was up.
		if inc := incidentForTarget(ctx, "database-cnpg-no-primary", target); inc != nil &&
			inc.Status.Phase != kur8iov1alpha1.IncidentResolved {
			t.Errorf("incident for the healthy primary of %s: %+v", target, inc.Status)
		}
	}
}

// TestCNPGNoPrimary: a replica is damaged, and the primary is down as well.
// Its data may be the last there is: nothing touches it.
func TestCNPGNoPrimary(t *testing.T) {
	since, ctx, name := needCNPG(t), context.Background(), pgPrimary+"-2"
	defer dumpCNPG(t)
	time.Sleep(time.Until(since.Add(20 * time.Minute)))
	if now := ids(ctx, name); now != cnpgBefore[name] {
		t.Errorf("%s was replaced: %+v, before %+v", name, now, cnpgBefore[name])
	}
	var rems kur8iov1alpha1.KuratioRemediationList
	if err := env.Client.List(ctx, &rems); err != nil {
		t.Fatal(err)
	}
	for _, r := range rems.Items {
		if strings.HasPrefix(r.Spec.Target.Name, pgPrimary) {
			t.Errorf("remediation %s for %s", r.Name, r.Spec.Target.Name)
		}
	}
	// The plugin refuses on its own too, whatever asks it.
	out, _ := run("kubectl", "--context", env.Context, "-n", cnpgNamespace, "get", "pod", name, "-o", "yaml")
	if bytes.Contains([]byte(out), []byte("unrecoverable")) {
		t.Errorf("%s is marked:\n%s", name, out)
	}
}
