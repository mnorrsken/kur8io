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

// Package fault holds the fault-injection tests: each built-in rule has one
// that installs Kuratio on a real cluster, breaks the thing the rule is
// about, and checks that Kuratio detects it and repairs it (or, where the
// safety rules say so, does not touch it).
//
// Run them with `make test-fault`, which creates a fresh kind cluster, builds
// and loads the image, and runs this package. The tests expect that fresh
// cluster: cooldowns and old incidents from an earlier run would change the
// outcome. `make test-fault-ha` runs three control planes, `make
// test-fault-cilium` kind with Cilium, `make test-fault-cnpg` kind with the
// CloudNativePG operator, `make test-fault-networking` kind with MetalLB,
// Traefik and cert-manager,
// `make test-fault-k3s` the k3s lab
// VMs (with Flannel or Cilium, as the lab was installed), and `make
// test-fault-okd` the OKD lab VM (OVN-Kubernetes).
package fault

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/plugins/ceph"
	"github.com/mnorrsken/kur8io/internal/plugins/cnpg"
)

const (
	namespace = "kur8io-system"
	// topologyK3s is the lab VMs, reached over SSH.
	topologyK3s = "k3s"
	// topologyK3sHA is three k3s servers in Docker (test/fault/k3s-ha.sh).
	topologyK3sHA = "k3s-ha"
	// topologyOKD is the OKD lab VM, reached over SSH.
	topologyOKD = "okd"
	// cniOVN is OVN-Kubernetes, and its plugin.
	cniOVN       = "ovn"
	ovnNamespace = "openshift-ovn-kubernetes"
)

// env describes the cluster under test.
var env struct {
	// Cluster is the kind cluster name; nodes are its containers.
	Cluster string
	Context string
	Image   string
	// Topology is "basic" (one control plane, test/fault/kind.yaml), "ha"
	// (three, test/fault/kind-ha.yaml) or "cilium" (test/fault/kind-cilium.yaml
	// with Cilium instead of kindnet), "cnpg" (kind.yaml with the
	// CloudNativePG operator) or "networking" (kind.yaml with MetalLB, Traefik
	// and cert-manager) on kind, "k3s-ha" (three k3s servers in Docker), or
	// "k3s" or "okd": the lab VMs
	// of the ansible workspace's cluster/playbooks/k3s-lab.yml and
	// okd-lab.yml, reached over SSH. Each test needs one of them.
	Topology string
	// CNI is the cluster's CNI, found at setup: "cilium", "flannel" (k3s's
	// own), "ovn" (OKD) or "kindnet". Tests of one CNI skip the others.
	CNI string
	// Ceph is true with Rook-Ceph on the cluster, as on the k3s lab: then
	// the Ceph plugin is installed.
	Ceph bool
	// NodeIPs maps node names to addresses, for SSH on the lab VMs.
	NodeIPs map[string]string
	// ControlPlanes are the control-plane node names, in kind's order.
	ControlPlanes []string
	Client        client.Client
	// Config is the client's, for tests that call the API as someone else.
	Config *rest.Config
}

func TestMain(m *testing.M) {
	env.Cluster = getenv("KIND_CLUSTER", "kur8io-fault")
	env.Context = "kind-" + env.Cluster
	env.Image = getenv("IMG", "kur8io:fault")
	env.Topology = getenv("FAULT_TOPOLOGY", "basic")
	switch env.Topology {
	case topologyK3s:
		env.Context = "default"
	case topologyK3sHA:
		env.Context = env.Cluster
	case topologyOKD, topologyWorkloadsOKD:
		env.Context = "admin"
	}
	if err := setup(); err != nil {
		fmt.Fprintln(os.Stderr, "setup:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// setup installs the chart from the working tree with the test image, and a
// Policy that lets the node domain act.
func setup() error {
	if env.Topology == topologyK3s {
		if err := k3sKubeconfig(); err != nil {
			return err
		}
	}
	if env.Topology == topologyOKD || env.Topology == topologyWorkloadsOKD {
		// The ansible workspace saves the lab's kubeconfig there.
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		if err := os.Setenv("KUBECONFIG", getenv("OKD_LAB_KUBECONFIG", filepath.Join(home, ".kube", "okd-lab", "kubeconfig"))); err != nil {
			return err
		}
	}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(),
		&clientcmd.ConfigOverrides{CurrentContext: env.Context}).ClientConfig()
	if err != nil {
		return err
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		return err
	}
	if onWorkloads() {
		return setupWorkloads(cfg, root)
	}
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = kur8iov1alpha1.AddToScheme(s)
	env.Config = cfg
	env.Client, err = client.New(cfg, client.Options{Scheme: s})
	if err != nil {
		return err
	}

	if env.CNI, err = findCNI(context.Background()); err != nil {
		return err
	}
	if env.Ceph, err = findCeph(context.Background()); err != nil {
		return err
	}
	extra, err := extraEndpoints()
	if err != nil {
		return err
	}
	// One controller is enough on one control plane; HA runs the chart's
	// default of two, so a leader can fail over.
	replicas := "1"
	if len(env.ControlPlanes) > 1 {
		replicas = "2"
	}
	if err := install(root, extra, replicas); err != nil {
		return err
	}

	ctx := context.Background()
	pol := &kur8iov1alpha1.Policy{Name: kur8iov1alpha1.PolicyName}
	_, err = controllerutilCreateOrUpdate(ctx, pol, func() {
		pol.Spec.DefaultMode = kur8iov1alpha1.ModeObserve
		pol.Spec.Domains = []kur8iov1alpha1.DomainPolicy{
			{Name: "node", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "dns", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "cni", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "control-plane", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "etcd", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "kube-proxy", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "api-machinery", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "storage", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "database", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "capacity", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "networking", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "gitops", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "backup", Mode: kur8iov1alpha1.ModeEnforce},
			{Name: "kuratio", Mode: kur8iov1alpha1.ModeEnforce},
		}
		if env.Topology == topologyOKD {
			// Kuratio has no OKD adapter yet and sees faults in the control
			// plane that are none, such as a scheduler without a leader.
			pol.Spec.Domains = []kur8iov1alpha1.DomainPolicy{{Name: "cni", Mode: kur8iov1alpha1.ModeEnforce},
				{Name: "networking", Mode: kur8iov1alpha1.ModeEnforce}}
		}
		// The suite tests the rules, not the soak or the hourly cap: it
		// starts more remediations in an hour than the default allows.
		pol.Spec.SoakPeriod = &metav1.Duration{}
		// Nor the settling after a node is Ready again: a kubelet test makes
		// its node NotReady, and the next test on that node would see
		// nothing for 5 minutes. TestNodeMaintenance tests the cordon.
		pol.Spec.SettlePeriod = &metav1.Duration{}
		pol.Spec.RateLimits.MaxActionsPerHour = 100
		pol.Spec.Plugins = nil
		if plugin := cniPlugin(); plugin != "" {
			pol.Spec.Plugins = []kur8iov1alpha1.PluginPolicy{{Name: kur8iov1alpha1.PluginName(plugin)}}
		}
		if env.Ceph {
			pol.Spec.Plugins = append(pol.Spec.Plugins, kur8iov1alpha1.PluginPolicy{Name: ceph.Name,
				Actions: []kur8iov1alpha1.PluginCall{ceph.ActionRestartDaemon}})
		}
		if env.Topology == topologyCNPG {
			pol.Spec.Plugins = append(pol.Spec.Plugins, kur8iov1alpha1.PluginPolicy{Name: cnpg.Name,
				Actions: []kur8iov1alpha1.PluginCall{cnpg.ActionRestartReplica, cnpg.ActionRecreateReplica}})
			// The other reasons to make a replica again wait for approval.
			pol.Spec.AutoApprove = []string{fmt.Sprintf(cnpgRecreate, cnpg.ClassDamaged)}
		}
	})
	return err
}

// findCNI tells the cluster's CNI by its DaemonSet in kube-system; k3s runs
// Flannel inside k3s, with no DaemonSet. OVN-Kubernetes on OKD has a
// namespace of its own.
func findCNI(ctx context.Context) (string, error) {
	if env.Topology == topologyOKD {
		var d appsv1.DaemonSet
		if err := env.Client.Get(ctx, client.ObjectKey{Namespace: ovnNamespace, Name: "ovnkube-node"}, &d); err != nil {
			return "", fmt.Errorf("looking for OVN-Kubernetes: %w", err)
		}
		return cniOVN, nil
	}
	var ds appsv1.DaemonSetList
	if err := env.Client.List(ctx, &ds, client.InNamespace(metav1.NamespaceSystem)); err != nil {
		return "", fmt.Errorf("listing DaemonSets: %w", err)
	}
	for _, d := range ds.Items {
		switch d.Name {
		case "cilium", "kindnet":
			return d.Name, nil
		}
	}
	if onK3s() {
		return "flannel", nil
	}
	return "", errors.New("no known CNI: neither Cilium, kindnet nor k3s's Flannel")
}

// findCeph reports whether Rook runs a Ceph cluster in its usual namespace.
func findCeph(ctx context.Context) (bool, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(schema.GroupVersionKind{Group: "ceph.rook.io", Version: "v1", Kind: "CephClusterList"})
	err := env.Client.List(ctx, list, client.InNamespace(ceph.DefaultNamespace))
	if meta.IsNoMatchError(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("listing CephClusters: %w", err)
	}
	return len(list.Items) > 0, nil
}

// onK3s says whether the nodes run k3s.
func onK3s() bool { return env.Topology == topologyK3s || env.Topology == topologyK3sHA }

// cniPlugin is the Kuratio plugin for the cluster's CNI, or "".
func cniPlugin() string {
	switch env.CNI {
	case "cilium", "flannel", cniOVN:
		return env.CNI
	}
	return ""
}

// needCNI skips a test written for another CNI.
func needCNI(t *testing.T, cni string) {
	t.Helper()
	if env.CNI != cni {
		t.Skipf("needs %s; this cluster runs %s", cni, env.CNI)
	}
}

// k3sKubeconfig reads the lab server's kubeconfig over SSH, points it at the
// server's address and makes it the one kubectl, helm and the client use.
func k3sKubeconfig() error {
	server := getenv("K3S_LAB_SERVER", "10.14.20.20")
	out, err := sshRun(server, "cat", "/etc/rancher/k3s/k3s.yaml")
	if err != nil {
		return fmt.Errorf("reading the kubeconfig from %s: %w: %s", server, err, out)
	}
	f, err := os.CreateTemp("", "kur8io-fault-k3s-*.yaml")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(strings.ReplaceAll(out, "https://127.0.0.1:6443", "https://"+server+":6443")); err != nil {
		return err
	}
	return os.Setenv("KUBECONFIG", f.Name())
}

// extraEndpoints lists the API servers the agents may use besides the local
// one, and records the control planes (and on the lab VMs the node
// addresses).
func extraEndpoints() ([]string, error) {
	if env.Topology == topologyK3s || env.Topology == topologyOKD {
		var nodes corev1.NodeList
		if err := env.Client.List(context.Background(), &nodes); err != nil {
			return nil, err
		}
		env.NodeIPs = map[string]string{}
		for _, n := range nodes.Items {
			for _, a := range n.Status.Addresses {
				if a.Type == corev1.NodeInternalIP {
					env.NodeIPs[n.Name] = a.Address
				}
			}
			if _, ok := n.Labels["node-role.kubernetes.io/control-plane"]; ok {
				env.ControlPlanes = append(env.ControlPlanes, n.Name)
			}
		}
		if env.Topology == topologyOKD {
			// One node, which has an API server.
			return nil, nil
		}
		// Agents on k3s agent nodes reach the API through k3s-agent's own
		// load balancer on 6444, which stops with the unit; the server's
		// address is the way around it.
		return []string{getenv("K3S_LAB_SERVER", "10.14.20.20") + ":6443"}, nil
	}
	if env.Topology == topologyK3sHA {
		// Every node has an API server; the others are the way around its
		// own.
		var nodes corev1.NodeList
		if err := env.Client.List(context.Background(), &nodes); err != nil {
			return nil, err
		}
		var extra []string
		for _, n := range nodes.Items {
			env.ControlPlanes = append(env.ControlPlanes, n.Name)
			for _, a := range n.Status.Addresses {
				if a.Type == corev1.NodeInternalIP {
					extra = append(extra, a.Address+":6443")
				}
			}
		}
		slices.Sort(env.ControlPlanes)
		slices.Sort(extra)
		return extra, nil
	}
	// kind workers have no local API server: give the agents the control
	// planes' addresses on the kind network.
	nodes, err := run("kind", "get", "nodes", "--name", env.Cluster)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, nodes)
	}
	var extra []string
	for n := range strings.FieldsSeq(nodes) {
		if !strings.Contains(n, "-control-plane") {
			continue
		}
		ip, err := run("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", n)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", err, ip)
		}
		env.ControlPlanes = append(env.ControlPlanes, n)
		extra = append(extra, strings.TrimSpace(ip)+":6443")
	}
	slices.Sort(env.ControlPlanes)
	slices.Sort(extra)
	return extra, nil
}

// install applies the CRDs and installs the chart from the working tree with
// the test image.
func install(root string, extra []string, replicas string) error {
	repo, tag, _ := strings.Cut(env.Image, ":")
	if out, err := run("sh", "-c", fmt.Sprintf(
		"kubectl --context %s create namespace %s --dry-run=client -o yaml | kubectl --context %s apply -f - && "+
			"kubectl --context %s label namespace %s pod-security.kubernetes.io/enforce=privileged --overwrite",
		env.Context, namespace, env.Context, env.Context, namespace)); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	if out, err := run("kubectl", "--context", env.Context, "apply", "--server-side", "--force-conflicts",
		"-f", filepath.Join(root, "charts", "kur8io", "crds")); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	if env.Topology == topologyOKD {
		if err := allowPrivileged("kur8io", "kur8io-agent", "kur8io-plugin-ovn"); err != nil {
			return err
		}
	}
	args := []string{"--kube-context", env.Context, "upgrade", "--install", "kur8io",
		filepath.Join(root, "charts", "kur8io"), "-n", namespace, "--wait", "--timeout", "5m"}
	values := []string{"image.repository=" + repo, "image.tag=" + tag, "image.pullPolicy=Never",
		"replicaCount=" + replicas, "manager.logLevel=debug"}
	if len(extra) > 0 {
		values = append(values, "apiServer.extraEndpoints={"+strings.Join(extra, ",")+"}")
	}
	if plugin := cniPlugin(); plugin != "" {
		values = append(values, "plugins."+plugin+".enabled=true")
	}
	if env.Ceph {
		values = append(values, "plugins.ceph.enabled=true")
	}
	if env.Topology == topologyCNPG {
		values = append(values, "plugins.cnpg.enabled=true")
	}
	if env.CNI == "kindnet" {
		// kindnet keeps its host-local allocations in /run/cni-ipam-state.
		values = append(values, "agent.ipamDataDirs={/var/lib/cni/networks,/run/cni-ipam-state}")
	}
	if env.Topology == topologyK3s {
		// Mounts k3s's own CNI folder too. The watchdog only on the lab VMs,
		// never on kind, with a short timeout for TestK3sWatchdog.
		values = append(values, "agent.distribution=k3s", "agent.watchdog.enabled=true", "agent.watchdog.timeout=1m")
	}
	if env.Topology == topologyK3sHA {
		values = append(values, "agent.distribution=k3s")
	}
	for _, v := range values {
		args = append(args, "--set", v)
	}
	if out, err := run("helm", args...); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

// allowPrivileged lets the ServiceAccounts use OpenShift's privileged
// SecurityContextConstraints: host network and host folders. It is what
// docs/cni/ovn-kubernetes.md tells the user to do; the chart does not.
func allowPrivileged(serviceAccounts ...string) error {
	rb := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "kur8io-privileged-scc"}}
	_, err := controllerutilCreateOrUpdate(context.Background(), rb, func() {
		rb.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "system:openshift:scc:privileged"}
		rb.Subjects = nil
		for _, sa := range serviceAccounts {
			rb.Subjects = append(rb.Subjects, rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Namespace: namespace, Name: sa})
		}
	})
	if err != nil {
		return fmt.Errorf("allowing the privileged SCC: %w", err)
	}
	return nil
}

func controllerutilCreateOrUpdate(ctx context.Context, obj client.Object, mut func()) (bool, error) {
	err := env.Client.Get(ctx, client.ObjectKeyFromObject(obj), obj)
	mut()
	if err == nil {
		return false, env.Client.Update(ctx, obj)
	}
	return true, env.Client.Create(ctx, obj)
}

// run runs a command and returns its combined output.
func run(name string, args ...string) (string, error) {
	var out bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// onNode runs a command as root on a node: docker exec on kind, SSH on the
// lab VMs.
func onNode(node string, args ...string) (string, error) {
	if env.Topology == topologyK3s || env.Topology == topologyOKD {
		ip, ok := env.NodeIPs[node]
		if !ok {
			return "", fmt.Errorf("no address for node %s", node)
		}
		return sshRun(ip, args...)
	}
	return run("docker", append([]string{"exec", node}, args...)...)
}

// sshRun runs a command with sudo on a lab VM.
func sshRun(host string, args ...string) (string, error) {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	user := getenv("K3S_LAB_USER", "ubuntu")
	if env.Topology == topologyOKD {
		user = getenv("OKD_LAB_USER", "core")
	}
	return run("ssh", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new", "-o", "ConnectTimeout=10",
		user+"@"+host, "sudo "+strings.Join(quoted, " "))
}

// nodeExec runs a command on a node and fails the test if it fails.
func nodeExec(t *testing.T, node string, args ...string) string {
	t.Helper()
	out, err := onNode(node, args...)
	if err != nil {
		t.Fatalf("on %s: %v: %s", node, err, out)
	}
	return strings.TrimSpace(out)
}

// needTopology skips a test that needs another cluster layout.
func needTopology(t *testing.T, topology string) {
	t.Helper()
	if env.Topology != topology {
		t.Skipf("needs the %s topology; this run is %s", topology, env.Topology)
	}
}

// eventually polls cond until it returns true or the timeout passes.
func eventually(t *testing.T, what string, timeout time.Duration, cond func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	last := ""
	for time.Now().Before(deadline) {
		ok, msg := cond()
		if ok {
			t.Logf("%s: %s", what, msg)
			return
		}
		last = msg
		time.Sleep(3 * time.Second)
	}
	t.Fatalf("%s: not within %s; last: %s", what, timeout, last)
}

// incidentFor returns the incident of a check on a node, if there is one.
func incidentFor(ctx context.Context, check, node string) *kur8iov1alpha1.Incident {
	var list kur8iov1alpha1.IncidentList
	if err := env.Client.List(ctx, &list); err != nil {
		return nil
	}
	for i := range list.Items {
		if list.Items[i].Spec.CheckRef == check && list.Items[i].Spec.NodeName == node {
			return &list.Items[i]
		}
	}
	return nil
}

// nodeReady reports the node's Ready condition.
func nodeReady(ctx context.Context, name string) bool {
	var n corev1.Node
	if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, &n); err != nil {
		return false
	}
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// dump logs the Kuratio pods' logs when a test failed.
func dump(t *testing.T) {
	t.Helper()
	if !t.Failed() {
		return
	}
	for _, sel := range []string{"app.kubernetes.io/component=agent", "app.kubernetes.io/name=kur8io"} {
		out, _ := run("kubectl", "--context", env.Context, "-n", namespace, "logs", "-l", sel, "--tail=60", "--prefix")
		t.Logf("logs %s:\n%s", sel, out)
	}
	out, _ := run("kubectl", "--context", env.Context, "get",
		"incidents.kur8io.nlforge.se,remediations.kur8io.nlforge.se", "-o", "yaml")
	t.Logf("objects:\n%s", out)
	// The agents' journals: what each one found, which its log does not say.
	var nodes corev1.NodeList
	if err := env.Client.List(context.Background(), &nodes); err == nil {
		for _, n := range nodes.Items {
			out, _ := onNode(n.Name, "sh", "-c", "grep -v '\"synced\"' /var/lib/kur8io/journal.jsonl | tail -n 20")
			t.Logf("journal %s:\n%s", n.Name, out)
		}
	}
}

// shortCooldown sets a runbook's cooldown to a minute for one test and puts
// it back afterwards. Tests that run the same runbook on the same node one
// after another need it; the cooldown itself is covered by envtest.
func shortCooldown(t *testing.T, name string) {
	t.Helper()
	ctx := context.Background()
	var rb kur8iov1alpha1.Runbook
	if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, &rb); err != nil {
		t.Fatal(err)
	}
	was := rb.Spec.Cooldown
	rb.Spec.Cooldown = metav1.Duration{Duration: time.Minute}
	if err := env.Client.Update(ctx, &rb); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, &rb); err == nil {
			rb.Spec.Cooldown = was
			_ = env.Client.Update(ctx, &rb)
		}
	})
}
