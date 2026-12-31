<script lang="ts">
	import { page } from '$app/state';
	import FilterBar from '#lib/components/FilterBar.svelte';
	import IncidentTable from '#lib/components/IncidentTable.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import { api } from '#lib/api.ts';
	import { app } from '#lib/app.svelte.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { applyFilters, type Facet } from '#lib/filter.ts';
	import { targetText } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import type { IncidentRow } from '#lib/types.ts';

	const f = new Fetcher<IncidentRow[]>();
	$effect(() => {
		live.cluster;
		f.run(() => api<IncidentRow[]>('incidents'), 'incidents');
	});
	const facets: Facet<IncidentRow>[] = [
		...(app.workloads ? [{ key: 'namespace', label: 'Namespace', get: (r: IncidentRow) => r.namespace, multi: true }] : []),
		{ key: 'state', label: 'State', get: (r) => (r.phase === 'Resolved' ? 'resolved' : 'open') },
		{ key: 'severity', label: 'Severity', get: (r) => r.severity },
		{ key: 'phase', label: 'Phase', get: (r) => r.phase },
		{ key: 'domain', label: 'Domain', get: (r) => r.domain },
		...(app.workloads ? [] : [{ key: 'node', label: 'Node', get: (r: IncidentRow) => r.node }])
	];
	const rows = $derived(
		applyFilters(f.data ?? [], page.url.searchParams, facets, (r) => [
			r.name,
			r.check,
			r.diagnosis,
			r.runbook,
			targetText(r.target)
		])
	);
</script>

<svelte:head><title>Incidents · Kuratio</title></svelte:head>

<h1 class="page-title">Incidents</h1>
<p class="prose-sm intro">One incident per fault and target. Open incidents come first, the most severe on top.</p>
<Loading {f}>
	<FilterBar rows={f.data ?? []} {facets} shown={rows.length} />
	<div class="card"><IncidentTable {rows} empty="No incidents match." /></div>
</Loading>

<style>
	.intro {
		margin: 4px 0 16px;
	}
</style>
