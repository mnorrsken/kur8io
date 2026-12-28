<script lang="ts">
	import type { CatalogField, CatalogParam } from '../types';

	// params shows the column with defaults.
	let { rows, params = false }: { rows: (CatalogField & Partial<CatalogParam>)[]; params?: boolean } = $props();
</script>

<div class="scroll-x">
	<table class="table">
		<thead><tr><th>Name</th><th>Type</th>{#if params}<th>Default</th>{/if}<th>Meaning</th></tr></thead>
		<tbody>
			{#each rows as r (r.name)}
				<tr>
					<td class="mono">{r.name}</td>
					<td class="type">{r.type}</td>
					{#if params}
						<td>{#if r.required}required{:else if r.default}<span class="mono">{r.default}</span>{:else}—{/if}</td>
					{/if}
					<td class="text">{r.description}</td>
				</tr>
			{/each}
		</tbody>
	</table>
</div>

<style>
	.type {
		white-space: nowrap;
	}
	.text {
		min-width: 240px;
	}
</style>
