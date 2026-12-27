<script lang="ts">
	import { page } from '$app/state';
	import FilterBar from '#lib/components/FilterBar.svelte';
	import GroupTable from '#lib/components/GroupTable.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import { api } from '#lib/api.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { applyFilters, type Facet } from '#lib/filter.ts';
	import { targetText } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import type { GroupRow } from '#lib/types.ts';

	const f = new Fetcher<GroupRow[]>();
	$effect(() => {
		live.cluster;
		f.run(() => api<GroupRow[]>('groups'), 'groups');
	});
	const facets: Facet<GroupRow>[] = [
		{ key: 'faults', label: 'Faults', get: (r) => (r.end ? 'all gone' : 'present') },
		{ key: 'severity', label: 'Severity', get: (r) => r.severity }
	];
	const rows = $derived(
		applyFilters(f.data ?? [], page.url.searchParams, facets, (r) => [
			r.name,
			r.firstCheck,
			targetText(r.firstTarget),
			...r.domains
		])
	);
</script>

<svelte:head><title>Incident groups · Kuratio</title></svelte:head>

<h1 class="page-title">Incident groups</h1>
<p class="prose-sm intro">
	Incidents whose faults began at about the same time, so they may have one cause. Kuratio only looks at the time: seen
	first does not mean that it is the cause.
</p>
<Loading {f}>
	{#if f.data?.length}
		<FilterBar rows={f.data} {facets} shown={rows.length} />
	{/if}
	<div class="card">
		<GroupTable {rows} empty={f.data?.length ? 'No groups match.' : 'No groups. Kuratio makes them from v0.17.0 on.'} />
	</div>
</Loading>

<style>
	.intro {
		margin: 4px 0 16px;
	}
</style>
