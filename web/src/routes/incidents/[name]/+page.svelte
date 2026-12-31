<script lang="ts">
	import { page } from '$app/state';
	import BlockedBanner from '#lib/components/BlockedBanner.svelte';
	import Conditions from '#lib/components/Conditions.svelte';
	import Events from '#lib/components/Events.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import Mode from '#lib/components/Mode.svelte';
	import NextBanner from '#lib/components/NextBanner.svelte';
	import Pill from '#lib/components/Pill.svelte';
	import RemediationTable from '#lib/components/RemediationTable.svelte';
	import RunbookTable from '#lib/components/RunbookTable.svelte';
	import Section from '#lib/components/Section.svelte';
	import Time from '#lib/components/Time.svelte';
	import Yaml from '#lib/components/Yaml.svelte';
	import { api } from '#lib/api.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { datetime, href, targetText } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import { namespaceOf, objectPath } from '#lib/namespace.ts';
	import { maintenanceReason, tone, undiagnosedText } from '#lib/status.ts';
	import type { Detail, IncidentObject } from '#lib/types.ts';

	const name = $derived(page.params.name ?? '');
	const namespace = $derived(namespaceOf(page.url.pathname));
	const f = new Fetcher<Detail<IncidentObject>>();
	$effect(() => {
		live.cluster;
		const n = objectPath('incidents', name, namespace);
		f.run(() => api<Detail<IncidentObject>>(n), n);
	});
	const d = $derived(f.data);
	const o = $derived(d?.object);
	const st = $derived(o?.status ?? {});
	const current = $derived(d?.remediations?.find((r) => r.name === st.remediationRef));
	const others = $derived((d?.runbooks ?? []).filter((r) => r.name !== d?.runbook?.name));

	function prettyJSON(s?: string): string {
		if (!s) return '';
		try {
			return JSON.stringify(JSON.parse(s), null, 2);
		} catch {
			return s;
		}
	}
</script>

<svelte:head><title>{name} · Incidents · Kuratio</title></svelte:head>

<p class="crumb"><a href="/incidents">Incidents</a> /</p>
<h1 class="page-title mono">{name}</h1>
{#if namespace}
	<p class="prose-sm muted">
		in namespace <a class="link mono" href="/p/{encodeURIComponent(namespace)}/policy">{namespace}</a>
	</p>
{/if}

<Loading {f}>
	{#if d && o}
		<div class="head">
			<Pill tone={tone('incident', st.phase)} text={st.phase || 'New'} />
			{#if st.severity}<Pill tone={tone('severity', st.severity)} text={st.severity} />{/if}
			<span class="pill">fault {st.faultPresent ? 'present' : 'gone'}</span>
			<span class="muted">domain</span>
			{o.spec?.domain}
			<Mode mode={d.mode} source={d.modeSource} />
		</div>
		{#if d.checkDescription}<p class="about">{d.checkDescription}</p>{/if}

		{#if st.phase === 'Undiagnosed'}
			<p class="banner bad">
				Needs a human. <span class="mono">{st.undiagnosedReason}</span>: {undiagnosedText(st)}
			</p>
		{:else if st.phase === 'Diagnosed' && !st.remediationRef && d.runbook}
			<NextBanner next={d.runbook.next} lead="What happens next" paused={d.paused} />
		{:else if current && st.phase !== 'Resolved'}
			<BlockedBanner row={current} />
		{/if}
		{#if current && current.incident !== name && st.phase !== 'Resolved'}
			<p class="banner info">
				Shares the remediation of <a class="link mono" href={href('incidents', current.incident, namespace)}>{current.incident}</a>,
				which does the same on the same target.
			</p>
		{/if}

		<div class="grid2">
			<Section title="Fault">
				<dl class="kv">
					<dt>Target</dt>
					<dd>{targetText(o.spec?.target)}</dd>
					{#if o.spec?.nodeName}<dt>Node</dt>
						<dd>
							<span class="mono">{o.spec.nodeName}</span>
							{#if d.maintenance}
								<span class="muted" title="Kuratio opens no new incident on a node in maintenance">
									in maintenance ({maintenanceReason(d.maintenance.reason)}{#if d.maintenance.untilTime}, until <Time
											iso={d.maintenance.untilTime}
										/>{/if})
								</span>
							{/if}
						</dd>{/if}
					<dt>Check</dt>
					<dd><a class="link mono" href={href('checks', o.spec?.checkRef ?? '')}>{o.spec?.checkRef}</a></dd>
					<dt>First seen</dt>
					<dd><Time iso={st.firstSeenTime} /></dd>
					{#if st.faultStartTime}<dt>Fault began</dt>
						<dd><Time iso={st.faultStartTime} /> <span class="muted">as the node agent saw it</span></dd>{/if}
					<dt>Fault since</dt>
					<dd><Time iso={st.faultSince} empty="not in a run of faults now" /></dd>
					<dt>Last seen</dt>
					<dd><Time iso={st.lastSeenTime} /></dd>
					<dt>Last checked</dt>
					<dd><Time iso={st.lastCheckedTime} /></dd>
					{#if st.resolvedTime}<dt>Resolved</dt>
						<dd><Time iso={st.resolvedTime} /></dd>{/if}
					{#if st.reopenCount}<dt>Reopened</dt>
						<dd class="num">{st.reopenCount} times in a row</dd>{/if}
					{#if d.group && d.group.count > 1}<dt>Began together with</dt>
						<dd>
							<a class="link" href={href('groups', d.group.name)}
								>{d.group.count - 1} other {d.group.count === 2 ? 'incident' : 'incidents'}</a
							>
						</dd>{/if}
					<dt>Fingerprint</dt>
					<dd class="mono muted">{o.spec?.fingerprint}</dd>
				</dl>
			</Section>

			<Section title="Evidence" count={st.evidence?.length ?? 0}>
				{#if st.evidence?.length}
					<dl class="kv">
						{#each st.evidence as e (e.name)}
							<dt class="mono">{e.name}</dt>
							<dd class="mono">{e.value}</dd>
						{/each}
					</dl>
				{:else}
					<p class="muted prose-sm">The check captured no evidence.</p>
				{/if}
				<h3 class="sub">Diagnosis</h3>
				{#if st.diagnosis}
					<dl class="kv">
						<dt>Diagnosis</dt>
						<dd class="mono">{st.diagnosis.name}</dd>
						<dt>Runbook</dt>
						<dd><a class="link mono" href={href('runbooks', st.diagnosis.runbookRef)}>{st.diagnosis.runbookRef}</a></dd>
					</dl>
				{:else}
					<p class="muted prose-sm">No diagnosis yet.</p>
				{/if}
			</Section>
		</div>

		<Section title="Remediations" count={d.remediations?.length ?? 0} flush>
			<RemediationTable rows={d.remediations ?? []} empty="No remediation for this incident." />
		</Section>

		{#if d.runbook}
			<Section title="Runbook in use" flush>
				<RunbookTable rows={[d.runbook]} />
			</Section>
		{/if}
		{#if others.length}
			<Section title="Other runbooks for this check" count={others.length} flush>
				<RunbookTable rows={others} />
			</Section>
		{/if}

		<Section title="History" count={st.history?.length ?? 0}>
			{#if st.history?.length}
				<ol class="timeline">
					{#each st.history as h, i (i)}
						<li>
							<Pill tone={tone('incident', h.phase)} text={h.phase} />
							<time title={datetime(h.time)}>{datetime(h.time)}</time>
							{#if h.message}<span class="ink2">{h.message}</span>{/if}
						</li>
					{/each}
				</ol>
			{:else}
				<p class="muted prose-sm">No phase changes recorded.</p>
			{/if}
		</Section>

		{#if st.bundle}
			<Section title="Evidence bundle">
				<p class="prose-sm">Collected <Time iso={st.bundle.collectedTime} /> for the latest Undiagnosed episode.</p>
				{#if st.bundle.errors?.length}
					<ul class="errors">
						{#each st.bundle.errors as e, i (i)}<li class="banner warn">{e}</li>{/each}
					</ul>
				{/if}
				{#if st.bundle.target}
					<h3 class="sub">Target</h3>
					<pre class="block">{prettyJSON(st.bundle.target)}</pre>
				{/if}
				{#if st.bundle.events?.length}
					<h3 class="sub">Events about the target</h3>
					<Events
						events={st.bundle.events.map((e) => ({
							time: e.time ?? '',
							type: e.type ?? '',
							reason: e.reason ?? '',
							message: e.message ?? '',
							count: e.count ?? 1,
							source: e.source
						}))}
					/>
				{/if}
				<h3 class="sub">Runbooks of the domain that name the check</h3>
				{#if st.bundle.runbooks?.length}
					<p>
						{#each st.bundle.runbooks as r, i (r)}{#if i > 0}, {/if}<a class="link mono" href={href('runbooks', r)}>{r}</a>{/each}
					</p>
				{:else}
					<p class="muted prose-sm">None.</p>
				{/if}
			</Section>
		{/if}

		{#if st.notification}
			<Section title="Notification">
				<dl class="kv">
					<dt>About</dt>
					<dd>
						{#if st.notification.remediation}
							remediation <a class="link mono" href={href('remediations', st.notification.remediation, namespace)}
								>{st.notification.remediation}</a
							> held by the safety gate
						{:else}
							incident is Undiagnosed
						{/if}
					</dd>
					<dt>Since</dt>
					<dd><Time iso={st.notification.since} /></dd>
					<dt>Webhook sent</dt>
					<dd><Time iso={st.notification.webhookSentTime} empty="not sent" /></dd>
					<dt>Alert sent</dt>
					<dd><Time iso={st.notification.alertSentTime} empty="not sent" /></dd>
					{#if st.notification.group}<dt>Group in it</dt>
						<dd class="mono">{st.notification.group}</dd>{/if}
					{#if st.notification.endTime}<dt>Over</dt>
						<dd><Time iso={st.notification.endTime} /></dd>{/if}
					{#if st.notification.lastError}<dt>Last error</dt>
						<dd class="mono">{st.notification.lastError}</dd>{/if}
				</dl>
			</Section>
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
	.sub {
		font-size: 12px;
		font-weight: 600;
		color: var(--muted);
		margin: 16px 0 8px;
	}
	.timeline {
		display: flex;
		flex-direction: column;
		gap: 8px;
		font-size: 13px;
	}
	.timeline li {
		display: flex;
		flex-wrap: wrap;
		gap: 10px;
		align-items: center;
	}
	.timeline time {
		color: var(--muted);
		font-variant-numeric: tabular-nums;
	}
	.errors {
		display: flex;
		flex-direction: column;
		gap: 6px;
		margin: 8px 0;
	}
</style>
