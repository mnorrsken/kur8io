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
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	// topologyPlatform is kind.yaml with cert-manager, Argo CD, K8up, Velero
	// and what platform.yaml holds.
	topologyPlatform = "platform"
	platformNS       = "fault-platform"
	argoNS           = "argocd"
	argoController   = "argocd-application-controller"
	nameLabel        = "app.kubernetes.io/name"
	issuerCheck      = "networking-issuer-not-ready"
	argoStuckCheck   = "gitops-argocd-controller-stuck"
	argoReadyCheck   = "gitops-argocd-not-ready"
	argoLoadCheck    = "gitops-argocd-cannot-load"
	argoAppCheck     = "gitops-app-cannot-sync"
	k8upFailCheck    = "backup-k8up-failing"
	k8upMissCheck    = "backup-k8up-missing"
	veleroFailCheck  = "backup-velero-failing"
	veleroMissCheck  = "backup-velero-missing"
	veleroStoreCheck = "backup-velero-location-unavailable"
	veleroRepoCheck  = "backup-velero-repository-not-ready"
	exampleRepo      = "https://github.com/argoproj/argocd-example-apps"
	exampleChart     = "helm-guestbook"
)

// quicker is quickCheck, with a waiting time in the check's own expressions
// replaced too.
func quicker(t *testing.T, check, from, to string) {
	t.Helper()
	changeCheck(t, check, func(s *kur8iov1alpha1.CheckSpec) {
		found := false
		replace := func(x *kur8iov1alpha1.CELExpression) {
			was := string(*x)
			*x = kur8iov1alpha1.CELExpression(strings.ReplaceAll(was, "'"+from+"'", "'"+to+"'"))
			found = found || string(*x) != was
		}
		replace(&s.FaultWhen)
		for i := range s.Variables {
			replace(&s.Variables[i].Expression)
		}
		if !found {
			t.Fatalf("%s has no %s", check, from)
		}
	})
	quickCheck(t, check)
}

// onlyPod is the one pod with the name label.
func onlyPod(ctx context.Context, t *testing.T, ns, name string) *corev1.Pod {
	t.Helper()
	var pods corev1.PodList
	eventually(t, "one pod "+name, 3*time.Minute, func() (bool, string) {
		err := env.Client.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels{nameLabel: name})
		return err == nil && len(pods.Items) == 1 && pods.Items[0].Status.Phase == corev1.PodRunning, fmt.Sprint(len(pods.Items), err)
	})
	return &pods.Items[0]
}

// newPod waits until a pod of a StatefulSet, which keeps its name, is
// another one.
func newPod(ctx context.Context, t *testing.T, old *corev1.Pod) {
	t.Helper()
	eventually(t, old.Name+" is replaced", 2*time.Minute, func() (bool, string) {
		var p corev1.Pod
		err := env.Client.Get(ctx, client.ObjectKeyFromObject(old), &p)
		return err == nil && p.UID != old.UID && p.Status.Phase == corev1.PodRunning, fmt.Sprint(p.Status.Phase, err)
	})
}

// field reads a string field of an object of any kind.
func field(ctx context.Context, apiVersion, kind, ns, name string, path ...string) string {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, u); err != nil {
		return ""
	}
	v, _, _ := unstructured.NestedString(u.Object, path...)
	return v
}

func quiet(t *testing.T, check, ns, name string) {
	t.Helper()
	if inc := incidentIn(t, check, ns, name); inc != nil {
		t.Errorf("%s about %s, which works: %v", check, name, inc.Status.Evidence)
	}
}

// freezeAll stops every process of a pod's program, whose name can be too
// long for freeze.
func freezeAll(t *testing.T, node, program string) {
	t.Helper()
	nodeExec(t, node, "pkill", "-STOP", "-f", "^[^ ]*"+program)
	t.Cleanup(func() { _, _ = onNode(node, "pkill", "-CONT", "-f", "^[^ ]*"+program) })
}

// TestCertManagerHung freezes the cainjector. It has no probe at all, so its
// pod stays Ready, and only its Lease shows it. Kuratio restarts it.
func TestCertManagerHung(t *testing.T) {
	needTopology(t, topologyPlatform)
	ctx := context.Background()
	defer dump(t)
	const check = "networking-cert-manager-hung"
	quickCheck(t, check)
	old := onlyPod(ctx, t, "cert-manager", "cainjector")
	freezeAll(t, old.Spec.NodeName, "cainjector")
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentIn(t, check, "cert-manager", old.Name) },
		time.Now(), 12*time.Minute)
	if rem.Spec.RunbookRef != "networking-restart-cert-manager" || !replaced(ctx, old) {
		t.Fatalf("runbook %s ran; the old pod is gone: %t", rem.Spec.RunbookRef, replaced(ctx, old))
	}
}

// TestIssuerNotReady: a CA issuer whose Secret is missing, a ClusterIssuer
// whose ACME server is not there, and one that works.
func TestIssuerNotReady(t *testing.T) {
	needTopology(t, topologyPlatform)
	defer dump(t)
	const clusterCheck = "networking-clusterissuer-not-ready"
	quickCheck(t, issuerCheck)
	quickCheck(t, clusterCheck)
	apply(t, `
apiVersion: cert-manager.io/v1
kind: Issuer
metadata: {name: issuer-works, namespace: default}
spec: {selfSigned: {}}
---
apiVersion: cert-manager.io/v1
kind: Issuer
metadata: {name: issuer-no-secret, namespace: default}
spec: {ca: {secretName: not-there}}
---
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata: {name: issuer-no-server}
spec: {acme: {server: "https://not-there.fault-platform/dir", privateKeySecretRef: {name: account}, solvers: [{http01: {ingress: {}}}]}}
`)
	reported(t, issuerCheck, "default", "issuer-no-secret", "not-there", 4*time.Minute)
	reported(t, clusterCheck, "", "issuer-no-server", "ErrRegisterACMEAccount", 4*time.Minute)
	quiet(t, issuerCheck, "default", "issuer-works")
}

// TestACMEChallengeFails: a certificate for a name that is not in DNS, from
// an ACME server that works. The incident says why the challenge hangs.
func TestACMEChallengeFails(t *testing.T) {
	needTopology(t, topologyPlatform)
	defer dump(t)
	quickCheck(t, certificateCheck)
	apply(t, `
apiVersion: cert-manager.io/v1
kind: Issuer
metadata: {name: pebble, namespace: default}
spec:
  acme:
    server: https://acme.fault-platform:14000/dir
    skipTLSVerify: true
    privateKeySecretRef: {name: pebble-account}
    solvers: [{http01: {ingress: {}}}]
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: cert-acme, namespace: default}
spec: {secretName: cert-acme, dnsNames: [nobody.fault.example.com], issuerRef: {name: pebble}}
`)
	reported(t, certificateCheck, "default", "cert-acme", "HTTP-01 for nobody.fault.example.com pending: ", 5*time.Minute)
}

// TestPlatformCannotStart gives each operator an image that does not exist.
func TestPlatformCannotStart(t *testing.T) {
	needTopology(t, topologyPlatform)
	ctx := context.Background()
	defer dump(t)
	for _, tc := range []struct{ check, ns, deployment string }{
		{"networking-cert-manager-cannot-start", "cert-manager", "cert-manager-webhook"},
		{"gitops-argocd-cannot-start", argoNS, "argocd-applicationset-controller"},
		{"backup-operator-cannot-start", "k8up", "k8up"},
		{"backup-operator-cannot-start", "velero", "velero"},
	} {
		t.Run(tc.deployment, func(t *testing.T) {
			changeCheck(t, tc.check, func(s *kur8iov1alpha1.CheckSpec) { s.For.Duration = 15 * time.Second })
			setImage := func(image string) (was string) {
				var d appsv1.Deployment
				if err := env.Client.Get(ctx, client.ObjectKey{Namespace: tc.ns, Name: tc.deployment}, &d); err != nil {
					t.Fatal(err)
				}
				base := d.DeepCopy()
				was, d.Spec.Template.Spec.Containers[0].Image = d.Spec.Template.Spec.Containers[0].Image, image
				if err := env.Client.Patch(ctx, &d, client.MergeFrom(base)); err != nil {
					t.Fatal(err)
				}
				return was
			}
			was := setImage("registry.invalid/not-there:1")
			t.Cleanup(func() {
				setImage(was)
				_, _ = run("kubectl", "--context", env.Context, "-n", tc.ns, "rollout", "status", "deployment/"+tc.deployment, "--timeout=5m")
			})
			reported(t, tc.check, tc.ns, tc.deployment+"-", "registry.invalid", 5*time.Minute)
		})
	}
}

// TestArgoCDControllerHung freezes the application controller, which has no
// liveness probe. Its pod is not ready, and Kuratio restarts it.
func TestArgoCDControllerHung(t *testing.T) {
	needTopology(t, topologyPlatform)
	ctx := context.Background()
	defer dump(t)
	quickCheck(t, argoReadyCheck)
	old := onlyPod(ctx, t, argoNS, argoController)
	freezeAll(t, old.Spec.NodeName, argoController)
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentIn(t, argoReadyCheck, argoNS, old.Name) },
		time.Now(), 8*time.Minute)
	if rem.Spec.RunbookRef != "gitops-restart-argocd-pod" {
		t.Fatalf("runbook %s ran", rem.Spec.RunbookRef)
	}
	newPod(ctx, t, old)
}

func application(name, project, repo, path, namespace string) string {
	return fmt.Sprintf(`
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: %s, namespace: argocd}
spec:
  project: %s
  source: {repoURL: "%s", path: %s, targetRevision: HEAD, helm: {values: "admin: hunter2"}}
  destination: {server: "https://kubernetes.default.svc", namespace: %s}
---`, name, project, repo, path, namespace)
}

// TestArgoCDControllerStuck runs the controller without workers that compare
// applications. It is Ready and does nothing. The setting is put back before
// Kuratio acts, so its restart is the repair.
func TestArgoCDControllerStuck(t *testing.T) {
	needTopology(t, topologyPlatform)
	ctx := context.Background()
	defer dump(t)
	reconciled := func() string {
		return field(ctx, "argoproj.io/v1alpha1", "Application", argoNS, "app-waits", "status", "reconciledAt")
	}
	apply(t, application("app-waits", "default", exampleRepo, exampleChart, "default"))
	eventually(t, "the application is compared", 5*time.Minute, func() (bool, string) { return reconciled() != "", reconciled() })

	workers := func(n any) {
		var cm corev1.ConfigMap
		if err := env.Client.Get(ctx, client.ObjectKey{Namespace: argoNS, Name: "argocd-cmd-params-cm"}, &cm); err != nil {
			t.Fatal(err)
		}
		patch := fmt.Sprintf(`{"data":{"controller.status.processors":%v}}`, n)
		if err := env.Client.Patch(ctx, &cm, client.RawPatch("application/merge-patch+json", []byte(patch))); err != nil {
			t.Fatal(err)
		}
	}
	workers(`"0"`)
	t.Cleanup(func() { workers("null") })
	first := onlyPod(ctx, t, argoNS, argoController)
	if err := env.Client.Delete(ctx, first); err != nil {
		t.Fatal(err)
	}
	newPod(ctx, t, first)
	workers("null")
	old, was := onlyPod(ctx, t, argoNS, argoController), reconciled()

	quicker(t, argoStuckCheck, "15m", "1m")
	time.Sleep(100 * time.Second)
	// Nothing waits for the controller yet, so this is not a fault.
	quiet(t, argoStuckCheck, argoNS, argoController)
	kubectl(t, "-n", argoNS, "annotate", "applications.argoproj.io", "app-waits", "argocd.argoproj.io/refresh=normal")
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentIn(t, argoStuckCheck, argoNS, old.Name) },
		time.Now(), 6*time.Minute)
	if rem.Spec.RunbookRef != "gitops-restart-argocd-controller" {
		t.Fatalf("runbook %s ran", rem.Spec.RunbookRef)
	}
	newPod(ctx, t, old)
	eventually(t, "the application is compared again", 3*time.Minute, func() (bool, string) { return reconciled() != was, reconciled() })
}

// TestArgoCDCannotSync: applications of an infrastructure namespace with a
// path and a project that do not exist, and one that works. Then most of
// them cannot be loaded, and one incident says so.
func TestArgoCDCannotSync(t *testing.T) {
	needTopology(t, topologyPlatform)
	ctx := context.Background()
	defer dump(t)
	quickCheck(t, argoAppCheck)
	quickCheck(t, argoLoadCheck)
	const infra = "kube-system"
	apply(t, application("app-works", "default", exampleRepo, exampleChart, infra)+
		application("app-works-too", "default", exampleRepo, exampleChart, "default")+
		application("app-elsewhere", "not-there", exampleRepo, exampleChart, "default")+
		application("app-no-project", "not-there", exampleRepo, exampleChart, infra)+
		application("app-no-path", "default", exampleRepo, "not-there", infra))
	reported(t, argoAppCheck, argoNS, "app-no-path", "not-there", 5*time.Minute)
	reported(t, argoAppCheck, argoNS, "app-no-project", "InvalidSpecError", 5*time.Minute)
	quiet(t, argoAppCheck, argoNS, "app-works")
	quiet(t, argoAppCheck, argoNS, "app-elsewhere")
	quiet(t, argoLoadCheck, argoNS, "")
	out, err := run("kubectl", "--context", env.Context, "get", "kuratioincidents.kur8io.nlforge.se", "-o", "yaml")
	if err != nil || strings.Contains(out, "hunter2") {
		t.Errorf("an incident holds a Helm value, or there is an error: %v", err)
	}

	var more string
	for i := range 6 {
		more += application(fmt.Sprintf("app-no-git-%d", i), "default", "https://git.invalid/repo", "x", infra)
	}
	apply(t, more)
	reported(t, argoLoadCheck, argoNS, "argocd-repo-server", "git.invalid", 5*time.Minute)
	if got := field(ctx, "argoproj.io/v1alpha1", "Application", argoNS, "app-works", "status", "sync", "status"); got != "OutOfSync" {
		t.Errorf("app-works is %q, so it did not test an application that works", got)
	}
}

// TestK8upBackups: a schedule that works, one with a wrong password for the
// repository, and one that has not run for too long.
func TestK8upBackups(t *testing.T) {
	needTopology(t, topologyPlatform)
	ctx := context.Background()
	defer dump(t)
	quickCheck(t, k8upFailCheck)
	quicker(t, k8upMissCheck, "36h", "4m")
	const ns = "default"
	for name, password := range map[string]string{"repo-good": "right", "repo-bad": "wrong"} {
		kubectl(t, "-n", ns, "create", "secret", "generic", name, "--from-literal=password="+password)
		t.Cleanup(func() { _ = env.Client.Delete(ctx, &corev1.Secret{Name: name, Namespace: ns}) })
	}
	kubectl(t, "-n", ns, "create", "secret", "generic", "s3", "--from-literal=user=fault", "--from-literal=key=fault-tests-only")
	t.Cleanup(func() { _ = env.Client.Delete(ctx, &corev1.Secret{Name: "s3", Namespace: ns}) })
	schedule := func(name, secret, job, cron string) string {
		return fmt.Sprintf(`
apiVersion: k8up.io/v1
kind: Schedule
metadata: {name: %s, namespace: default}
spec:
  backend:
    repoPasswordSecretRef: {name: %s, key: password}
    s3:
      endpoint: http://s3.fault-platform:7070
      bucket: k8up
      accessKeyIDSecretRef: {name: s3, key: user}
      secretAccessKeySecretRef: {name: s3, key: key}
  %s: {schedule: "%s", activeDeadlineSeconds: 60}
---`, name, secret, job, cron)
	}
	apply(t, `
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: k8up-data, namespace: default}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Mi}}}
---
apiVersion: v1
kind: Pod
metadata: {name: k8up-data, namespace: default}
spec:
  terminationGracePeriodSeconds: 0
  containers:
    - {name: c, image: "busybox:1.37", command: [sh, -c, "date > /data/f; sleep 1d"], volumeMounts: [{name: d, mountPath: /data}]}
  volumes: [{name: d, persistentVolumeClaim: {claimName: k8up-data}}]
---`+schedule("k8up-works", "repo-good", "backup", "* * * * *")+schedule("k8up-late", "repo-good", "backup", "0 3 1 1 0"))
	succeeded := func() (bool, string) {
		out := kubectl(t, "-n", ns, "get", "backups.k8up.io", "-o",
			`jsonpath={range .items[*]}{.metadata.name}{range .status.conditions[?(@.type=="Completed")]} {.reason}{end}{"\n"}{end}`)
		return strings.Contains(out, "Succeeded"), out
	}
	eventually(t, "a backup succeeded", 6*time.Minute, succeeded)
	apply(t, schedule("k8up-wrong-password", "repo-bad", "check", "* * * * *")+schedule("k8up-never-ran", "repo-good", "backup", "0 3 * * *"))
	reported(t, k8upFailCheck, ns, "k8up-wrong-password", "checks ", 8*time.Minute)
	reported(t, k8upMissCheck, ns, "k8up-never-ran", "none in the history", 8*time.Minute)
	for _, check := range []string{k8upFailCheck, k8upMissCheck} {
		quiet(t, check, ns, "k8up-works")
		// In one month only: nobody can say when it is late.
		quiet(t, check, ns, "k8up-late")
	}
}

// TestVeleroBackups: a schedule that works, a paused one, one that Velero
// refuses and one that did not run. Then the storage goes away.
func TestVeleroBackups(t *testing.T) {
	needTopology(t, topologyPlatform)
	defer dump(t)
	quickCheck(t, veleroFailCheck)
	quickCheck(t, veleroStoreCheck)
	quickCheck(t, veleroRepoCheck)
	quicker(t, veleroMissCheck, "36h", "4m")
	const ns = "velero"
	schedule := func(name, cron, paused string) string {
		return fmt.Sprintf(`
apiVersion: velero.io/v1
kind: Schedule
metadata: {name: %s, namespace: velero}
spec: {schedule: "%s", paused: %s, template: {includedNamespaces: [default], ttl: 10m, snapshotVolumes: false}}
---`, name, cron, paused)
	}
	apply(t, schedule("velero-works", "* * * * *", "false")+schedule("velero-never-ran", "0 3 * * *", "false")+
		schedule("velero-paused", "0 3 * * *", "true")+schedule("velero-refused", "nonsense", "false"))
	eventually(t, "a backup is complete", 5*time.Minute, func() (bool, string) {
		out := kubectl(t, "-n", ns, "get", "backups.velero.io", "-o", "jsonpath={.items[*].status.phase}")
		return strings.Contains(out, "Completed"), out
	})
	reported(t, veleroFailCheck, ns, "velero-refused", "invalid schedule", 4*time.Minute)
	reported(t, veleroMissCheck, ns, "velero-never-ran", "none in the history", 8*time.Minute)
	for _, check := range []string{veleroFailCheck, veleroMissCheck} {
		quiet(t, check, ns, "velero-works")
		quiet(t, check, ns, "velero-paused")
	}
	quiet(t, veleroStoreCheck, ns, "")

	scale := func(replicas string) {
		kubectl(t, "-n", platformNS, "scale", "deployment", "s3", "--replicas", replicas)
	}
	scale("0")
	t.Cleanup(func() { scale("1") })
	apply(t, `
apiVersion: velero.io/v1
kind: BackupRepository
metadata: {name: fault-repository, namespace: velero}
spec: {backupStorageLocation: default, volumeNamespace: default, repositoryType: kopia, resticIdentifier: "", maintenanceFrequency: 1h}
`)
	reported(t, veleroStoreCheck, ns, "default", "7070", 5*time.Minute)
	reported(t, veleroFailCheck, ns, "velero-works", "Fail", 6*time.Minute)
	reported(t, veleroRepoCheck, ns, "fault-repository", "default", 5*time.Minute)
}
