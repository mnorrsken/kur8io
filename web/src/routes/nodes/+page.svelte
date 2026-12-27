<script lang="ts">
	import { page } from '$app/state';
	import FilterBar from '#lib/components/FilterBar.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import Pill from '#lib/components/Pill.svelte';
	import Time from '#lib/components/Time.svelte';
	import { api } from '#lib/api.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { applyFilters, type Facet } from '#lib/filter.ts';
	import { href } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import { nodeState } from '#lib/status.ts';
	import type { NodeRow } from '#lib/types.ts';

	const f = new Fetcher<NodeRow[]>();
	$effect(() => {
		live.cluster;
		f.run(() => api<NodeRow[]>('nodes'), 'nodes');
	});
	const facets: Facet<NodeRow>[] = [{ key: 'state', label: 'State', get: (r) => nodeState(r).text }];
	const rows = $derived(applyFilters(f.data ?? [], page.url.searchParams, facets, (r) => [r.name]));
</script>

<svelte:head><title>Nodes · Kuratio</title></svelte:head>

<h1 class="page-title">Nodes</h1>
<p class="prose-sm intro">
	What the checks that Kuratio's node agents run last saw on each node. An agent reports when a result changes, and else
	every 5 minutes. After 15 minutes without a report nobody knows how the node is.
</p>
<Loading {f}>
	{#if f.data?.length}
		<FilterBar rows={f.data} {facets} shown={rows.length} />
	{/if}
	<div class="card">
		{#if rows.length}
			<div class="scroll-x">
				<table class="table">
					<thead>
						<tr>
							<th>Node</th><th>State</th><th class="r">Checks</th><th class="r">Faults</th><th class="r">No answer</th><th
								class="r">Open incidents</th
							><th>Reported</th>
						</tr>
					</thead>
					<tbody>
						{#each rows as r (r.name)}
							{@const state = nodeState(r)}
							<tr>
								<td><a class="link mono" href={href('nodes', r.name)}>{r.name}</a></td>
								<td><Pill tone={state.tone} text={state.text} /></td>
								<td class="r num">{r.stale ? '' : r.checks}</td>
								<td class="r num">{r.stale ? '' : r.faults || ''}</td>
								<td class="r num">{r.stale ? '' : r.errors || ''}</td>
								<td class="r num">{r.openIncidents || ''}</td>
								<td><Time iso={r.reported} empty="never" /></td>
							</tr>
						{/each}
					</tbody>
				</table>
			</div>
		{:else}
			<p class="muted prose-sm empty">
				{f.data?.length ? 'No nodes match.' : 'No reports. Kuratio makes them from v0.18.0 on, with its node agent.'}
			</p>
		{/if}
	</div>
</Loading>

<style>
	.intro {
		margin: 4px 0 16px;
	}
	.empty {
		padding: 14px 16px;
	}
</style>
