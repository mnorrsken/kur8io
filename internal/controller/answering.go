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
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/pluginclient"
)

// Reasons of the Answering condition. The rules of the domain kuratio read
// them.
const (
	ReasonAnswered   = "Answered"
	ReasonNoAnswer   = "NoAnswer"
	ReasonPluginDown = "PluginDown"
)

// setAnswering sets the Answering condition of a check that has just run:
// noAnswer is why the run cannot say whether there is a fault, or nil. The
// condition keeps the time since when that is so. There is none for a plugin
// that the Policy does not list.
func setAnswering(conds *[]metav1.Condition, generation int64, now time.Time, noAnswer error) {
	if errors.Is(noAnswer, pluginclient.ErrNotListed) {
		meta.RemoveStatusCondition(conds, kur8iov1alpha1.ConditionAnswering)
		return
	}
	c := metav1.Condition{Type: kur8iov1alpha1.ConditionAnswering, Status: metav1.ConditionTrue, Reason: ReasonAnswered,
		Message: "the last run had an answer", ObservedGeneration: generation, LastTransitionTime: metav1.NewTime(now)}
	if noAnswer != nil {
		c.Status, c.Reason = metav1.ConditionFalse, ReasonNoAnswer
		if errors.Is(noAnswer, pluginclient.ErrPlugin) {
			c.Reason = ReasonPluginDown
		}
		c.Message = cut(engine.Redact(noAnswer.Error()), maxConditionMessage)
	}
	meta.SetStatusCondition(conds, c)
}

// agentsAnswer keeps the Answering condition of a check that the controller
// does not run now. The node agents run it, or nobody because its spec is
// not valid. The controller only knows when no agent at all has found the
// plugin it calls; then the condition is False. Else there is none.
func (r *CheckReconciler) agentsAnswer(ctx context.Context, chk *kur8iov1alpha1.KuratioCheck, valid bool) error {
	if src := chk.Spec.Source.Plugin; valid && src != nil && !clusterPlugin(&chk.Spec.Source) {
		pol, err := getPolicy(ctx, r.Client)
		if err != nil {
			return err
		}
		if pluginNowhere(pol, src.Plugin) {
			setAnswering(&chk.Status.Conditions, chk.Generation, r.Clock.Now(), fmt.Errorf(
				"%w: no node agent has found plugin %s, which the Policy lists", pluginclient.ErrPlugin, src.Plugin))
			return nil
		}
	}
	meta.RemoveStatusCondition(&chk.Status.Conditions, kur8iov1alpha1.ConditionAnswering)
	return nil
}

// pluginNowhere reports whether the Policy lists a node plugin that no agent
// has found on its node.
func pluginNowhere(pol *kur8iov1alpha1.KuratioPolicy, name kur8iov1alpha1.PluginName) bool {
	return pol != nil &&
		slices.ContainsFunc(pol.Spec.Plugins, func(p kur8iov1alpha1.PluginPolicy) bool { return p.Name == name }) &&
		!slices.ContainsFunc(pol.Status.Plugins, func(p kur8iov1alpha1.PluginStatus) bool {
			return p.Name == name && p.Scope != kur8iov1alpha1.PluginScopeCluster
		})
}
