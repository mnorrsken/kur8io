<script lang="ts">
	import { page } from '$app/state';
	import IncidentTable from '#lib/components/IncidentTable.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import NodeResultTable from '#lib/components/NodeResultTable.svelte';
	import Pill from '#lib/components/Pill.svelte';
	import Section from '#lib/components/Section.svelte';
	import Time from '#lib/components/Time.svelte';
	import Yaml from '#lib/components/Yaml.svelte';
	import { api } from '#lib/api.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { live } from '#lib/live.svelte.ts';
	import { maintenanceReason, nodeState } from '#lib/status.ts';
	import type { Detail } from '#lib/types.ts';

	const name = $derived(page.params.name ?? '');
	const f = new Fetcher<Detail>();
	$effect(() => {
		live.cluster;
		const n = name;
		f.run(() => api<Detail>('nodes/' + encodeURIComponent(n)), n);
	});
	const d = $derived(f.data);
	const n = $derived(d?.node);
	const state = $derived(n ? nodeState(n) : undefined);
</script>

<svelte:head><title>{name} · Nodes · Kuratio</title></svelte:head>

<p class="crumb"><a href="/nodes">Nodes</a> /</p>
<h1 class="page-title mono">{name}</h1>

<Loading {f}>
	{#if d && n && state}
		<div class="head">
			<Pill tone={state.tone} text={state.text} />
			{#if d.maintenance}<Pill tone="none" text="in maintenance: {maintenanceReason(d.maintenance.reason)}" />{/if}
			<span class="muted">reported</span>
			<Time iso={n.reported} empty="never" />
		</div>
		{#if n.stale}
			<p class="banner warn">
				The node agent has not reported for more than 15 minutes, so nobody knows how the node is now. The agent or the node
				may be down, or it cannot reach the API server.
			</p>
		{/if}

		<Section title="Open incidents" count={d.incidents?.length ?? 0} flush>
			<IncidentTable rows={d.incidents ?? []} empty="No open incidents on this node." />
		</Section>
		<Section title="What the checks see" count={d.results?.length ?? 0} flush>
			<p class="muted prose-sm note">
				The result of the last run. A fault becomes an incident that Kuratio acts on when it lasts as long as the check
				asks for.
			</p>
			<NodeResultTable rows={d.results ?? []} by="check" empty="No check has a result on this node." />
		</Section>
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
</style>
