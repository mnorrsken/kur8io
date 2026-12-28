<script lang="ts">
	import { page } from '$app/state';
	import CheckTable from '#lib/components/CheckTable.svelte';
	import FilterBar from '#lib/components/FilterBar.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import { api } from '#lib/api.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { applyFilters, type Facet } from '#lib/filter.ts';
	import { live } from '#lib/live.svelte.ts';
	import type { CheckRow } from '#lib/types.ts';

	const f = new Fetcher<CheckRow[]>();
	$effect(() => {
		live.cluster;
		f.run(() => api<CheckRow[]>('checks'), 'checks');
	});
	const facets: Facet<CheckRow>[] = [
		{ key: 'severity', label: 'Severity', get: (r) => r.severity },
		{ key: 'domain', label: 'Domain', get: (r) => r.domain },
		{ key: 'source', label: 'Source', get: (r) => r.source },
		{ key: 'result', label: 'Last result', get: (r) => r.lastResult }
	];
	const rows = $derived(applyFilters(f.data ?? [], page.url.searchParams, facets, (r) => [r.name, r.probe]));
</script>

<svelte:head><title>Checks · Kuratio</title></svelte:head>

<h1 class="page-title">Checks</h1>
<p class="prose-sm intro">What Kuratio watches, from which source, and how often.</p>
<Loading {f}>
	<FilterBar rows={f.data ?? []} {facets} shown={rows.length} />
	<div class="card"><CheckTable {rows} empty="No checks match." /></div>
</Loading>

<style>
	.intro {
		margin: 4px 0 16px;
	}
</style>
