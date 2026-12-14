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
*/package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/bundle"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/internal/notify"
)

// Notification timing.
const (
	// AlertResend is how often a firing alert is posted again. Alertmanager
	// forgets alerts that are not refreshed.
	AlertResend = time.Minute
	// AlertTTL is the endsAt of a firing alert: it resolves by itself if
	// Kuratio stops posting it.
	AlertTTL = 5 * time.Minute
	// NotifyRetry is the wait after a failed delivery.
	NotifyRetry = time.Minute
	// ResolveGiveUp is how long Kuratio keeps trying to deliver the notice
	// that an incident is over.
	ResolveGiveUp = time.Hour
)

// Event reasons of the notifier.
const (
	EventNotified           = "Notified"
	EventNotificationFailed = "NotificationFailed"
)

// Channels, as metric labels.
const (
	channelWebhook      = "webhook"
	channelAlertmanager = "alertmanager"
)

// NotificationReconciler handles Undiagnosed incidents: it collects the
// evidence bundle once per episode and announces the incident through the
// webhook and Alertmanager of the Policy, then announces when it is over.
// It writes only status.bundle and status.notification; the incident state
// machine is the IncidentReconciler's.
//
// Delivery is at least once: a notice sent just before a failed status
// write is sent again.
type NotificationReconciler struct {
	client.Client
	// APIReader reads Secrets, Events and targets, which are not cached.
	APIReader client.Reader
	Clock     clock.PassiveClock
	Recorder  events.EventRecorder
	// Namespace holds the webhook URL Secret: Kuratio's own namespace.
	Namespace string
	Sender    *notify.Sender
	Collector *bundle.Collector

	mu sync.Mutex
	// alerted is when each incident's alert was last posted. It is kept in
	// memory so a firing alert does not write the incident every minute; a
	// new leader posts at once, which Alertmanager takes as a refresh.
	alerted map[types.UID]time.Time
}

// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=incidents,verbs=get;list;watch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=incidents/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=policies;runbooks;checks,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events;services,verbs=get;list;watch
// +kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=get;list;watch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Reconcile collects the bundle and sends the notices of one incident.
func (r *NotificationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var inc kur8iov1alpha1.Incident
	if err := r.Get(ctx, req.NamespacedName, &inc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	st := &inc.Status
	if st.Phase != kur8iov1alpha1.IncidentUndiagnosed && st.Notification == nil {
		return ctrl.Result{}, nil
	}
	pol, err := getPolicy(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	var cfg kur8iov1alpha1.Notification
	if pol != nil {
		cfg = pol.Spec.Notification
	}

	now := r.Clock.Now()
	base := inc.DeepCopy()
	var after time.Duration
	if st.Phase == kur8iov1alpha1.IncidentUndiagnosed {
		since := episodeStart(st, now)
		if st.Bundle == nil || st.Bundle.CollectedTime.Time.Before(since) {
			st.Bundle = r.Collector.Collect(ctx, &inc, now)
		}
		if st.Notification == nil || !st.Notification.Since.Time.Equal(since) {
			st.Notification = &kur8iov1alpha1.NotificationStatus{Since: metav1.NewTime(since)}
		}
		after = r.fire(ctx, &inc, cfg, now)
	} else {
		after = r.resolved(ctx, &inc, cfg, now)
	}

	if !equality.Semantic.DeepEqual(base.Status, inc.Status) {
		err := r.Status().Patch(ctx, &inc, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
		if err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

// fire sends the Undiagnosed notices that are due and returns when to come
// back.
func (r *NotificationReconciler) fire(ctx context.Context, inc *kur8iov1alpha1.Incident,
	cfg kur8iov1alpha1.Notification, now time.Time) time.Duration {
	ns := inc.Status.Notification
	n := notify.Notice{Status: notify.StatusUndiagnosed, Incident: inc, Since: ns.Since.Time}
	var errs []error
	var sent []string
	var after time.Duration

	if cfg.WebhookURL != nil && ns.WebhookSentTime == nil {
		err := r.webhook(ctx, cfg.WebhookURL, n)
		if err == nil {
			t := metav1.NewTime(now)
			ns.WebhookSentTime = &t
			sent = append(sent, channelWebhook)
		} else {
			errs = append(errs, err)
		}
	}
	if cfg.AlertmanagerURL != "" {
		last := r.lastAlert(inc.UID)
		if last.IsZero() || !now.Before(last.Add(AlertResend)) {
			err := r.count(channelAlertmanager, n.Status, r.Sender.Alert(ctx, cfg.AlertmanagerURL, n, now.Add(AlertTTL)))
			if err == nil {
				r.setAlert(inc.UID, now)
				last = now
				if ns.AlertSentTime == nil {
					t := metav1.NewTime(now)
					ns.AlertSentTime = &t
					sent = append(sent, channelAlertmanager)
				}
			} else {
				errs = append(errs, err)
			}
		}
		if !last.IsZero() {
			after = last.Add(AlertResend).Sub(now)
		}
	}
	return r.settle(inc, errs, sent, after)
}

// resolved sends the notices that the incident is no longer Undiagnosed to
// the channels that got the first one, then clears the notification.
func (r *NotificationReconciler) resolved(ctx context.Context, inc *kur8iov1alpha1.Incident,
	cfg kur8iov1alpha1.Notification, now time.Time) time.Duration {
	ns := inc.Status.Notification
	if left := lastChange(&inc.Status); !left.IsZero() && now.Sub(left) > ResolveGiveUp {
		r.event(inc, corev1.EventTypeWarning, EventNotificationFailed,
			"gave up sending the resolved notice after "+ResolveGiveUp.String()+": "+ns.LastError)
		inc.Status.Notification = nil
		r.forget(inc.UID)
		return 0
	}
	n := notify.Notice{Status: notify.StatusResolved, Incident: inc, Since: ns.Since.Time}
	var errs []error
	if ns.WebhookSentTime != nil && cfg.WebhookURL != nil {
		if err := r.webhook(ctx, cfg.WebhookURL, n); err != nil {
			errs = append(errs, err)
		} else {
			ns.WebhookSentTime = nil
		}
	}
	if ns.AlertSentTime != nil && cfg.AlertmanagerURL != "" {
		if err := r.count(channelAlertmanager, n.Status, r.Sender.Alert(ctx, cfg.AlertmanagerURL, n, now)); err != nil {
			errs = append(errs, err)
		} else {
			ns.AlertSentTime = nil
		}
	}
	if len(errs) > 0 {
		return r.settle(inc, errs, nil, 0)
	}
	inc.Status.Notification = nil
	r.forget(inc.UID)
	return 0
}

// settle records the outcome of a round and returns the next wait.
func (r *NotificationReconciler) settle(inc *kur8iov1alpha1.Incident, errs []error, sent []string, after time.Duration) time.Duration {
	ns := inc.Status.Notification
	if len(errs) > 0 {
		msg := cut(errors.Join(errs...).Error(), 1024)
		ns.LastError = msg
		r.event(inc, corev1.EventTypeWarning, EventNotificationFailed, msg)
		if after == 0 || after > NotifyRetry {
			after = NotifyRetry
		}
		return after
	}
	if len(sent) > 0 {
		ns.LastError = ""
		r.event(inc, corev1.EventTypeNormal, EventNotified, "sent to "+strings.Join(sent, " and "))
	}
	return after
}

// webhook reads the URL from its Secret and posts the notice.
func (r *NotificationReconciler) webhook(ctx context.Context, ref *kur8iov1alpha1.SecretKeyRef, n notify.Notice) error {
	var sec corev1.Secret
	err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: r.Namespace, Name: ref.Name}, &sec)
	if err != nil {
		err = fmt.Errorf("reading webhook URL from secret %s/%s: %w", r.Namespace, ref.Name, err)
	} else if v := strings.TrimSpace(string(sec.Data[ref.Key])); v == "" {
		err = fmt.Errorf("secret %s/%s has no key %s", r.Namespace, ref.Name, ref.Key)
	} else {
		err = r.Sender.Webhook(ctx, v, n)
	}
	return r.count(channelWebhook, n.Status, err)
}

func (r *NotificationReconciler) count(channel, status string, err error) error {
	result := "ok"
	if err != nil {
		result = "error"
	}
	metrics.Notifications.WithLabelValues(channel, status, result).Inc()
	return err
}

func (r *NotificationReconciler) event(inc *kur8iov1alpha1.Incident, typ, reason, note string) {
	if r.Recorder != nil {
		r.Recorder.Eventf(inc, nil, typ, reason, "Notify", "%s", note)
	}
}

func (r *NotificationReconciler) lastAlert(uid types.UID) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.alerted[uid]
}

func (r *NotificationReconciler) setAlert(uid types.UID, t time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.alerted == nil {
		r.alerted = map[types.UID]time.Time{}
	}
	r.alerted[uid] = t
}

// forget drops an incident's resend time once its notices are done. Entries
// of incidents deleted while firing stay until the process ends; they are
// small.
func (r *NotificationReconciler) forget(uid types.UID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.alerted, uid)
}

// episodeStart is when the incident last became Undiagnosed.
func episodeStart(st *kur8iov1alpha1.IncidentStatus, now time.Time) time.Time {
	if t := lastChange(st); !t.IsZero() {
		return t
	}
	return now
}

// lastChange is the time of the latest phase change.
func lastChange(st *kur8iov1alpha1.IncidentStatus) time.Time {
	if h := st.History; len(h) > 0 {
		return h[len(h)-1].Time.Time
	}
	return time.Time{}
}

// SetupWithManager watches incidents, and the Policy for changed channels.
func (r *NotificationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kur8iov1alpha1.Incident{}).
		Watches(&kur8iov1alpha1.Policy{}, handler.EnqueueRequestsFromMapFunc(r.notifiable)).
		Named("notification").
		Complete(r)
}

func (r *NotificationReconciler) notifiable(ctx context.Context, _ client.Object) []reconcile.Request {
	var list kur8iov1alpha1.IncidentList
	if err := r.List(ctx, &list); err != nil {
		return nil
	}
	var reqs []reconcile.Request
	for _, inc := range list.Items {
		if inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed || inc.Status.Notification != nil {
			reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&inc)})
		}
	}
	return reqs
}
