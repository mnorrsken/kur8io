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

package workloads

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	workloadsv1alpha1 "github.com/mnorrsken/kur8io/api/workloads/v1alpha1"
)

// These tests install the chart in a real API server, without its Deployment,
// and run the controllers with the rights of the chart's ServiceAccount.

const own = "kur8io-workloads"

var (
	adminCfg *rest.Config
	scheme   *runtime.Scheme
	admin    client.Client
)

func TestMain(m *testing.M) {
	os.Exit(func() int {
		env := &envtest.Environment{CRDDirectoryPaths: []string{
			filepath.Join("..", "..", "config", "crd", "workloads"), filepath.Join("testdata", "route-crd.yaml"),
			filepath.Join("testdata", "podmetrics-crd.yaml")},
			ErrorIfCRDPathMissing: true}
		if dirs, _ := filepath.Glob(filepath.Join("..", "..", "bin", "k8s", "*")); len(dirs) > 0 {
			env.BinaryAssetsDirectory = dirs[0]
		}
		var err error
		if adminCfg, err = env.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "starting the API server:", err)
			return 1
		}
		defer func() { _ = env.Stop() }()
		if scheme, err = Scheme(); err == nil {
			admin, err = client.New(adminCfg, client.Options{Scheme: scheme})
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "making the client:", err)
			return 1
		}
		return m.Run()
	}())
}

// chart renders the chart's objects.
func chart(t *testing.T, args ...string) []*unstructured.Unstructured {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	cmd := exec.Command(helm, append([]string{"template", own, filepath.Join("..", "..", "charts", "kur8io-workloads"),
		"--namespace", own}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, stderr.String())
	}
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
	var objs []*unstructured.Unstructured
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
			return objs
		} else if err != nil {
			t.Fatal(err)
		}
		if len(u.Object) > 0 {
			objs = append(objs, u)
		}
	}
}

// world is an installed chart, and the controllers.
type world struct {
	*testing.T
	ctx   context.Context
	clock *clocktesting.FakePassiveClock
	parts []part
}

// controllerConfig has the rights of the chart's ServiceAccount.
func controllerConfig() *rest.Config {
	cfg := rest.CopyConfig(adminCfg)
	cfg.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:" + own + ":" + own,
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + own, "system:authenticated"}}
	return cfg
}

func install(t *testing.T, args ...string) *world {
	t.Helper()
	w := &world{T: t, ctx: t.Context(), clock: clocktesting.NewFakePassiveClock(time.Now().Add(time.Second).Truncate(time.Second))}
	if err := client.IgnoreAlreadyExists(admin.Create(w.ctx, &corev1.Namespace{Name: own})); err != nil {
		t.Fatal(err)
	}
	for _, u := range chart(t, args...) {
		if u.GetKind() == deployment {
			continue
		}
		if m, err := admin.RESTMapper().RESTMapping(u.GroupVersionKind().GroupKind(), u.GroupVersionKind().Version); err != nil {
			t.Fatal(err)
		} else if m.Scope.Name() == meta.RESTScopeNameNamespace {
			u.SetNamespace(own)
		}
		w.create(u)
	}

	cfg := controllerConfig()
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mapper, err := apiutil.NewDynamicRESTMapper(cfg, hc)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme, HTTPClient: hc, Mapper: mapper})
	if err != nil {
		t.Fatal(err)
	}
	if w.parts, err = reconcilers(c, c, scheme, mapper, Options{Namespace: own, Clock: w.clock}); err != nil {
		t.Fatal(err)
	}
	return w
}

// create makes an object until the end of the test.
func (w *world) create(o client.Object) {
	w.Helper()
	if err := admin.Create(w.ctx, o); err != nil {
		w.Fatalf("creating %T %s/%s: %v", o, o.GetNamespace(), o.GetName(), err)
	}
	w.Cleanup(func() {
		ctx := context.Background()
		if err := admin.Get(ctx, client.ObjectKeyFromObject(o), o); err == nil && len(o.GetFinalizers()) > 0 {
			o.SetFinalizers(nil)
			_ = admin.Update(ctx, o)
		}
		if err := client.IgnoreNotFound(admin.Delete(ctx, o, client.GracePeriodSeconds(0))); err != nil {
			w.Errorf("deleting %s/%s: %v", o.GetNamespace(), o.GetName(), err)
		}
	})
}

// status creates an object and then sets its status, which the API server
// does not take when it is created.
func (w *world) status(o client.Object) {
	w.Helper()
	want := o.DeepCopyObject().(client.Object)
	w.create(o)
	want.SetResourceVersion(o.GetResourceVersion())
	want.SetUID(o.GetUID())
	want.SetCreationTimestamp(o.GetCreationTimestamp())
	if err := admin.Status().Update(w.ctx, want); err != nil {
		w.Fatalf("setting the status of %s/%s: %v", o.GetNamespace(), o.GetName(), err)
	}
}

// team makes a namespace, and a Policy with this mode that joins it.
func (w *world) team(name string, mode kur8iov1alpha1.Mode) *kur8iov1alpha1.KuratioPolicy {
	w.Helper()
	// Without a namespace controller a namespace never goes away.
	if err := client.IgnoreAlreadyExists(admin.Create(w.ctx, &corev1.Namespace{Name: name})); err != nil {
		w.Fatal(err)
	}
	w.Cleanup(func() {
		for _, o := range []client.Object{&kur8iov1alpha1.KuratioIncident{}, &kur8iov1alpha1.KuratioRemediation{}, &corev1.Event{}} {
			if err := admin.DeleteAllOf(context.Background(), o, client.InNamespace(name)); err != nil {
				w.Error(err)
			}
		}
	})
	if mode == "" {
		return nil
	}
	p := &kur8iov1alpha1.KuratioPolicy{Namespace: name, Name: workloadsv1alpha1.TeamPolicyName,
		Spec: kur8iov1alpha1.PolicySpec{DefaultMode: mode, SoakPeriod: &metav1.Duration{}}}
	w.create(p)
	return p
}

// run lets the controllers work for a while. Most of the time nothing changes,
// so of a long while they run at the start and in the last three minutes.
func (w *world) run(d time.Duration) {
	w.Helper()
	w.round()
	const last = 3 * time.Minute
	if d > last {
		w.clock.SetTime(w.clock.Now().Add(d - last))
		w.round()
		d = last
	}
	for ; d > 0; d -= time.Minute {
		w.clock.SetTime(w.clock.Now().Add(time.Minute))
		w.round()
	}
}

// round lets each controller see what the others wrote. The clock moves in
// between, as it always does: a step that looks for its pod in the instant it
// started takes one that is gone for a mistake.
func (w *world) round() {
	w.Helper()
	for range 3 {
		for _, p := range w.parts {
			w.reconcile(p)
		}
		w.clock.SetTime(w.clock.Now().Add(time.Second))
	}
}

func (w *world) reconcile(p part) {
	w.Helper()
	list := p.kind.DeepCopyObject().(client.ObjectList)
	if err := admin.List(w.ctx, list); err != nil {
		w.Fatal(err)
	}
	items, err := meta.ExtractList(list)
	if err != nil {
		w.Fatal(err)
	}
	for _, o := range items {
		if _, err := p.Reconcile(w.ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(o.(client.Object))}); err != nil {
			w.Fatalf("%s: %v", p.name, err)
		}
	}
}

// incidents of a check in a namespace with their fault present, by target.
func (w *world) incidents(namespace, check string) []string {
	w.Helper()
	var list kur8iov1alpha1.KuratioIncidentList
	if err := admin.List(w.ctx, &list, client.InNamespace(namespace)); err != nil {
		w.Fatal(err)
	}
	var out []string
	for _, i := range list.Items {
		if i.Status.FaultPresent && (check == "" || i.Spec.CheckRef == check) {
			if i.Spec.Target.Namespace != i.Namespace {
				w.Errorf("incident %s in %s is about namespace %s", i.Name, i.Namespace, i.Spec.Target.Namespace)
			}
			out = append(out, i.Spec.Target.Name)
		}
	}
	slices.Sort(out)
	return out
}

func (w *world) remediations(namespace string) []kur8iov1alpha1.KuratioRemediation {
	w.Helper()
	var list kur8iov1alpha1.KuratioRemediationList
	if err := admin.List(w.ctx, &list, client.InNamespace(namespace)); err != nil {
		w.Fatal(err)
	}
	return list.Items
}

func (w *world) exists(o client.Object) bool {
	w.Helper()
	err := admin.Get(w.ctx, client.ObjectKeyFromObject(o), o.DeepCopyObject().(client.Object))
	if client.IgnoreNotFound(err) != nil {
		w.Fatal(err)
	}
	return err == nil
}
