<script lang="ts">
	import { page } from '$app/state';
	import ActionView from '#lib/components/ActionView.svelte';
	import Approval from '#lib/components/Approval.svelte';
	import Cel from '#lib/components/Cel.svelte';
	import Conditions from '#lib/components/Conditions.svelte';
	import Events from '#lib/components/Events.svelte';
	import IncidentTable from '#lib/components/IncidentTable.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import Mode from '#lib/components/Mode.svelte';
	import Pill from '#lib/components/Pill.svelte';
	import Section from '#lib/components/Section.svelte';
	import Time from '#lib/components/Time.svelte';
	import Yaml from '#lib/components/Yaml.svelte';
	import { api } from '#lib/api.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { duration, href, runsOn, targetText } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import { namespaceOf, objectPath } from '#lib/namespace.ts';
	import { approvalText, tone } from '#lib/status.ts';
	import type { RemediationDetail, Step, StepStatus } from '#lib/types.ts';

	const name = $derived(page.params.name ?? '');
	const namespace = $derived(namespaceOf(page.url.pathname));
	const f = new Fetcher<RemediationDetail>();
	function load() {
		const n = objectPath('remediations', name, namespace);
		f.run(() => api<RemediationDetail>(n), n);
	}
	$effect(() => {
		live.cluster;
		load();
	});
	const d = $derived(f.data);
	const o = $derived(d?.object);
	const st = $derived(o?.status ?? {});
	const incidents = $derived([...(d?.incident ? [d.incident] : []), ...(d?.incidents ?? [])]);
	const progressing = $derived(st.conditions?.find((c) => c.type === 'Progressing'));

	// The runbook's steps with their status, in runbook order; steps that
	// only the status knows (runbook changed or gone) come after.
	const steps = $derived.by(() => {
		const spec: Step[] = d?.runbookObject?.spec?.steps ?? [];
		const status = new Map<string, StepStatus>((st.steps ?? []).map((s) => [s.name, s]));
		const out: { name: string; step?: Step; status?: StepStatus }[] = spec.map((s) => ({
			name: s.name,
			step: s,
			status: status.get(s.name)
		}));
		for (const s of st.steps ?? []) if (!spec.some((x) => x.name === s.name)) out.push({ name: s.name, status: s });
		return out;
	});
	const runner = $derived(runsOn(d?.runbook?.runsOn ?? [], o?.spec?.nodeName));
</script>

<svelte:head><title>{name} · Remediations · Kuratio</title></svelte:head>

<p class="crumb"><a href="/remediations">Remediations</a> /</p>
<h1 class="page-title mono">{name}</h1>
{#if namespace}
	<p class="prose-sm muted">
		in namespace <a class="link mono" href="/p/{encodeURIComponent(namespace)}/policy">{namespace}</a>
	</p>
{/if}

<Loading {f}>
	{#if d && o}
		<div class="head">
			<Pill tone={tone('remediation', st.phase)} text={st.phase || 'New'} />
			<Pill tone={tone('risk', o.spec?.risk)} text="{o.spec?.risk} risk" />
			{#if o.spec?.dryRun}<span class="pill">dry run</span>{/if}
			{#if o.spec?.approval}<span class="pill">{approvalText(o.spec.approval, d.approvedBy)}</span>{/if}
			{#if d.runbook}<span class="muted">domain</span> {d.runbook.domain}{/if}
			<Mode mode={d.mode} source={d.modeSource} />
		</div>

		{#if progressing?.message}
			<p class="banner {d.blocked ? 'warn' : st.phase === 'Failed' ? 'bad' : 'info'}">
				<span class="mono">{progressing.reason}</span>: {progressing.message}
			</p>
		{/if}
		{#if d.blocked === 'approval'}
			<!-- Start over when it is replaced: an answer is for the one that was shown. -->
			{#key o.metadata.uid}<Approval {d} onanswer={load} />{/key}
		{/if}
		{#if d.runbookChanged}
			<p class="banner warn">
				The runbook changed after this remediation was created (generation {o.spec?.runbookGeneration} pinned). Kuratio
				skips a remediation whose runbook changed; the steps below are the runbook as it is now.
			</p>
		{/if}

		<div class="grid2">
			<Section title="What and where">
				<dl class="kv">
					<dt>Incident</dt>
					<dd><a class="link mono" href={href('incidents', o.spec?.incidentRef ?? '', namespace)}>{o.spec?.incidentRef}</a>
						{#if d.incidents?.length}<span class="muted">and {d.incidents.length} more</span>{/if}</dd
					>
					<dt>Runbook</dt>
					<dd>
						<a class="link mono" href={href('runbooks', o.spec?.runbookRef ?? '')}>{o.spec?.runbookRef}</a>
						<span class="muted">generation {o.spec?.runbookGeneration}</span>
					</dd>
					<dt>Target</dt>
					<dd>{targetText(o.spec?.target)}</dd>
					{#if o.spec?.nodeName}<dt>Node</dt>
						<dd class="mono">{o.spec.nodeName}</dd>{/if}
					<dt>Runs on</dt>
					<dd>{runner || 'not known: the runbook is gone'}</dd>
				</dl>
			</Section>
			<Section title="Timing">
				<dl class="kv">
					<dt>Created</dt>
					<dd><Time iso={o.metadata.creationTimestamp} /></dd>
					<dt>Started</dt>
					<dd><Time iso={st.startTime} empty="not started" /></dd>
					<dt>Ended</dt>
					<dd><Time iso={st.completionTime} empty="not ended" /></dd>
					<dt>Verifications</dt>
					<dd class="num">
						{st.verificationAttempts ?? 0}{#if d.runbookObject?.spec?.verification?.retries}{' of '}{d.runbookObject
								.spec.verification.retries}{/if}
						{#if st.lastVerificationTime}<span class="muted">, last <Time iso={st.lastVerificationTime} /></span>{/if}
					</dd>
				</dl>
			</Section>
		</div>

		<Section title="Steps" count={steps.length}>
			{#if steps.length}
				<ol class="steps">
					{#each steps as s, i (s.name)}
						<li class="card pad">
							<div class="step-head">
								<span class="muted num">{i + 1}</span>
								<span class="mono">{s.name}</span>
								<Pill tone={tone('step', s.status?.phase)} text={s.status?.phase ?? 'Pending'} />
								{#if s.step?.timeout}<span class="muted">timeout {duration(s.step.timeout)}</span>{/if}
								{#if s.status?.startTime}<span class="muted">started <Time iso={s.status.startTime} /></span>{/if}
								{#if s.status?.completionTime}<span class="muted">ended <Time iso={s.status.completionTime} /></span
									>{/if}
							</div>
							{#if s.step}<ActionView action={s.step.action} />{/if}
							{#if s.step?.preconditions?.length}
								<div class="pre">
									<span class="muted">Runs only if</span>
									{#each s.step.preconditions as p, j (j)}<div><Cel expr={p} /></div>{/each}
								</div>
							{/if}
							{#if s.status?.message}<p class="msg">{s.status.message}</p>{/if}
						</li>
					{/each}
				</ol>
			{:else}
				<p class="muted prose-sm">The runbook is gone and no step has run.</p>
			{/if}
		</Section>

		{#if d.incidents?.length}
			<Section title="Incidents" count={incidents.length} flush>
				<p class="prose-sm shared">
					Their runbooks do the same on the same target, so they share this remediation. After it, each one is checked on
					its own.
				</p>
				<IncidentTable rows={incidents} />
			</Section>
		{:else if d.incident}
			<Section title="Incident" flush><IncidentTable rows={incidents} /></Section>
		{/if}
		<Section title="Conditions"><Conditions conditions={st.conditions} /></Section>
		<Section title="Events" count={d.events.length}><Events events={d.events} error={d.eventsError} /></Section>
		<Yaml yaml={d.yaml} />
	{/if}
</Loading>

<style>
	.head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 8px;
		margin: 8px 0 18px;
		font-size: 13.5px;
	}
	.steps {
		display: flex;
		flex-direction: column;
		gap: 10px;
	}
	.step-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 10px;
		margin-bottom: 8px;
		font-size: 13px;
	}
	.pre {
		margin-top: 8px;
		font-size: 13px;
		display: flex;
		flex-direction: column;
		gap: 4px;
	}
	.shared {
		padding: 0 16px 10px;
	}
	.msg {
		margin-top: 8px;
		font-size: 13px;
		color: var(--ink-2);
	}
</style>
