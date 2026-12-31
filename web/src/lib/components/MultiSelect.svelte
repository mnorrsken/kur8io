<script lang="ts">
	// A filter that takes more than one value, kept in the URL.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';

	let { key, label, values }: { key: string; label: string; values: { value: string; count?: number }[] } = $props();
	const chosen = $derived(page.url.searchParams.getAll(key));
	const text = $derived(chosen.length === 0 ? 'All' : chosen.length <= 2 ? chosen.join(', ') : `${chosen.length} chosen`);

	function toggle(value: string) {
		const u = new URL(page.url.href);
		u.searchParams.delete(key);
		for (const v of chosen.includes(value) ? chosen.filter((c) => c !== value) : [...chosen, value])
			u.searchParams.append(key, v);
		goto(u, { replace: true, reset: false });
	}
	// One that is chosen but has no row now can still be taken away.
	const shown = $derived([
		...values,
		...chosen.filter((c) => !values.some((v) => v.value === c)).map((value) => ({ value, count: 0 }))
	]);
</script>

<details class="multi">
	<summary><span class="muted">{label}</span> {text}</summary>
	<div class="card list" role="group" aria-label={label}>
		{#each shown as v (v.value)}
			<label>
				<input type="checkbox" checked={chosen.includes(v.value)} onchange={() => toggle(v.value)} />
				<span class="mono">{v.value}</span>
				{#if v.count !== undefined}<span class="muted num">({v.count})</span>{/if}
			</label>
		{:else}
			<span class="muted">None</span>
		{/each}
	</div>
</details>

<style>
	.multi {
		position: relative;
		font-size: 13px;
	}
	summary {
		height: 32px;
		display: inline-flex;
		align-items: center;
		gap: 6px;
		padding: 0 10px;
		border: 1px solid var(--hairline);
		border-radius: 7px;
		background: var(--surface);
		cursor: pointer;
	}
	.list {
		position: absolute;
		z-index: 10;
		top: 36px;
		left: 0;
		min-width: 220px;
		max-height: 320px;
		overflow: auto;
		display: flex;
		flex-direction: column;
		gap: 6px;
		padding: 10px 12px;
	}
	label {
		display: flex;
		align-items: center;
		gap: 7px;
	}
</style>
