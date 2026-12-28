<script lang="ts">
	import { page } from '$app/state';
	import FilterBar from '#lib/components/FilterBar.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import RunbookTable from '#lib/components/RunbookTable.svelte';
	import { api } from '#lib/api.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { applyFilters, type Facet } from '#lib/filter.ts';
	import { live } from '#lib/live.svelte.ts';
	import type { RunbookRow } from '#lib/types.ts';

	const f = new Fetcher<RunbookRow[]>();
	$effect(() => {
		live.cluster;
		f.run(() => api<RunbookRow[]>('runbooks'), 'runbooks');
	});
	const facets: Facet<RunbookRow>[] = [
		{ key: 'domain', label: 'Domain', get: (r) => r.domain },
		{ key: 'risk', label: 'Risk', get: (r) => r.risk }
	];
	const rows = $derived(
		applyFilters(f.data ?? [], page.url.searchParams, facets, (r) => [r.name, r.diagnosis, ...r.checks, ...r.actions])
	);
</script>

<svelte:head><title>Runbooks · Kuratio</title></svelte:head>

<h1 class="page-title">Runbooks</h1>
<p class="prose-sm intro">A diagnosis for one or more checks, and the steps that fix it.</p>
<Loading {f}>
	<FilterBar rows={f.data ?? []} {facets} shown={rows.length} />
	<div class="card"><RunbookTable {rows} empty="No runbooks match." /></div>
</Loading>

<style>
	.intro {
		margin: 4px 0 16px;
	}
</style>
