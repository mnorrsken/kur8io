<script lang="ts">
	// Renders any JSON value as nested key/value lists, so fields the UI
	// has no special view for still show.
	import Cel from './Cel.svelte';
	import Value from './Value.svelte';

	// cel: the names of fields that hold a CEL expression.
	let { value, cel = [] }: { value: unknown; cel?: string[] } = $props();

	function isObj(v: unknown): v is Record<string, unknown> {
		return typeof v === 'object' && v !== null && !Array.isArray(v);
	}
	const scalar = (v: unknown) => v === null || typeof v !== 'object';
</script>

{#if scalar(value)}
	<span class="mono">{value === null || value === undefined ? '—' : String(value)}</span>
{:else if Array.isArray(value)}
	{#if value.length === 0}
		<span class="muted">none</span>
	{:else if value.every(scalar)}
		<span class="mono">{value.map(String).join(', ')}</span>
	{:else}
		<ol>
			{#each value as v, i (i)}<li><Value value={v} {cel} /></li>{/each}
		</ol>
	{/if}
{:else if isObj(value)}
	{#if Object.keys(value).length === 0}
		<span class="muted">empty</span>
	{:else}
		<dl class="kv">
			{#each Object.entries(value) as [k, v] (k)}
				<dt>{k}</dt>
				<dd>{#if typeof v === 'string' && cel.includes(k)}<Cel expr={v} />{:else}<Value value={v} {cel} />{/if}</dd>
			{/each}
		</dl>
	{/if}
{/if}

<style>
	ol {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}
	ol > li {
		border-left: 2px solid var(--hairline);
		padding-left: 10px;
	}
</style>
