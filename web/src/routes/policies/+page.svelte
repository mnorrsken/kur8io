<script lang="ts">
	// The Policies in Kuratio Workloads: one for each namespace that Kuratio
	// looks at. The one of a namespace is at /p/<namespace>/policy.
	import { page } from '$app/state';
	import FilterBar from '#lib/components/FilterBar.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import Mode from '#lib/components/Mode.svelte';
	import Pill from '#lib/components/Pill.svelte';
	import Time from '#lib/components/Time.svelte';
	import { api } from '#lib/api.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { applyFilters, type Facet } from '#lib/filter.ts';
	import { qs } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import { repairState } from '#lib/status.ts';
	import type { PolicyRow } from '#lib/types.ts';

	const f = new Fetcher<PolicyRow[]>();
	$effect(() => {
		live.cluster;
		f.run(() => api<PolicyRow[]>('policies'), 'policies');
	});
	const facets: Facet<PolicyRow>[] = [
		{ key: 'namespace', label: 'Namespace', get: (r) => r.name, multi: true },
		{ key: 'mode', label: 'Mode', get: (r) => r.mode ?? 'by domain' },
		{ key: 'repairs', label: 'Repairs', get: (r) => repairState(r)?.text }
	];
	const all = $derived(f.data ?? []);
	const rows = $derived(applyFilters(all, page.url.searchParams, facets, (r) => [r.name, ...r.windows]));
</script>

<svelte:head><title>Policies · Kuratio</title></svelte:head>

{#snippet mode(m?: string)}
	{#if m}<Mode mode={m} />{:else}<span class="muted">by domain</span>{/if}
{/snippet}

<h1 class="page-title">Policies</h1>
<p class="prose-sm intro">
	The namespaces that Kuratio watches: each has a Policy named <span class="mono">default</span>. One that is not here is not
	watched, or you may not see it. The mode in force can be lower than what the Policy asks for, because the platform allows
	less, or because enforce has to wait.
</p>
<Loading {f}>
	{#if all.length}
		<FilterBar rows={all} {facets} shown={rows.length} />
		<div class="card">
			{#if rows.length}
				<div class="scroll-x">
					<table class="table">
						<thead>
							<tr>
								<th>Namespace</th><th>Mode in force</th><th>Asked for</th><th>Repairs</th><th class="r">Most per hour</th><th
									>Maintenance windows</th
								><th class="r">Open incidents</th><th>Since</th>
							</tr>
						</thead>
						<tbody>
							{#each rows as r (r.name)}
								{@const repairs = repairState(r)}
								<tr>
									<td>
										<span class="name"
											><a class="link mono" href="/p/{encodeURIComponent(r.name)}/policy">{r.name}</a>
											{#if !r.ready}<Pill tone="none" text="new" title="Kuratio has not read this Policy yet" />
											{:else if r.ready.status !== 'True'}<Pill tone="warn" text="not valid" title={r.ready.message} />{/if}</span
										>
									</td>
									<td>{@render mode(r.mode)}</td>
									<td>{@render mode(r.asked)}</td>
									<td>{#if repairs}<Pill tone={repairs.tone} text={repairs.text} title={repairs.title} />{/if}</td>
									<td class="r num">{r.maxActionsPerHour ?? 'default'}</td>
									<td class="mono">{r.windows.join(', ')}</td>
									<td class="r num">
										{#if r.open}<a class="link" href="/incidents{qs({ namespace: r.name, state: 'open' })}">{r.open}</a>{/if}
									</td>
									<td><Time iso={r.created} /></td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{:else}
				<p class="muted prose-sm empty">No policies match.</p>
			{/if}
		</div>
	{:else}
		<div class="card">
			<p class="muted prose-sm empty">
				Kuratio watches no namespace that you may see. A namespace joins when it has a Policy named
				<span class="mono">default</span>.
			</p>
		</div>
	{/if}
</Loading>

<style>
	.intro {
		margin: 4px 0 16px;
		max-width: 80ch;
	}
	.name {
		display: inline-flex;
		align-items: center;
		gap: 6px;
	}
	.empty {
		padding: 14px 16px;
	}
</style>
