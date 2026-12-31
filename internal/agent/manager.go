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
*/package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/fence"
	"github.com/mnorrsken/kur8io/internal/agent/journal"
	"github.com/mnorrsken/kur8io/internal/agent/mesh"
	"github.com/mnorrsken/kur8io/internal/agent/store"
	"github.com/mnorrsken/kur8io/internal/apiserver"
	"github.com/mnorrsken/kur8io/internal/incident"
)

// Backoff between manager starts while the API server is unreachable.
const (
	minRetry = 5 * time.Second
	maxRetry = 2 * time.Minute
)

// Agent wires the pieces together.
type Agent struct {
	NodeName string
	Scheme   *runtime.Scheme
	Config   *rest.Config
	Store    *store.Store
	Journal  *journal.Journal
	Runner   *Runner
	Executor *Executor
	// Dialer, if the agent dials the API servers itself, learns their
	// endpoints from the kubernetes EndpointSlice.
	Dialer *apiserver.Dialer
	// Mesh tests the network to the other nodes; nil turns that off.
	Mesh *mesh.Mesh
	// Fence gets the nodes too; nil when fencing is off.
	Fence *fence.Fence
	// Services finds Services for the connection tracking entries; nil
	// turns that off.
	Services *ServiceLookup
}

// RunAPI runs a controller-runtime manager for the API side: it keeps the
// store up to date and runs the executor. If the manager cannot start or
// stops, the runner loses its client and a new manager is started after a
// backoff. The runner keeps probing all along.
func (a *Agent) RunAPI(ctx context.Context) error {
	log := logf.FromContext(ctx)
	wait := minRetry
	for {
		mgr, err := a.newManager()
		if err == nil {
			err = mgr.Start(ctx)
		}
		a.Runner.SetClient(nil)
		if a.Services != nil {
			a.Services.SetReader(nil)
		}
		if ctx.Err() != nil {
			return nil
		}
		log.Error(err, "API side stopped; retrying", "after", wait)
		_ = a.Journal.Append(journal.Entry{Kind: journal.KindAPIDown, Error: fmt.Sprint(err)})
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		wait = min(wait*2, maxRetry)
	}
}

func (a *Agent) newManager() (manager.Manager, error) {
	mine := labels.SelectorFromSet(labels.Set{incident.LabelNode: a.NodeName})
	mgr, err := ctrl.NewManager(a.Config, ctrl.Options{
		Scheme:                 a.Scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		// Give up on a cache that cannot sync, so RunAPI can start over.
		Controller: ctrlConfig(),
		Cache: cache.Options{ByObject: map[client.Object]cache.ByObject{
			&kur8iov1alpha1.KuratioRemediation{}: {Field: fields.OneTermEqualSelector("spec.nodeName", a.NodeName)},
			&kur8iov1alpha1.KuratioIncident{}:    {Label: mine},
			&corev1.Node{}:                       a.nodeCache(),
			&discoveryv1.EndpointSlice{}: {
				Namespaces: map[string]cache.Config{metav1.NamespaceDefault: {}},
				Label:      labels.SelectorFromSet(labels.Set{discoveryv1.LabelServiceName: "kubernetes"}),
			},
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("creating manager: %w", err)
	}
	a.Executor.Client = mgr.GetClient()
	a.Executor.Recorder = mgr.GetEventRecorder("kur8io-agent")
	if err := a.Executor.SetupWithManager(mgr); err != nil {
		return nil, err
	}

	// Checks, the node and the API endpoints go into the store on every
	// change.
	all := handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{}}
	})
	err = ctrl.NewControllerManagedBy(mgr).
		Named("agent-sync").
		For(&kur8iov1alpha1.KuratioCheck{}).
		Watches(&corev1.Node{}, all, builder.WithPredicates(a.nodeChanges())).
		Watches(&discoveryv1.EndpointSlice{}, all).
		Watches(&kur8iov1alpha1.KuratioRunbook{}, all).
		Watches(&kur8iov1alpha1.KuratioPolicy{}, all).
		Complete(reconcile.Func(func(ctx context.Context, _ reconcile.Request) (reconcile.Result, error) {
			return reconcile.Result{}, a.sync(ctx, mgr.GetClient())
		}))
	if err != nil {
		return nil, err
	}

	err = mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		return a.reportPlugins(ctx, mgr.GetClient())
	}))
	if err != nil {
		return nil, err
	}

	err = mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		(&reporter{node: a.NodeName, runner: a.Runner, client: mgr.GetClient(), reader: mgr.GetAPIReader()}).run(ctx)
		return nil
	}))
	if err != nil {
		return nil, err
	}

	// After the caches have synced, the runner may write to the API.
	err = mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		if a.Services != nil {
			a.Services.SetReader(mgr.GetAPIReader())
		}
		a.Runner.SetClient(mgr.GetClient())
		<-ctx.Done()
		return nil
	}))
	return mgr, err
}

func (a *Agent) sync(ctx context.Context, c client.Client) error {
	var checks kur8iov1alpha1.KuratioCheckList
	if err := c.List(ctx, &checks); err != nil {
		return err
	}
	var errs []error
	if err := a.Store.SetChecks(checks.Items); err != nil {
		errs = append(errs, err)
	}
	var rbs kur8iov1alpha1.KuratioRunbookList
	if err := c.List(ctx, &rbs); err != nil {
		errs = append(errs, err)
	} else if err := a.Store.SetRunbooks(rbs.Items); err != nil {
		errs = append(errs, err)
	}
	var pol kur8iov1alpha1.KuratioPolicy
	switch err := c.Get(ctx, client.ObjectKey{Name: kur8iov1alpha1.PolicyName}, &pol); {
	case err == nil:
		errs = append(errs, a.Store.SetPolicy(&pol))
	case apierrors.IsNotFound(err):
		errs = append(errs, a.Store.SetPolicy(nil))
	default:
		errs = append(errs, err)
	}
	var node corev1.Node
	if err := c.Get(ctx, client.ObjectKey{Name: a.NodeName}, &node); err == nil {
		if err := a.Store.SetNode(&node); err != nil {
			errs = append(errs, err)
		}
	}
	if a.Mesh != nil {
		var nodes corev1.NodeList
		if err := c.List(ctx, &nodes); err != nil {
			errs = append(errs, err)
		} else {
			self, peers, known := MeshNodes(a.NodeName, nodes.Items)
			a.Mesh.SetNodes(self, peers, known)
			if a.Fence != nil {
				a.Fence.SetNodes(self, peers, known)
			}
		}
	}
	var eps discoveryv1.EndpointSliceList
	if err := c.List(ctx, &eps, client.InNamespace(metav1.NamespaceDefault),
		client.MatchingLabels{discoveryv1.LabelServiceName: "kubernetes"}); err == nil {
		learned := APIEndpoints(eps.Items)
		if err := a.Store.SetAPIEndpoints(learned); err != nil {
			errs = append(errs, err)
		}
		if a.Dialer != nil && len(learned) > 0 {
			a.Dialer.SetLearned(learned)
		}
	}
	return errors.Join(errs...)
}

// APIEndpoints returns host:port of every ready API server in the
// kubernetes Service's EndpointSlices, on the port named https.
func APIEndpoints(slices []discoveryv1.EndpointSlice) []string {
	var out []string
	for _, s := range slices {
		var port int32
		for _, p := range s.Ports {
			if p.Port != nil && (port == 0 || (p.Name != nil && *p.Name == "https")) {
				port = *p.Port
			}
		}
		if port == 0 {
			continue
		}
		for _, e := range s.Endpoints {
			if e.Conditions.Ready != nil && !*e.Conditions.Ready {
				continue
			}
			for _, addr := range e.Addresses {
				out = append(out, net.JoinHostPort(addr, strconv.Itoa(int(port))))
			}
		}
	}
	return out
}

// HealthHandler serves /healthz and /readyz from the runner's heartbeat, so
// the agent stays live while the API server is down.
func (a *Agent) HealthHandler() http.Handler {
	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, _ *http.Request) {
		if time.Since(a.Runner.Heartbeat()) > 30*time.Second {
			http.Error(w, "the probe loop is stuck", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}
	mux.HandleFunc("/healthz", ok)
	mux.HandleFunc("/readyz", ok)
	return mux
}

func ctrlConfig() config.Controller {
	return config.Controller{CacheSyncTimeout: time.Minute}
}
