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
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/util/json"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
)

const (
	cmHungCheck       = "networking-cert-manager-hung"
	cmStartCheck      = "networking-cert-manager-cannot-start"
	issuerCheck       = "networking-issuer-not-ready"
	argoStuckCheck    = "gitops-argocd-controller-stuck"
	argoLoadCheck     = "gitops-argocd-cannot-load"
	argoAppCheck      = "gitops-app-cannot-sync"
	k8upFailCheck     = "backup-k8up-failing"
	k8upMissCheck     = "backup-k8up-missing"
	veleroFailCheck   = "backup-velero-failing"
	veleroMissCheck   = "backup-velero-missing"
	veleroStoreCheck  = "backup-velero-location-unavailable"
	veleroRepoCheck   = "backup-velero-repository-not-ready"
	backupStartCheck  = "backup-operator-cannot-start"
	keyFailedRuns     = "failed"
	keyLastGoodBackup = "last-good-backup"
)

// The rules about cert-manager, Argo CD, K8up and Velero.
var _ = Describe("The platform rules", func() {
	ctx := context.Background()
	// A number of hours before testT0, such as -36h.
	ago := regexp.MustCompile(`-\d+[hm]\b`)
	decode := func(doc string) any {
		GinkgoHelper()
		doc = ago.ReplaceAllStringFunc(doc, func(s string) string {
			d, err := time.ParseDuration(s)
			Expect(err).NotTo(HaveOccurred())
			return testT0.Add(d).UTC().Format(time.RFC3339)
		})
		var out any
		Expect(json.Unmarshal([]byte(doc), &out)).To(Succeed(), doc)
		return out
	}
	// see returns the evidence, or nil without a fault.
	see := func(name, doc, related string) map[string]string {
		GinkgoHelper()
		checks, _ := loadRules()
		i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == name })
		Expect(i).To(BeNumerically(">=", 0), name)
		vars := map[string]any{keyObject: decode(doc), keyRelated: decode(related), keyNow: testT0, keyNodeNames: []string{"n1"},
			keyCordoned: []string{}, keyInfra: []string{"infra-ns"}, keyInvolved: map[string]any{}}
		scope := newEngine().Scope(ctx, engine.KindCheckKubernetes, checks[i].Spec.Variables, vars)
		fault, err := scope.EvalBool(ctx, string(checks[i].Spec.FaultWhen))
		Expect(err).NotTo(HaveOccurred())
		if !fault {
			return nil
		}
		out := map[string]string{}
		for _, ev := range checks[i].Spec.Evidence {
			out[string(ev.Name)], err = scope.EvalEvidence(ctx, string(ev.Expression))
			Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
		}
		return out
	}
	// judge wants evidence that contains want, or no fault without a name.
	judge := func(check, doc, related, evidence, want string) {
		GinkgoHelper()
		got := see(check, doc, related)
		if evidence == "" {
			Expect(got).To(BeNil())
			return
		}
		Expect(got).To(HaveKeyWithValue(evidence, ContainSubstring(want)))
	}

	pod := func(name, container, state string) string {
		return `{"metadata":{"name":"` + name + `","namespace":"ns"},"spec":{"nodeName":"n1","containers":[{"name":"` + container +
			`"}]},"status":{"phase":"Running",` + state + `}}`
	}
	up := func(since string) string {
		return `"conditions":[{"type":"Ready","status":"True"}],` +
			`"containerStatuses":[{"name":"c","ready":true,"restartCount":0,"state":{"running":{"startedAt":"` + since + `"}}}]`
	}
	crashed := func(when string) string {
		return `"containerStatuses":[{"name":"c","restartCount":7,"state":{"running":{"startedAt":"-1m"}},"lastState":` +
			`{"terminated":{"reason":"Error","exitCode":1,"finishedAt":"` + when + `"}}}]`
	}
	pulling := `"containerStatuses":[{"name":"c","restartCount":0,"state":{"waiting":{"reason":"ImagePullBackOff"}}}]`
	leases := func(name, holder, renewed string) string {
		return `{"default":[],"own":[{"metadata":{"name":"` + name + `"},"spec":{"holderIdentity":"` + holder +
			`","renewTime":"` + renewed + `"}}]}`
	}
	const (
		controllerLease = "cert-manager-controller"
		injectorLease   = "cert-manager-cainjector-leader-election"
	)
	order := func(name, cert, status string) string {
		return `{"metadata":{"name":"` + name + `","namespace":"ns","annotations":{"cert-manager.io/certificate-name":"` + cert +
			`"}},"status":{` + status + `}}`
	}
	challenge := func(order string) string {
		return `{"metadata":{"name":"c","namespace":"ns","ownerReferences":[{"kind":"Order","name":"` + order + `"}]},` +
			`"spec":{"type":"DNS-01","dnsName":"a.example.com"},"status":{"state":"pending","reason":"propagation check failed"}}`
	}
	const waitingCert = `{"metadata":{"name":"web","namespace":"ns"},"spec":{"issuerRef":{"name":"acme"}},"status":{"conditions":` +
		`[{"type":"Ready","status":"False","message":"waiting"}]}}`
	DescribeTable("about cert-manager see their fault", judge,
		Entry("a hung controller", cmHungCheck, pod("cert-manager-1", "x", up("-9h")),
			leases(controllerLease, "cert-manager-1-external-cert-manager-controller", "-6m"), "last-renewed", controllerLease),
		Entry("a hung cainjector", cmHungCheck, pod("cert-manager-cainjector-1", "x", up("-9h")),
			leases(injectorLease, "cert-manager-cainjector-1_0f", "-6m"), "last-renewed", injectorLease),
		Entry("a leader that renews", cmHungCheck, pod("cert-manager-1", "x", up("-9h")),
			leases(controllerLease, "cert-manager-1-external-cert-manager-controller", "-1m"), "", ""),
		Entry("a leftover Lease of another pod", cmHungCheck, pod("cert-manager-1", "x", up("-9h")),
			leases(controllerLease, "cert-manager-old-external-cert-manager-controller", "-30000h"), "", ""),
		Entry("a Lease of a pod with a longer name", cmHungCheck, pod("cert-manager-1", "x", up("-9h")),
			leases(controllerLease, "cert-manager-12-external-cert-manager-controller", "-6m"), "", ""),
		Entry("another Lease of the pod", cmHungCheck, pod("cert-manager-1", "x", up("-9h")),
			leases("other", "cert-manager-1_0f", "-6m"), "", ""),
		Entry("a pod whose node is gone", cmHungCheck, pod("cert-manager-1", "x", `"conditions":[{"type":"Ready","status":"False"}]`),
			leases(controllerLease, "cert-manager-1-external-cert-manager-controller", "-6m"), "", ""),

		Entry("an image that cannot be pulled", cmStartCheck, pod("p", "cert-manager-webhook", pulling), `{}`, "waiting", "ImagePullBackOff"),
		Entry("a crash loop, between two crashes", cmStartCheck, pod("p", "cert-manager-controller", crashed("-2m")), `{}`, "last-exit", "exit 1"),
		Entry("a crash loop that ended", cmStartCheck, pod("p", "cert-manager-controller", crashed("-1h")), `{}`, "", ""),
		Entry("the webhook of another product", cmStartCheck, pod("p", "webhook", pulling), `{}`, "", ""),

		Entry("an issuer that is not ready", issuerCheck, `{"metadata":{"name":"acme","namespace":"ns"},"spec":{"acme":{}},"status":`+
			`{"conditions":[{"type":"Ready","status":"False","reason":"ErrRegisterACMEAccount","message":"no such host"}]}}`,
			`{"certificates":[`+waitingCert+`]}`, "message", "ErrRegisterACMEAccount: no such host"),
		Entry("counts the certificates of its namespace", issuerCheck, `{"metadata":{"name":"acme","namespace":"other"},"spec":{"acme":{}},`+
			`"status":{"conditions":[{"type":"Ready","status":"False"}]}}`, `{"certificates":[`+waitingCert+`]}`, "certificates", "0"),
		Entry("a new issuer", issuerCheck, `{"metadata":{"name":"acme","namespace":"ns"},"spec":{"acme":{}}}`, `{}`, "", ""),
		Entry("an issuer that is ready", issuerCheck, `{"metadata":{"name":"acme","namespace":"ns"},"spec":{"ca":{}},"status":`+
			`{"conditions":[{"type":"Ready","status":"True"}]}}`, `{}`, "", ""),

		Entry("a challenge that hangs", certManagerCheck, waitingCert, `{"orders":[`+order("o1", "web", `"state":"pending"`)+`],"challenges":[`+
			challenge("o1")+`,`+challenge("o2")+`]}`, "acme", "DNS-01 for a.example.com pending: propagation check failed"),
		Entry("an order that failed", certManagerCheck, waitingCert, `{"orders":[`+order("o1", "web", `"state":"errored","reason":"rate limited"`)+`,`+
			order("o2", "other", `"state":"errored","reason":"not mine"`)+`,`+order("o3", "web", `"state":"valid","reason":"old"`)+`],"challenges":[]}`,
			"acme", "order o1: rate limited"),
		Entry("without ACME", certManagerCheck, waitingCert, `{}`, "acme", ""),
	)
	It("say only what belongs to the certificate", func() {
		got := see(certManagerCheck, waitingCert, `{"orders":[`+order("o1", "web", `"state":"errored","reason":"rate limited"`)+`,`+
			order("o2", "other", `"state":"errored","reason":"not mine"`)+`],"challenges":[`+challenge("o2")+`]}`)
		Expect(got).To(HaveKeyWithValue("acme", "order o1: rate limited"))
	})

	app := func(name, meta, rest string) string {
		return `{"metadata":{"name":"` + name + `","namespace":"ns","creationTimestamp":"-99h"` + meta + `},` +
			`"spec":{"destination":{"server":"https://kubernetes.default.svc","namespace":"infra-ns"}}` + rest + `}`
	}
	compared := func(when string) string { return `,"status":{"reconciledAt":"` + when + `"}` }
	apps := func(list ...string) string { return `{"apps":[` + strings.Join(list, ",") + `]}` }
	const refresh = `,"annotations":{"argocd.argoproj.io/refresh":"normal"}`
	controller := pod("argocd-application-controller-0", "x", up("-9h"))
	DescribeTable("see a stuck Argo CD controller", judge,
		Entry("a refresh waits", argoStuckCheck, controller, apps(app("a", refresh, compared("-20m")), app("b", "", compared("-30m"))), "waiting", "a"),
		Entry("a sync waits", argoStuckCheck, controller, apps(app("a", "", compared("-20m")+`,"operation":{"sync":{}}`)), "waiting", "a"),
		Entry("a new application waits", argoStuckCheck, controller, apps(app("a", "", "")), "last-compared", "never"),
		Entry("polling is off and nothing waits", argoStuckCheck, controller, apps(app("a", "", compared("-90h"))), "", ""),
		Entry("another application was just compared", argoStuckCheck, controller,
			apps(app("a", refresh, compared("-20m")), app("b", "", compared("-1m"))), "", ""),
		Entry("a sync that runs long", argoStuckCheck, controller, apps(app("a", "",
			`,"operation":{"sync":{}},"status":{"reconciledAt":"-20m","operationState":{"phase":"Running","startedAt":"-19m"}}`)), "", ""),
		Entry("an application that must not be compared", argoStuckCheck, controller,
			apps(app("a", `,"annotations":{"argocd.argoproj.io/refresh":"normal","argocd.argoproj.io/skip-reconcile":"true"}`, compared("-20m"))), "", ""),
		Entry("an application of another Argo CD", argoStuckCheck, controller,
			strings.ReplaceAll(apps(app("a", refresh, compared("-20m"))), `"ns"`, `"ns2"`), "", ""),
		Entry("a controller that just started", argoStuckCheck, pod("argocd-application-controller-0", "x", up("-9m")),
			apps(app("a", refresh, compared("-20m"))), "", ""),
		Entry("no application", argoStuckCheck, controller, apps(), "", ""),
		Entry("no Argo CD", argoStuckCheck, controller, `{}`, "", ""),
	)

	broken := func(kind string) string {
		return `,"status":{"sync":{"status":"Unknown"},"conditions":[{"type":"` + kind + `","message":"told ` + kind + `"}]}`
	}
	synced := `,"status":{"sync":{"status":"Synced"}}`
	repo := `{"metadata":{"name":"argocd-repo-server","namespace":"ns"}}`
	all := func(list ...string) string { return `{"repo":[` + repo + `],"apps":[` + strings.Join(list, ",") + `]}` }
	bad, good := app("bad", "", broken("ComparisonError")), app("good", "", synced)
	DescribeTable("see applications that cannot sync", judge,
		Entry("most cannot be compared", argoLoadCheck, repo, all(bad, bad, good), "error", "told ComparisonError"),
		Entry("half cannot be compared", argoLoadCheck, repo, all(bad, good), "", ""),
		Entry("the only one cannot be compared", argoLoadCheck, repo, all(bad), "", ""),
		Entry("no Argo CD", argoLoadCheck, repo, `{}`, "", ""),
		Entry("one of many cannot be compared", argoAppCheck, bad, all(bad, good), "errors", "ComparisonError: told"),
		Entry("the only one cannot be compared", argoAppCheck, bad, all(bad), "errors", "ComparisonError: told"),
		Entry("most cannot be compared, said once", argoAppCheck, bad, all(bad, bad, good), "", ""),
		Entry("most cannot be compared, and the repo server has another name", argoAppCheck, bad,
			`{"repo":[],"apps":[`+bad+`,`+bad+`]}`, "errors", "ComparisonError: told"),
		Entry("a wrong spec", argoAppCheck, app("a", "", broken("InvalidSpecError")), all(), "errors", "InvalidSpecError"),
		Entry("a warning", argoAppCheck, app("a", "", broken("OrphanedResourceWarning")), all(), "", ""),
		Entry("an application outside the infrastructure", argoAppCheck,
			strings.ReplaceAll(app("a", "", broken("InvalidSpecError")), "infra-ns", "shop"), all(), "", ""),
		Entry("an application in another cluster", argoAppCheck,
			strings.ReplaceAll(app("a", "", broken("InvalidSpecError")), "kubernetes.default.svc", "10.0.0.1"), all(), "", ""),
		Entry("a destination by name", argoAppCheck, strings.ReplaceAll(app("a", "", broken("SyncError")),
			`"server":"https://kubernetes.default.svc"`, `"name":"in-cluster"`), all(), "namespace", "infra-ns"),
		Entry("a failed sync", argoAppCheck, app("a", "", `,"status":{"sync":{"status":"OutOfSync"},"operationState":{"phase":"Failed",`+
			`"startedAt":"-1h","message":"denied"}}`), all(), "last-sync", "denied"),
		Entry("a failed sync that is repaired", argoAppCheck, app("a", "", `,"status":{"sync":{"status":"Synced"},"operationState":`+
			`{"phase":"Failed","startedAt":"-1h"}}`), all(), "", ""),
		Entry("a sync that hangs", argoAppCheck, app("a", "", `,"status":{"operationState":{"phase":"Running","startedAt":"-2h"}}`), all(),
			"last-sync", "Running since"),
		Entry("a sync that runs", argoAppCheck, app("a", "", `,"status":{"operationState":{"phase":"Running","startedAt":"-10m"}}`), all(), "", ""),
		Entry("only out of sync", argoAppCheck, app("a", "", `,"status":{"sync":{"status":"OutOfSync"}}`), all(), "", ""),
		Entry("a new application", argoAppCheck, app("a", "", ""), all(), "", ""),
	)

	run := func(created, schedule, cond string) string {
		return `{"metadata":{"name":"run` + created + `","namespace":"ns","creationTimestamp":"` + created +
			`","ownerReferences":[{"kind":"Schedule","name":"` + schedule + `"}]},"status":{"conditions":[` + cond + `]}}`
	}
	const (
		ok      = `{"type":"Completed","status":"True","reason":"Succeeded","message":"fine"},{"type":"PreBackupPodReady","status":"False","reason":"NoPreBackupPodsFound","message":"none"}`
		failed  = `{"type":"Completed","status":"True","reason":"Failed","message":"the job failed"}`
		running = `{"type":"Progressing","status":"True","reason":"Started","message":"x"},{"type":"Completed","status":"False","reason":"Started","message":"x"}`
		noPod   = `{"type":"PreBackupPodReady","status":"False","reason":"CreationFailed","message":"no pod"}`
	)
	schedule := func(backup, status string) string {
		return `{"metadata":{"name":"s","namespace":"ns","creationTimestamp":"-9000h"},"spec":{` + backup + `},"status":{` + status + `}}`
	}
	daily := schedule(`"backup":{"schedule":"0 3 * * *"}`, "")
	list := func(kind string, runs ...string) string { return `{"` + kind + `":[` + strings.Join(runs, ",") + `]}` }
	DescribeTable("about K8up see their fault", judge,
		Entry("the newest backup failed", k8upFailCheck, daily, list("backups", run("-30h", "s", ok), run("-6h", "s", failed)), keyFailedRuns,
			"the job failed"),
		Entry("the newest prune failed", k8upFailCheck, daily, `{"backups":[`+run("-6h", "s", ok)+`],"prunes":[`+run("-9h", "s", failed)+`]}`,
			keyFailedRuns, "prunes run"),
		Entry("an older run failed", k8upFailCheck, daily, list("prunes", run("-30h", "s", failed), run("-6h", "s", ok)), "", ""),
		Entry("the next one still runs", k8upFailCheck, daily, list("backups", run("-30h", "s", failed), run("-1h", "s", running)), keyFailedRuns,
			"the job failed"),
		Entry("the first one still runs", k8upFailCheck, daily, list("backups", run("-1h", "s", running)), "", ""),
		Entry("the pod before the backup failed", k8upFailCheck, daily, list("backups", run("-1h", "s", noPod)), keyFailedRuns, "no pod"),
		Entry("a run of another schedule failed", k8upFailCheck, daily, list("backups", run("-6h", "t", failed)), "", ""),
		Entry("a run of the same name elsewhere failed", k8upFailCheck, daily,
			strings.ReplaceAll(list("backups", run("-6h", "s", failed)), `"ns"`, `"ns2"`), "", ""),
		Entry("no run yet", k8upFailCheck, daily, `{"backups":[]}`, "", ""),

		Entry("no backup for too long", k8upMissCheck, daily, list("backups", run("-40h", "s", ok), run("-6h", "s", failed)), keyLastGoodBackup, "T"),
		Entry("no backup at all", k8upMissCheck, daily, `{"backups":[]}`, "newest-run", "none"),
		Entry("a backup last night", k8upMissCheck, daily, list("backups", run("-20h", "s", ok)), "", ""),
		Entry("a new schedule", k8upMissCheck, strings.Replace(daily, "-9000h", "-5h", 1), `{"backups":[]}`, "", ""),
		Entry("a weekly one", k8upMissCheck, schedule(`"backup":{"schedule":"0 3 * * 0"}`, ""), list("backups", run("-150h", "s", ok)), "", ""),
		Entry("a weekly one that is late", k8upMissCheck, schedule(`"backup":{"schedule":"0 3 * * 0"}`, ""), list("backups", run("-200h", "s", ok)),
			"schedule", "0 3 * * 0"),
		Entry("a monthly one", k8upMissCheck, schedule(`"backup":{"schedule":"0 3 1 * *"}`, ""), list("backups", run("-700h", "s", ok)), "", ""),
		Entry("on the 31st", k8upMissCheck, schedule(`"backup":{"schedule":"0 3 31 * *"}`, ""), `{"backups":[]}`, "", ""),
		Entry("in one month", k8upMissCheck, schedule(`"backup":{"schedule":"0 3 1 6 *"}`, ""), `{"backups":[]}`, "", ""),
		Entry("a schedule nobody knows", k8upMissCheck, schedule(`"backup":{"schedule":"@every 48h"}`, ""), `{"backups":[]}`, "", ""),
		Entry("a random one that K8up made weekly", k8upMissCheck, schedule(`"backup":{"schedule":"@weekly-random"}`,
			`"effectiveSchedules":[{"jobType":"check","generatedSchedule":"1 1 * * *"},{"jobType":"backup","generatedSchedule":"5 4 * * 3"}]`),
			list("backups", run("-150h", "s", ok)), "", ""),
		Entry("a random daily one that is late", k8upMissCheck, schedule(`"backup":{"schedule":"@daily-random"}`, ""), `{"backups":[]}`,
			"schedule", "@daily-random"),
		Entry("one that keeps no history", k8upMissCheck, schedule(`"successfulJobsHistoryLimit":0,"backup":{"schedule":"0 3 * * *"}`, ""),
			`{"backups":[]}`, "", ""),
		Entry("only a check and a prune", k8upMissCheck, schedule(`"check":{"schedule":"0 3 * * *"}`, ""), `{"backups":[]}`, "", ""),
		Entry("the operator crashes", backupStartCheck, pod("k8up-1", "k8up-operator", crashed("-2m")), `{}`, "last-exit", "exit 1"),
	)

	veleroRun := func(created, phase string) string {
		return `{"metadata":{"name":"b` + created + `","namespace":"ns","creationTimestamp":"` + created +
			`","labels":{"velero.io/schedule-name":"s"}},"status":{"phase":"` + phase + `","errors":2}}`
	}
	veleroSchedule := func(spec, status string) string {
		return schedule(`"schedule":"0 3 * * *"`+spec, status)
	}
	DescribeTable("about Velero see their fault", judge,
		Entry("the newest backup is partial", veleroFailCheck, veleroSchedule("", ""),
			list("backups", veleroRun("-30h", "Completed"), veleroRun("-6h", "PartiallyFailed")), keyFailedRuns, "PartiallyFailed (2 errors)"),
		Entry("an older backup failed", veleroFailCheck, veleroSchedule("", ""),
			list("backups", veleroRun("-30h", "Failed"), veleroRun("-6h", "Completed")), "", ""),
		Entry("the newest one is not over", veleroFailCheck, veleroSchedule("", ""),
			list("backups", veleroRun("-30h", "Completed"), veleroRun("-1h", "InProgress")), "", ""),
		Entry("the schedule is refused", veleroFailCheck, veleroSchedule("", `"phase":"FailedValidation","validationErrors":["invalid schedule"]`),
			`{"backups":[]}`, "refused", "invalid schedule"),
		Entry("a paused schedule", veleroFailCheck, veleroSchedule(`,"paused":true`, ""), list("backups", veleroRun("-6h", "Failed")), "", ""),
		Entry("no complete backup for too long", veleroMissCheck, veleroSchedule("", ""),
			list("backups", veleroRun("-40h", "Completed"), veleroRun("-6h", "Failed")), keyLastGoodBackup, "T"),
		Entry("a backup last night", veleroMissCheck, veleroSchedule("", ""), list("backups", veleroRun("-20h", "Completed")), "", ""),
		Entry("a paused schedule without backups", veleroMissCheck, veleroSchedule(`,"paused":true`, ""), `{"backups":[]}`, "", ""),
		Entry("a time zone before the schedule", veleroMissCheck, schedule(`"schedule":"CRON_TZ=Europe/Stockholm 0 3 * * 0"`, ""),
			list("backups", veleroRun("-150h", "Completed")), "", ""),
		Entry("the storage is not there", veleroStoreCheck, `{"metadata":{"name":"default"},"status":{"phase":"Unavailable","message":"no bucket"}}`,
			`{}`, "message", "no bucket"),
		Entry("a new storage location", veleroStoreCheck, `{"metadata":{"name":"default"},"spec":{}}`, `{}`, "", ""),
		Entry("a repository that is locked", veleroRepoCheck,
			`{"metadata":{"name":"r"},"spec":{"volumeNamespace":"shop"},"status":{"phase":"NotReady","message":"already locked"}}`, `{}`,
			"volumes-of", "shop"),
		Entry("a repository that is ready", veleroRepoCheck, `{"metadata":{"name":"r"},"spec":{},"status":{"phase":"Ready"}}`, `{}`, "", ""),
	)

	// The time of an expression grows with the square of the list, and more than
	// 100 ms is an error. 2000 is far more than a cluster has.
	DescribeTable("stay within the cost limit in a big cluster", func(check, doc, kind, extra string, item func(i int) string) {
		runs := manyDocs(item)
		Expect(see(check, doc, strings.Replace(list(kind, runs...), "{", "{"+extra, 1))).NotTo(BeNil())
	},
		Entry("K8up runs", k8upFailCheck, daily, "backups", "", func(i int) string { return run(fmt.Sprintf("-%dh", i+1), "s", failed) }),
		Entry("K8up backups", k8upMissCheck, daily, "backups", "", func(i int) string { return run(fmt.Sprintf("-%dh", i+1), "s", failed) }),
		Entry("Velero backups", veleroFailCheck, veleroSchedule("", ""), "backups", "",
			func(i int) string { return veleroRun(fmt.Sprintf("-%dh", i+1), "Failed") }),
		Entry("Velero late", veleroMissCheck, veleroSchedule("", ""), "backups", "",
			func(i int) string { return veleroRun(fmt.Sprintf("-%dh", i+1), "Failed") }),
		Entry("Argo CD stuck", argoStuckCheck, controller, "apps", "", func(int) string { return app("a", refresh, compared("-20m")) }),
		Entry("Argo CD cannot load", argoLoadCheck, repo, "apps", "", func(int) string { return bad }),
		Entry("one application", argoAppCheck, bad, "apps", `"repo":[`+repo+`],`, func(i int) string {
			if i%2 == 0 {
				return bad
			}
			return good
		}),
	)

	It("restart only the pods of Argo CD and cert-manager", func() {
		_, runbooks := loadRules()
		var got []string
		for _, rb := range runbooks {
			if rb.Spec.Domain == "gitops" || rb.Spec.Domain == "backup" || rb.Name == "networking-restart-cert-manager" {
				Expect(rb.Spec.Risk).To(Equal(kur8iov1alpha1.RiskLow))
				Expect(rb.Spec.Steps).To(HaveLen(1))
				Expect(rb.Spec.Steps[0].Action.Type).To(BeEquivalentTo("RestartPod"))
				got = append(got, rb.Name)
			}
		}
		Expect(got).To(ConsistOf("gitops-restart-argocd-pod", "gitops-restart-argocd-controller", "networking-restart-cert-manager"))
	})
})

func manyDocs(item func(i int) string) []string {
	out := make([]string, 2000)
	for i := range out {
		out[i] = item(i)
	}
	return out
}
