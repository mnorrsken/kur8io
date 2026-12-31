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

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// The rules about Kuratio itself (charts/kur8io/rules/kuratio). Those that
// need a plugin run with CloudNativePG, so their names begin with TestCNPG.

const (
	noAnswerCheck    = "kuratio-check-no-answer"
	agentAnswerCheck = "kuratio-agent-no-answer"
	pluginDownCheck  = "kuratio-plugin-down"
	pluginHungCheck  = "kuratio-plugin-hung"
	podFailingCheck  = "kuratio-pod-failing"
	podsMissingCheck = "kuratio-pods-missing"
	// walledNS comes before cnpgNamespace, so its database is the first one
	// that a message names.
	walledNS = "a-walled"
)

// quickAgentAnswer makes the rule about the agents' checks wait a minute.
func quickAgentAnswer(t *testing.T) {
	t.Helper()
	changeCheck(t, agentAnswerCheck, func(s *kur8iov1alpha1.CheckSpec) {
		s.FaultWhen = kur8iov1alpha1.CELExpression(strings.ReplaceAll(string(s.FaultWhen), "900", "60"))
		for i := range s.Evidence {
			s.Evidence[i].Expression = kur8iov1alpha1.CELExpression(strings.ReplaceAll(string(s.Evidence[i].Expression), "900", "60"))
		}
	})
	quickCheck(t, agentAnswerCheck)
}

// TestKuratioWorks: in a cluster that works every check has an answer, on
// every node, and Kuratio's pods are fine. It sees a built-in rule that cannot
// work.
func TestKuratioWorks(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	quicker(t, noAnswerCheck, "15m", "1m")
	quickAgentAnswer(t)
	quickCheck(t, podFailingCheck)
	quickCheck(t, podsMissingCheck)
	eventually(t, "all checks of the controller have an answer", 6*time.Minute, func() (bool, string) {
		var list kur8iov1alpha1.KuratioCheckList
		if err := env.Client.List(ctx, &list); err != nil {
			return false, err.Error()
		}
		answered, bad := 0, []string{}
		for _, c := range list.Items {
			cond := meta.FindStatusCondition(c.Status.Conditions, kur8iov1alpha1.ConditionAnswering)
			node := c.Spec.Source.Node != nil || c.Spec.Source.Plugin != nil
			switch {
			case cond != nil && cond.Status == "True":
				answered++
			case cond != nil:
				bad = append(bad, c.Name+": "+cond.Message)
			case !node:
				bad = append(bad, c.Name+": not run yet")
			}
		}
		return answered > 50 && len(bad) == 0, fmt.Sprintf("%d answered; %s", answered, strings.Join(bad, "; "))
	})
	time.Sleep(2 * time.Minute)
	var list kur8iov1alpha1.KuratioIncidentList
	if err := env.Client.List(ctx, &list); err != nil {
		t.Fatal(err)
	}
	for _, inc := range list.Items {
		if inc.Spec.Domain == "kuratio" && inc.Status.FaultPresent {
			t.Errorf("%s about %s, but all works: %v", inc.Spec.CheckRef, inc.Spec.Target.Name, inc.Status.Evidence)
		}
	}
}

// TestKuratioNoAnswer adds two checks whose expressions fail: one that the
// controller runs, one that the agents run, on each node.
func TestKuratioNoAnswer(t *testing.T) {
	needTopology(t, "basic")
	defer dump(t)
	quicker(t, noAnswerCheck, "15m", "1m")
	quickAgentAnswer(t)
	const inController, onNodes = "fault-no-answer", "fault-no-answer-node"
	apply(t, `
apiVersion: kur8io.nlforge.se/v1alpha1
kind: KuratioCheck
metadata: {name: `+inController+`}
spec:
  domain: fault-test
  interval: 15s
  source:
    type: Kubernetes
    kubernetes: {apiVersion: v1, kind: Namespace}
  faultWhen: object.metadata.nope == 'x'
---
apiVersion: kur8io.nlforge.se/v1alpha1
kind: KuratioCheck
metadata: {name: `+onNodes+`}
spec:
  domain: fault-test
  interval: 15s
  source:
    type: Node
    node: {probe: Memory}
  faultWhen: result.nope == 'x'
`)
	reported(t, noAnswerCheck, "", inController, "no such key: nope", 6*time.Minute)
	for _, node := range []string{env.ControlPlanes[0], env.Cluster + "-worker"} {
		reported(t, agentAnswerCheck, "", node, onNodes+": evaluating check (Node source) expression: no such key: nope", 6*time.Minute)
	}
	for _, name := range []string{inController, onNodes} {
		if err := env.Client.Delete(context.Background(), &kur8iov1alpha1.KuratioCheck{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	cleared(t, noAnswerCheck)
	cleared(t, agentAnswerCheck)
}

// TestKuratioPluginDown lists a plugin in the Policy that runs nowhere. Two
// checks need it; there is one incident.
func TestKuratioPluginDown(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	quickCheck(t, pluginDownCheck)
	changeCheck(t, pluginDownCheck, func(s *kur8iov1alpha1.CheckSpec) {
		a := s.Source.Kubernetes.Aggregate
		a.Where = kur8iov1alpha1.CELExpression(strings.ReplaceAll(string(a.Where), "'15m'", "'1m'"))
	})
	for _, scope := range []string{"Node", "Cluster"} {
		apply(t, `
apiVersion: kur8io.nlforge.se/v1alpha1
kind: KuratioCheck
metadata: {name: fault-plugin-`+strings.ToLower(scope)+`}
spec:
  domain: fault-test
  interval: 15s
  source:
    type: Plugin
    plugin: {plugin: nowhere, probe: Health, scope: `+scope+`}
  faultWhen: "!result.ok"
`)
	}
	setPlugins := func(change func([]kur8iov1alpha1.PluginPolicy) []kur8iov1alpha1.PluginPolicy) {
		t.Helper()
		var p kur8iov1alpha1.KuratioPolicy
		if err := env.Client.Get(ctx, client.ObjectKey{Name: kur8iov1alpha1.PolicyName}, &p); err != nil {
			t.Fatal(err)
		}
		base := p.DeepCopy()
		p.Spec.Plugins = change(p.Spec.Plugins)
		if err := env.Client.Patch(ctx, &p, client.MergeFrom(base)); err != nil {
			t.Fatal(err)
		}
	}
	remove := func() {
		setPlugins(func(l []kur8iov1alpha1.PluginPolicy) []kur8iov1alpha1.PluginPolicy {
			var out []kur8iov1alpha1.PluginPolicy
			for _, p := range l {
				if p.Name != "nowhere" {
					out = append(out, p)
				}
			}
			return out
		})
	}
	// A plugin that is not turned on is no fault.
	time.Sleep(90 * time.Second)
	if inc := incidentForTarget(ctx, pluginDownCheck, kur8iov1alpha1.PolicyName); inc != nil && inc.Status.FaultPresent {
		t.Fatalf("a plugin that is not in the Policy: %v", inc.Status.Evidence)
	}
	setPlugins(func(l []kur8iov1alpha1.PluginPolicy) []kur8iov1alpha1.PluginPolicy {
		return append(l, kur8iov1alpha1.PluginPolicy{Name: "nowhere"})
	})
	t.Cleanup(remove)
	reported(t, pluginDownCheck, "", kur8iov1alpha1.PolicyName, "nowhere", 6*time.Minute)
	eventually(t, "both checks in one incident", 5*time.Minute, func() (bool, string) {
		inc := incidentForTarget(ctx, pluginDownCheck, kur8iov1alpha1.PolicyName)
		names := evidence(inc, "checks-that-do-not-run")
		return names == "fault-plugin-cluster, fault-plugin-node", names
	})
	remove()
	cleared(t, pluginDownCheck)
}

// TestKuratioPods: a pod with Kuratio's label whose image is not there, one
// that crashes, and a DaemonSet whose pods cannot be made. They are only
// reported.
func TestKuratioPods(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	quickCheck(t, podFailingCheck)
	quickCheck(t, podsMissingCheck)
	apply(t, `
apiVersion: v1
kind: Pod
metadata: {name: fault-image, namespace: `+namespace+`, labels: {app.kubernetes.io/part-of: kuratio}}
spec:
  containers: [{name: x, image: none.invalid/x}]
---
apiVersion: v1
kind: Pod
metadata: {name: fault-crash, namespace: `+namespace+`, labels: {app.kubernetes.io/part-of: kuratio}}
spec:
  containers: [{name: x, image: "`+env.Image+`", imagePullPolicy: Never, command: [/manager, --no-such-flag]}]
---
apiVersion: v1
kind: Pod
metadata: {name: fault-elsewhere, namespace: default, labels: {app.kubernetes.io/part-of: kuratio}}
spec:
  containers: [{name: x, image: none.invalid/x}]
---
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: fault-missing, namespace: `+namespace+`, labels: {app.kubernetes.io/part-of: kuratio}}
spec:
  selector: {matchLabels: {fault: missing}}
  template:
    metadata: {labels: {fault: missing}}
    spec:
      serviceAccountName: none
      containers: [{name: x, image: none.invalid/x}]
`)
	reported(t, podFailingCheck, namespace, "fault-image", "ImagePull", 6*time.Minute)
	reported(t, podFailingCheck, namespace, "fault-crash", "exit 2", 6*time.Minute)
	reported(t, podsMissingCheck, namespace, "fault-missing", "0 of ", 6*time.Minute)
	quiet(t, podFailingCheck, "default", "fault-elsewhere")
	quiet(t, podsMissingCheck, namespace, "kur8io-agent")
	// A test before this one may have stopped a pod of Kuratio for a while.
	var list kur8iov1alpha1.KuratioIncidentList
	if err := env.Client.List(ctx, &list); err != nil {
		t.Fatal(err)
	}
	for _, inc := range list.Items {
		if inc.Spec.CheckRef == podFailingCheck && inc.Status.FaultPresent && strings.HasPrefix(inc.Spec.Target.Name, "kur8io-") {
			t.Errorf("%s works: %v", inc.Spec.Target.Name, inc.Status.Evidence)
		}
	}
}

// TestCNPGPluginHung freezes the plugin that the controller calls. Its pod
// stays Ready, since it has no probe. Kuratio restarts it.
func TestCNPGPluginHung(t *testing.T) {
	needTopology(t, topologyCNPG)
	ctx := context.Background()
	defer dump(t)
	quicker(t, pluginHungCheck, "30m", "1m")
	node := env.ControlPlanes[0]
	old := podOn(ctx, t, namespace, "app.kubernetes.io/component", "plugin-cnpg", node)
	freezeAll(t, node, "plugin-cnpg")
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentIn(t, pluginHungCheck, namespace, old.Name) },
		time.Now(), 12*time.Minute)
	if rem.Spec.RunbookRef != "kuratio-restart-plugin" || !replaced(ctx, old) {
		t.Fatalf("runbook %s ran; the old pod is gone: %t", rem.Spec.RunbookRef, replaced(ctx, old))
	}
	eventually(t, "the plugin answers again", 3*time.Minute, func() (bool, string) {
		var c kur8iov1alpha1.KuratioCheck
		if err := env.Client.Get(ctx, client.ObjectKey{Name: cnpgReplicaCheck}, &c); err != nil {
			return false, err.Error()
		}
		cond := meta.FindStatusCondition(c.Status.Conditions, kur8iov1alpha1.ConditionAnswering)
		return cond != nil && cond.Reason != "PluginDown", fmt.Sprint(cond)
	})
}

// TestCNPGNetworkPolicy keeps the plugin from the status page of a database
// that works, as a NetworkPolicy did that somebody made for the clients. The
// incident names the policy, and Kuratio does not touch it.
func TestCNPGNetworkPolicy(t *testing.T) {
	needTopology(t, topologyCNPG)
	ctx := context.Background()
	defer dumpCNPG(t)
	quicker(t, noAnswerCheck, "15m", "1m")
	quickCheck(t, cnpgReplicaCheck)
	ns := &corev1.Namespace{Name: walledNS}
	if err := env.Client.Create(ctx, ns); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(ctx, ns) })
	db := pgCluster("walled", 2, nil)
	db.SetNamespace(walledNS)
	if err := env.Client.Create(ctx, db); err != nil {
		t.Fatal(err)
	}
	eventually(t, "database ready", 10*time.Minute, func() (bool, string) {
		got := db.DeepCopy()
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(db), got); err != nil {
			return false, err.Error()
		}
		status, _ := got.Object["status"].(map[string]any)
		return status["readyInstances"] == int64(2), fmt.Sprint(status["phase"])
	})
	answers := func(want string) {
		t.Helper()
		eventually(t, "the replica check says "+want, 5*time.Minute, func() (bool, string) {
			var c kur8iov1alpha1.KuratioCheck
			if err := env.Client.Get(ctx, client.ObjectKey{Name: cnpgReplicaCheck}, &c); err != nil {
				return false, err.Error()
			}
			cond := meta.FindStatusCondition(c.Status.Conditions, kur8iov1alpha1.ConditionAnswering)
			// Another test's database may have no answer; this one is named first.
			about := cond != nil && cond.Status == "False" && strings.Contains(cond.Message, walledNS+"/")
			return about == (want != "") && (!about || strings.Contains(cond.Message, want)), fmt.Sprint(cond)
		})
	}
	answers("")
	const policy = "only-clients"
	apply(t, `
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: `+policy+`, namespace: `+walledNS+`}
spec:
  podSelector: {matchLabels: {cnpg.io/cluster: walled}}
  policyTypes: [Ingress]
  ingress:
    - from:
        - podSelector: {}
        - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: cnpg-system}}
`)
	answers("asking instance walled-")
	reported(t, noAnswerCheck, "", cnpgReplicaCheck, "limit who may connect to it: "+policy+"; none allows this node on port 8000", 6*time.Minute)
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: walledNS, Name: "walled"}, db); err != nil {
		t.Fatal(err)
	}
	var list kur8iov1alpha1.KuratioIncidentList
	if err := env.Client.List(ctx, &list); err != nil {
		t.Fatal(err)
	}
	for _, inc := range list.Items {
		// One from its start can be there, resolved.
		if inc.Spec.Domain == "database" && inc.Spec.Target.Namespace == walledNS && inc.Status.FaultPresent {
			t.Errorf("%s about a database that works: %v", inc.Spec.CheckRef, inc.Status.Evidence)
		}
	}
	np := &networkingv1.NetworkPolicy{Name: policy, Namespace: walledNS}
	if err := env.Client.Delete(ctx, np); err != nil {
		t.Fatal(err)
	}
	answers("")
	eventually(t, "the incident is over", 4*time.Minute, func() (bool, string) {
		inc := incidentForTarget(ctx, noAnswerCheck, cnpgReplicaCheck)
		return inc != nil && (!inc.Status.FaultPresent || !strings.Contains(fmt.Sprint(inc.Status.Evidence), policy)), fmt.Sprint(inc.Status.Evidence)
	})
}
