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

package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/clock"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// nodeResultsInterval is how often the reports of the nodes are read.
const nodeResultsInterval = time.Minute

// NodeResults sets status.lastResult of the checks that the node agents run,
// from their NodeCheckReports. It writes a check only when its result over
// all nodes changed: every agent watches all checks. It is for humans only,
// like the reports.
//
// It lists the reports instead of watching them, so that the controller
// starts when an upgrade forgot the CRD.
type NodeResults struct {
	Client    client.Client
	APIReader client.Reader
	Clock     clock.PassiveClock

	lastErr string
}

// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kurationodecheckreports,verbs=get;list
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiochecks,verbs=get;list;watch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiochecks/status,verbs=get;update;patch

// Start runs in the leader until ctx ends.
func (r *NodeResults) Start(ctx context.Context) error {
	log := logf.FromContext(ctx).WithName("node-results")
	t := time.NewTicker(nodeResultsInterval)
	defer t.Stop()
	for {
		err := r.pass(ctx)
		switch {
		case ctx.Err() != nil:
			return nil
		case err == nil:
			r.lastErr = ""
		case err.Error() != r.lastErr:
			r.lastErr = err.Error()
			log.Error(err, "Reading the results of the checks on the nodes")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (r *NodeResults) pass(ctx context.Context) error {
	var reports kur8iov1alpha1.KuratioNodeCheckReportList
	// The API server answers this from its cache, without asking etcd.
	if err := r.APIReader.List(ctx, &reports, &client.ListOptions{Raw: &metav1.ListOptions{ResourceVersion: "0"}}); err != nil {
		if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
			return errors.New("the NodeCheckReport CRD is not installed: apply the CRDs of this version")
		}
		return fmt.Errorf("listing node check reports: %w", err)
	}
	results := overallResults(reports.Items, r.Clock.Now())
	var checks kur8iov1alpha1.KuratioCheckList
	if err := r.Client.List(ctx, &checks); err != nil {
		return fmt.Errorf("listing checks: %w", err)
	}
	var errs []error
	for i := range checks.Items {
		chk := &checks.Items[i]
		if !runByAgents(&chk.Spec.Source) || chk.Status.LastResult == results[chk.Name] {
			continue
		}
		base := chk.DeepCopy()
		chk.Status.LastResult = results[chk.Name]
		if err := r.Client.Status().Patch(ctx, chk, client.MergeFrom(base)); client.IgnoreNotFound(err) != nil {
			errs = append(errs, fmt.Errorf("check %s: %w", chk.Name, err))
		}
	}
	return errors.Join(errs...)
}

// overallResults is the result of each check over all nodes: Fault if one
// node sees a fault, else Error if one has no answer, else Pass. A report
// that is too old counts for nothing.
func overallResults(reports []kur8iov1alpha1.KuratioNodeCheckReport, now time.Time) map[string]kur8iov1alpha1.CheckResult {
	rank := map[kur8iov1alpha1.CheckResult]int{
		kur8iov1alpha1.CheckPass: 1, kur8iov1alpha1.CheckError: 2, kur8iov1alpha1.CheckFault: 3}
	out := map[string]kur8iov1alpha1.CheckResult{}
	for i := range reports {
		st := &reports[i].Status
		if st.ReportTime == nil || now.Sub(st.ReportTime.Time) > kur8iov1alpha1.NodeCheckReportMaxAge {
			continue
		}
		for _, c := range st.Checks {
			if rank[c.Result] > rank[out[c.Name]] {
				out[c.Name] = c.Result
			}
		}
	}
	return out
}

// runByAgents reports whether the node agents run a check, not the
// controller.
func runByAgents(src *kur8iov1alpha1.CheckSource) bool {
	return src.Type == kur8iov1alpha1.SourceNode ||
		(src.Type == kur8iov1alpha1.SourcePlugin && !clusterPlugin(src))
}
