<script lang="ts">
	import { page } from '$app/state';
	import FilterBar from '#lib/components/FilterBar.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import Pill from '#lib/components/Pill.svelte';
	import { api } from '#lib/api.ts';
	import { app } from '#lib/app.svelte.ts';
	import { availableHelp, catalogHref } from '#lib/catalog.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { applyFilters, type Facet } from '#lib/filter.ts';
	import { live } from '#lib/live.svelte.ts';
	import { tone } from '#lib/status.ts';
	import type { Catalog, CatalogEntry } from '#lib/types.ts';

	const f = new Fetcher<Catalog>();
	$effect(() => {
		live.cluster;
		f.run(() => api<Catalog>('catalog'), 'catalog');
	});
	const facets: Facet<CatalogEntry>[] = [
		{ key: 'kind', label: 'Kind', get: (r) => r.kind },
		{ key: 'from', label: 'From', get: (r) => r.from },
		{ key: 'risk', label: 'Risk', get: (r) => r.risk },
		{ key: 'used', label: 'Used', get: (r) => (r.checks.length + r.runbooks.length ? 'yes' : 'no') }
	];
	const entries = $derived(f.data?.entries ?? []);
	const rows = $derived(
		applyFilters(entries, page.url.searchParams, facets, (r) => [
			r.name,
			r.from,
			r.description,
			...r.params.map((p) => p.name),
			...r.results.map((x) => x.name)
		])
	);
</script>

<svelte:head><title>Catalog · Kuratio</title></svelte:head>

<h1 class="page-title">Catalog</h1>
<p class="prose-sm intro">
	{#if app.workloads}
		What the shared checks and runbooks can be built from: where a check can look (sources), and what a runbook can do
		(actions). It is less than in Kuratio for the cluster. Teams cannot write their own yet.
	{:else}
		What checks and runbooks can be built from: where a check can look (sources and probes), and what a runbook can do
		(actions).
	{/if}
	Search also looks at the names of parameters and results.
	{#if f.data?.version}The texts are those of Kuratio {f.data.version}; the cluster may run another version.{/if}
</p>
<Loading {f}>
	<FilterBar rows={entries} {facets} shown={rows.length} />
	<div class="card">
		{#if rows.length}
			<div class="scroll-x">
				<table class="table">
					<thead>
						<tr><th>Name</th><th>Kind</th><th>From</th><th>What it does</th><th>Runs in</th><th>Least risk</th><th class="r">Used by</th></tr>
					</thead>
					<tbody>
						{#each rows as r (catalogHref(r))}
							{@const a = availableHelp(r.available, r.from)}
							<tr>
								<td><a class="link mono" href={catalogHref(r)}>{r.name}</a></td>
								<td>{r.kind}</td>
								<td>
									<span class="from"
										>{r.from}{#if a && r.available !== 'yes'}<Pill tone={a.tone} text={a.short} title={a.text} />{/if}</span
									>
								</td>
								<td class="text">{r.description || 'Not in this catalog: only the cluster knows it.'}</td>
								<td class="runs">{r.runsIn.join(' or ')}</td>
								<td>{#if r.risk}<Pill tone={tone('risk', r.risk)} text={r.risk} />{/if}</td>
								<td class="r num">{r.checks.length + r.runbooks.length || ''}</td>
							</tr>
						{/each}
					</tbody>
				</table>
			</div>
		{:else}
			<p class="muted prose-sm empty">Nothing matches.</p>
		{/if}
	</div>
</Loading>

<style>
	.intro {
		margin: 4px 0 16px;
		max-width: 80ch;
	}
	.from {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
	}
	.text {
		min-width: 260px;
	}
	.runs {
		white-space: nowrap;
	}
	.empty {
		padding: 14px 16px;
	}
</style>
