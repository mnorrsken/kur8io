<script lang="ts">
	import { page } from '$app/state';
	import FilterBar from '#lib/components/FilterBar.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import RemediationTable from '#lib/components/RemediationTable.svelte';
	import { api } from '#lib/api.ts';
	import { app } from '#lib/app.svelte.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { applyFilters, type Facet } from '#lib/filter.ts';
	import { targetText } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import type { RemediationRow } from '#lib/types.ts';

	const f = new Fetcher<RemediationRow[]>();
	$effect(() => {
		live.cluster;
		f.run(() => api<RemediationRow[]>('remediations'), 'remediations');
	});
	const facets: Facet<RemediationRow>[] = [
		...(app.workloads ? [{ key: 'namespace', label: 'Namespace', get: (r: RemediationRow) => r.namespace, multi: true }] : []),
		{ key: 'phase', label: 'Phase', get: (r) => r.phase },
		{ key: 'risk', label: 'Risk', get: (r) => r.risk },
		{ key: 'domain', label: 'Domain', get: (r) => r.domain },
		...(app.workloads ? [] : [{ key: 'node', label: 'Node', get: (r: RemediationRow) => r.node }])
	];
	const rows = $derived(
		applyFilters(f.data ?? [], page.url.searchParams, facets, (r) => [
			r.name,
			r.incident,
			...(r.joined ?? []),
			r.runbook,
			targetText(r.target)
		])
	);
</script>

<svelte:head><title>Remediations · Kuratio</title></svelte:head>

<h1 class="page-title">Remediations</h1>
<p class="prose-sm intro">Each run of a runbook for an incident, newest first.</p>
<Loading {f}>
	<FilterBar rows={f.data ?? []} {facets} shown={rows.length} />
	<div class="card"><RemediationTable {rows} empty="No remediations match." /></div>
</Loading>

<style>
	.intro {
		margin: 4px 0 16px;
	}
</style>
