<script lang="ts">
	import { page } from '$app/state';
	import Cel from '#lib/components/Cel.svelte';
	import Conditions from '#lib/components/Conditions.svelte';
	import EditLink from '#lib/components/EditLink.svelte';
	import Events from '#lib/components/Events.svelte';
	import IncidentTable from '#lib/components/IncidentTable.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import Mode from '#lib/components/Mode.svelte';
	import NodeResultTable from '#lib/components/NodeResultTable.svelte';
	import Pill from '#lib/components/Pill.svelte';
	import RunbookTable from '#lib/components/RunbookTable.svelte';
	import Section from '#lib/components/Section.svelte';
	import Time from '#lib/components/Time.svelte';
	import Value from '#lib/components/Value.svelte';
	import Yaml from '#lib/components/Yaml.svelte';
	import RuleNamespaces from '#lib/components/RuleNamespaces.svelte';
	import { api } from '#lib/api.ts';
	import { app } from '#lib/app.svelte.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { duration } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import { nodesText, tone } from '#lib/status.ts';
	import type { CheckObject, Detail } from '#lib/types.ts';

	const name = $derived(page.params.name ?? '');
	const f = new Fetcher<Detail<CheckObject>>();
	$effect(() => {
		live.cluster;
		const n = name;
		f.run(() => api<Detail<CheckObject>>('checks/' + encodeURIComponent(n)), n);
	});
	const d = $derived(f.data);
	const o = $derived(d?.object);
	const spec = $derived(o?.spec ?? {});
	const st = $derived(o?.status ?? {});
	const ready = $derived(st.conditions?.find((c) => c.type === 'Ready'));
	// Source parameters sit under the type's own key (node for Node).
	const source = $derived.by(() => {
		const s = spec.source ?? {};
		const own = s.type ? s.type.charAt(0).toLowerCase() + s.type.slice(1) : '';
		const rest = Object.fromEntries(Object.entries(s).filter(([k]) => k !== 'type'));
		return Object.keys(rest).length === 1 && own in rest ? rest[own] : rest;
	});
	const open = $derived((d?.incidents ?? []).filter((i) => i.phase !== 'Resolved'));
</script>

<svelte:head><title>{name} · Checks · Kuratio</title></svelte:head>

<p class="crumb"><a href="/checks">Checks</a> /</p>
<h1 class="page-title mono">{name}</h1>

<Loading {f}>
	{#if d && o}
		<div class="head">
			{#if spec.severity}<Pill tone={tone('severity', spec.severity)} text={spec.severity} />{/if}
			{#if d.check?.lastResult}<Pill
					tone={tone('result', d.check.lastResult)}
					text="last result {d.check.lastResult}{d.check.nodes ? ' ' + nodesText(d.check.nodes) : ''}"
				/>{/if}
			{#if ready}<Pill tone={tone('condition', ready.status)} text={ready.status === 'True' ? 'ready' : 'not ready'} />{/if}
			<span class="muted">domain</span>
			{spec.domain}
			<Mode mode={d.mode} source={d.modeSource} />
			<EditLink resource="checks" {name} />
		</div>
		{#if spec.description}<p class="about">{spec.description}</p>{/if}
		{#if ready && ready.status !== 'True'}
			<p class="banner bad"><span class="mono">{ready.reason}</span>: {ready.message}</p>
		{/if}

		<div class="grid2">
			<Section title="Source">
				<dl class="kv">
					<dt>Type</dt>
					<dd>{spec.source?.type ?? '—'}</dd>
				</dl>
				<div class="src"><Value value={source} cel={['where', 'nodeName']} /></div>
			</Section>
			<Section title="Schedule">
				<dl class="kv">
					<dt>Every</dt>
					<dd>{duration(spec.interval) || 'default'}</dd>
					<dt>Fault for</dt>
					<dd>{spec.for ? duration(spec.for) + ' before it counts' : 'counts at once'}</dd>
					<dt>Last run</dt>
					<dd>
						{#if d.check?.nodes}<span class="muted">see the nodes below</span>{:else}<Time iso={st.lastRunTime} />{/if}
					</dd>
					<dt>Generation</dt>
					<dd class="num">
						{o.metadata.generation ?? '—'}
						{#if st.observedGeneration && st.observedGeneration !== o.metadata.generation}
							<span class="muted">(controller has seen {st.observedGeneration})</span>
						{/if}
					</dd>
				</dl>
			</Section>
		</div>

		<Section title="Fault when">
			<p><Cel expr={spec.faultWhen} /></p>
			{#if spec.variables?.length}
				<h3 class="sub">Variables it uses</h3>
				<dl class="kv">
					{#each spec.variables as v (v.name)}
						<dt class="mono">{v.name}</dt>
						<dd><Cel expr={v.expression} /></dd>
					{/each}
				</dl>
			{/if}
			{#if spec.evidence?.length}
				<h3 class="sub">Evidence it captures</h3>
				<dl class="kv">
					{#each spec.evidence as e (e.name)}
						<dt class="mono">{e.name}</dt>
						<dd><Cel expr={e.expression} /></dd>
					{/each}
				</dl>
			{/if}
		</Section>

		{#if d.check?.nodes}
			<Section title="On the nodes" count={d.results?.length ?? 0} flush>
				<p class="muted prose-sm note">
					What the last run saw on each node. The node agents report a change within seconds, and else every 5 minutes.
				</p>
				<NodeResultTable rows={d.results ?? []} by="node" empty="" />
			</Section>
		{/if}
		{#if app.workloads}<RuleNamespaces rows={d.namespaces ?? []} />{/if}
		<Section title="Runbooks that name this check" count={d.runbooks?.length ?? 0} flush>
			<RunbookTable
				rows={d.runbooks ?? []}
				empty="No runbook names this check: its incidents become Undiagnosed and go to a human."
			/>
		</Section>
		<Section title="Open incidents" count={open.length} flush>
			<IncidentTable rows={open} empty="No open incidents from this check." />
		</Section>
		<Section title="Conditions"><Conditions conditions={st.conditions} /></Section>
		{#if !app.workloads}
			<Section title="Events" count={d.events.length}><Events events={d.events} error={d.eventsError} /></Section>
		{/if}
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
	.note {
		padding: 4px 16px 8px;
	}
	.src {
		margin-top: 10px;
	}
	.sub {
		font-size: 12px;
		font-weight: 600;
		color: var(--muted);
		margin: 16px 0 8px;
	}
</style>
