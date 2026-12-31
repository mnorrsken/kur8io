package model

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// Cond is the state of one condition, for list columns.
type Cond struct {
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

func cond(conds []metav1.Condition, typ string) *Cond {
	c := meta.FindStatusCondition(conds, typ)
	if c == nil {
		return nil
	}
	return &Cond{Status: string(c.Status), Reason: c.Reason, Message: c.Message}
}

func ptime(t *metav1.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	v := t.Time
	return &v
}

// IncidentRow is one incident in a list.
type IncidentRow struct {
	Name string `json:"name"`
	// Namespace of the incident in Kuratio Workloads.
	Namespace string `json:"namespace,omitempty"`

	Domain string     `json:"domain"`
	Check  string     `json:"check"`
	Target kv1.Target `json:"target"`
	Node   string     `json:"node,omitempty"`
	Phase  string     `json:"phase"`
	// Severity as Kuratio wrote it; empty from before it had one.
	Severity          string     `json:"severity,omitempty"`
	UndiagnosedReason string     `json:"undiagnosedReason,omitempty"`
	FaultPresent      bool       `json:"faultPresent"`
	Diagnosis         string     `json:"diagnosis,omitempty"`
	Runbook           string     `json:"runbook,omitempty"`
	Remediation       string     `json:"remediation,omitempty"`
	RemediationPhase  string     `json:"remediationPhase,omitempty"`
	ReopenCount       int32      `json:"reopenCount,omitempty"`
	Created           time.Time  `json:"created"`
	FirstSeen         *time.Time `json:"firstSeen,omitempty"`
	LastSeen          *time.Time `json:"lastSeen,omitempty"`
	Resolved          *time.Time `json:"resolved,omitempty"`
	Mode              string     `json:"mode"`
}

// IncidentRow builds the row of an incident.
func (s *Snapshot) IncidentRow(o *Object[kv1.KuratioIncident]) IncidentRow {
	inc := &o.Typed
	r := IncidentRow{
		Name: inc.Name, Namespace: s.Namespace, Domain: string(inc.Spec.Domain), Check: inc.Spec.CheckRef, Target: inc.Spec.Target,
		Node: inc.Spec.NodeName, Phase: string(inc.Status.Phase), Severity: string(inc.Status.Severity), UndiagnosedReason: string(inc.Status.UndiagnosedReason),
		FaultPresent: inc.Status.FaultPresent, Remediation: inc.Status.RemediationRef, ReopenCount: inc.Status.ReopenCount,
		Created: inc.CreationTimestamp.Time, FirstSeen: ptime(inc.Status.FirstSeenTime),
		LastSeen: ptime(inc.Status.LastSeenTime), Resolved: ptime(inc.Status.ResolvedTime),
	}
	r.Mode, _ = s.Mode(r.Domain)
	if d := inc.Status.Diagnosis; d != nil {
		r.Diagnosis, r.Runbook = string(d.Name), d.RunbookRef
	}
	if rem, ok := s.Remediations[r.Remediation]; ok {
		r.RemediationPhase = string(rem.Typed.Status.Phase)
	}
	return r
}

// CompareUrgent sorts open incidents: the most severe first, then the newest.
func CompareUrgent(a, b IncidentRow) int {
	return cmp.Or(severityRank(a.Severity)-severityRank(b.Severity), b.Created.Compare(a.Created), cmp.Compare(a.Name, b.Name),
		cmp.Compare(a.Namespace, b.Namespace))
}

func severityRank(s string) int {
	switch kv1.Severity(s).OrDefault() {
	case kv1.SeverityCritical:
		return 0
	case kv1.SeverityInfo:
		return 2
	}
	return 1
}

// RemediationRow is one remediation in a list.
type RemediationRow struct {
	Name string `json:"name"`
	// Namespace of the remediation in Kuratio Workloads.
	Namespace string `json:"namespace,omitempty"`
	// Incident is the one it was made for; Joined are the others that wait
	// for the same repair.
	Incident    string     `json:"incident"`
	Joined      []string   `json:"joined,omitempty"`
	Runbook     string     `json:"runbook"`
	Domain      string     `json:"domain,omitempty"`
	Risk        string     `json:"risk"`
	Target      kv1.Target `json:"target"`
	Node        string     `json:"node,omitempty"`
	DryRun      bool       `json:"dryRun,omitempty"`
	Approval    string     `json:"approval,omitempty"`
	Phase       string     `json:"phase"`
	Steps       int        `json:"steps"`
	StepsDone   int        `json:"stepsDone"`
	Progressing *Cond      `json:"progressing,omitempty"`
	// Blocked says what keeps it from going on; Progressing says why, in
	// Kuratio's words.
	Blocked   Blocked    `json:"blocked,omitempty"`
	Created   time.Time  `json:"created"`
	Started   *time.Time `json:"started,omitempty"`
	Completed *time.Time `json:"completed,omitempty"`
}

// RemediationRow builds the row of a remediation.
func (s *Snapshot) RemediationRow(o *Object[kv1.KuratioRemediation]) RemediationRow {
	rem := &o.Typed
	r := RemediationRow{
		Name: rem.Name, Namespace: s.Namespace, Incident: rem.Spec.IncidentRef, Joined: joined(rem), Runbook: rem.Spec.RunbookRef, Risk: string(rem.Spec.Risk),
		Target: rem.Spec.Target, Node: rem.Spec.NodeName, DryRun: rem.Spec.DryRun, Approval: string(rem.Spec.Approval),
		Phase: string(rem.Status.Phase), Steps: len(rem.Status.Steps), Progressing: cond(rem.Status.Conditions, kv1.ConditionProgressing),
		Created: rem.CreationTimestamp.Time, Started: ptime(rem.Status.StartTime), Completed: ptime(rem.Status.CompletionTime),
		Blocked: blocked(rem),
	}
	if rb, ok := s.Runbooks[r.Runbook]; ok {
		r.Domain = string(rb.Typed.Spec.Domain)
		r.Steps = max(r.Steps, len(rb.Typed.Spec.Steps))
	} else if inc, ok := s.Incidents[r.Incident]; ok {
		r.Domain = string(inc.Typed.Spec.Domain)
	}
	for _, st := range rem.Status.Steps {
		if st.Phase == kv1.StepSucceeded || st.Phase == kv1.StepSkipped {
			r.StepsDone++
		}
	}
	return r
}

// CompareNewest sorts remediations: the newest first.
func CompareNewest(a, b RemediationRow) int {
	return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Namespace, b.Namespace))
}

// compareFinished sorts remediations: the one that ended last first.
func compareFinished(a, b RemediationRow) int {
	ta, tb := a.Created, b.Created
	if a.Completed != nil {
		ta = *a.Completed
	}
	if b.Completed != nil {
		tb = *b.Completed
	}
	return cmp.Or(tb.Compare(ta), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Namespace, b.Namespace))
}

// CheckRow is one check in a list.
type CheckRow struct {
	Name          string     `json:"name"`
	Domain        string     `json:"domain"`
	Severity      string     `json:"severity,omitempty"`
	Source        string     `json:"source"`
	Probe         string     `json:"probe,omitempty"`
	Interval      string     `json:"interval,omitempty"`
	For           string     `json:"for,omitempty"`
	LastResult    string     `json:"lastResult,omitempty"`
	LastRun       *time.Time `json:"lastRun,omitempty"`
	Ready         *Cond      `json:"ready,omitempty"`
	OpenIncidents int        `json:"openIncidents"`
	Runbooks      []string   `json:"runbooks"`
	Mode          string     `json:"mode"`
	// Nodes sums up a check that the node agents run.
	Nodes *NodeSummary `json:"nodes,omitempty"`
}

// failing reports whether the check gives no answer, or cannot run.
func (r CheckRow) failing() bool {
	return r.LastResult == string(kv1.CheckError) || (r.Ready != nil && r.Ready.Status == "False")
}

func dur(d metav1.Duration) string {
	if d.Duration == 0 {
		return ""
	}
	return d.Duration.String()
}

// probe says what a check source looks at, in a few words.
func probe(src kv1.CheckSource) string {
	switch {
	case src.Node != nil:
		return string(src.Node.Probe)
	case src.Kubernetes != nil:
		return src.Kubernetes.Kind
	case src.Endpoints != nil:
		return src.Endpoints.Namespace + "/" + src.Endpoints.Name
	case src.Plugin != nil:
		return string(src.Plugin.Plugin) + "." + string(src.Plugin.Probe)
	case src.NetworkPolicy != nil:
		return string(src.NetworkPolicy.Flow)
	case src.Admission != nil:
		var out strings.Builder
		for i, k := range src.Admission.Kinds {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(string(k))
		}
		return out.String()
	}
	return ""
}

// CheckRow builds the row of a check.
func (s *Snapshot) CheckRow(o *Object[kv1.KuratioCheck]) CheckRow {
	c := &o.Typed
	r := CheckRow{
		Name: c.Name, Domain: string(c.Spec.Domain), Severity: string(c.Spec.Severity), Source: string(c.Spec.Source.Type), Probe: probe(c.Spec.Source),
		Interval: dur(c.Spec.Interval), For: dur(c.Spec.For), LastResult: string(c.Status.LastResult),
		LastRun: ptime(c.Status.LastRunTime), Ready: cond(c.Status.Conditions, kv1.ConditionReady), Runbooks: []string{},
	}
	if sum, worst := s.nodeSummary(c.Name); sum != nil {
		// Newer than the check's own status, which the controller sums up later.
		r.Nodes, r.LastResult = sum, worst
	}
	r.Mode, _ = s.Mode(r.Domain)
	for _, rb := range s.RunbooksFor(c.Name) {
		r.Runbooks = append(r.Runbooks, rb.Typed.Name)
	}
	for _, inc := range s.Incidents {
		if inc.Typed.Spec.CheckRef == c.Name && Open(&inc.Typed) {
			r.OpenIncidents++
		}
	}
	return r
}

// RunbookRow is one runbook in a list.
type RunbookRow struct {
	Name         string   `json:"name"`
	Domain       string   `json:"domain"`
	Diagnosis    string   `json:"diagnosis"`
	Checks       []string `json:"checks"`
	Risk         string   `json:"risk"`
	Actions      []string `json:"actions"`
	Offline      bool     `json:"offline,omitempty"`
	LastResort   bool     `json:"lastResort,omitempty"`
	Cooldown     string   `json:"cooldown,omitempty"`
	Ready        *Cond    `json:"ready,omitempty"`
	OpenBreakers int      `json:"openBreakers"`
	Mode         string   `json:"mode"`
	// RunsOn is who runs the steps: controller, agent or both.
	RunsOn []string `json:"runsOn"`
	Next   Next     `json:"next"`
}

// failing reports whether the runbook cannot run, or not for some target.
func (r RunbookRow) failing() bool {
	return r.OpenBreakers > 0 || (r.Ready != nil && r.Ready.Status == "False")
}

// RunbookRow builds the row of a runbook.
func (s *Snapshot) RunbookRow(o *Object[kv1.KuratioRunbook]) RunbookRow {
	rb := &o.Typed
	r := RunbookRow{
		Name: rb.Name, Domain: string(rb.Spec.Domain), Diagnosis: string(rb.Spec.Diagnosis.Name),
		Checks: append([]string{}, rb.Spec.Diagnosis.Checks...), Risk: string(rb.Spec.Risk), Actions: []string{},
		Offline: rb.Spec.Offline, LastResort: rb.Spec.LastResort, Cooldown: dur(rb.Spec.Cooldown),
		Ready: cond(rb.Status.Conditions, kv1.ConditionReady), RunsOn: runners(rb), Next: s.Next(rb),
	}
	r.Mode, _ = s.Mode(r.Domain)
	for _, st := range rb.Spec.Steps {
		r.Actions = append(r.Actions, string(st.Action.Type))
	}
	for _, b := range rb.Status.Breakers {
		if b.Open {
			r.OpenBreakers++
		}
	}
	return r
}

// Rows returns the rows of every object of one kind, sorted.
func Rows[T, R any](m map[string]*Object[T], row func(*Object[T]) R, less func(a, b R) int) []R {
	out := make([]R, 0, len(m))
	for _, o := range m {
		out = append(out, row(o))
	}
	slices.SortFunc(out, less)
	return out
}
