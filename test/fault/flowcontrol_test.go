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
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	flowcontrolv1 "k8s.io/api/flowcontrol/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// TestAPIServerThrottling gives one ServiceAccount a priority level with
// the fewest seats, no borrowing and no queue, and sends a burst of requests as it: the API
// server rejects most with 429, and the throttling rule sees it on the
// control plane. Detect only: the incident is Undiagnosed.
func TestAPIServerThrottling(t *testing.T) {
	if env.Topology != "basic" && env.Topology != topologyK3s {
		t.Skip("needs the basic kind topology or the k3s lab: one API server")
	}
	ctx := context.Background()
	defer dump(t)
	const name = "kur8io-fault-burst"
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: name}}
	plc := &flowcontrolv1.PriorityLevelConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: flowcontrolv1.PriorityLevelConfigurationSpec{
			Type: flowcontrolv1.PriorityLevelEnablementLimited,
			Limited: &flowcontrolv1.LimitedPriorityLevelConfiguration{
				NominalConcurrencyShares: new(int32(1)),
				LendablePercent:          new(int32(0)),
				// No seats borrowed from idle levels: k3s gives even one
				// share 3 seats, and borrowing took it to 7.
				BorrowingLimitPercent: new(int32(0)),
				LimitResponse:         flowcontrolv1.LimitResponse{Type: flowcontrolv1.LimitResponseTypeReject},
			},
		},
	}
	fs := &flowcontrolv1.FlowSchema{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: flowcontrolv1.FlowSchemaSpec{
			PriorityLevelConfiguration: flowcontrolv1.PriorityLevelConfigurationReference{Name: name},
			MatchingPrecedence:         100,
			Rules: []flowcontrolv1.PolicyRulesWithSubjects{{
				Subjects: []flowcontrolv1.Subject{{Kind: flowcontrolv1.SubjectKindServiceAccount,
					ServiceAccount: &flowcontrolv1.ServiceAccountSubject{Namespace: name, Name: name}}},
				NonResourceRules: []flowcontrolv1.NonResourcePolicyRule{{Verbs: []string{"get"}, NonResourceURLs: []string{"/version"}}},
			}},
		},
	}
	for _, o := range []client.Object{ns, sa, plc, fs} {
		if err := env.Client.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.Client.Delete(ctx, o) })
	}
	cs, err := kubernetes.NewForConfig(env.Config)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := cs.CoreV1().ServiceAccounts(name).CreateToken(ctx, name,
		&authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: new(int64(3600))}},
		metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := rest.AnonymousClientConfig(env.Config)
	cfg.BearerToken = tok.Status.Token
	cfg.QPS, cfg.Burst = -1, 0 // no client-side limit
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	url := cfg.Host + "/version"

	// The burst runs until the incident is Undiagnosed.
	burst, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	var sent, rejected atomic.Int64
	for range 50 {
		wg.Go(func() {
			for burst.Err() == nil {
				req, _ := http.NewRequestWithContext(burst, http.MethodGet, url, nil)
				resp, err := hc.Do(req)
				if err != nil {
					continue
				}
				_ = resp.Body.Close()
				sent.Add(1)
				if resp.StatusCode == http.StatusTooManyRequests {
					rejected.Add(1)
				}
			}
		})
	}
	stop := func() { cancel(); wg.Wait() }
	defer stop()
	started := time.Now()
	cp := env.ControlPlanes[0]
	find := func() *kur8iov1alpha1.KuratioIncident {
		return incidentFor(ctx, "control-plane-apiserver-throttling", cp)
	}
	inc := waitUndiagnosed(t, find, started, 10*time.Minute)
	stop()
	t.Logf("sent %d, rejected %d", sent.Load(), rejected.Load())
	if got := evidence(inc, "busiest-level"); got != name {
		t.Fatalf("busiest level %q; want %s", got, name)
	}
	waitCleared(t, find, 5*time.Minute)
}
