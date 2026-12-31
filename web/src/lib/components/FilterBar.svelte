<script lang="ts">
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { facetValues, type Facet } from '../filter';
	import MultiSelect from './MultiSelect.svelte';

	let { rows, facets, shown }: { rows: unknown[]; facets: Facet<any>[]; shown: number } = $props();

	function set(key: string, value: string) {
		const u = new URL(page.url.href);
		if (value) u.searchParams.set(key, value);
		else u.searchParams.delete(key);
		goto(u, { replace: true, reset: false });
	}
	const active = $derived(facets.some((f) => page.url.searchParams.get(f.key)) || !!page.url.searchParams.get('q'));
</script>

<div class="bar">
	<input
		type="search"
		placeholder="Search"
		value={page.url.searchParams.get('q') ?? ''}
		oninput={(e) => set('q', e.currentTarget.value)}
	/>
	{#each facets as f (f.key)}
		{#if f.multi}
			<MultiSelect key={f.key} label={f.label} values={facetValues(rows, f)} />
		{:else}
		<label>
			<span class="muted">{f.label}</span>
			<select value={page.url.searchParams.get(f.key) ?? ''} onchange={(e) => set(f.key, e.currentTarget.value)}>
				<option value="">All</option>
				{#each facetValues(rows, f) as v (v.value)}
					<option value={v.value}>{v.value} ({v.count})</option>
				{/each}
			</select>
		</label>
		{/if}
	{/each}
	<span class="muted num count">{shown} of {rows.length}</span>
	{#if active}<a class="link clear" href={page.url.pathname}>Clear</a>{/if}
</div>

<style>
	.bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 10px 14px;
		margin-bottom: 14px;
		font-size: 13px;
	}
	input,
	select {
		height: 32px;
		border: 1px solid var(--hairline);
		border-radius: 7px;
		background: var(--surface);
		padding: 0 10px;
	}
	input {
		width: 220px;
	}
	label {
		display: inline-flex;
		align-items: center;
		gap: 6px;
	}
	.count {
		margin-left: auto;
	}
</style>
