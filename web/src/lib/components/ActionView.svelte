<script lang="ts">
	// One runbook action: its type and its parameters. Parameters sit under
	// the type's own key (restartPod for RestartPod); anything else on the
	// action shows too, so a newer action type is never blank.
	import Value from './Value.svelte';
	import type { Action } from '../types';

	let { action }: { action: Action } = $props();
	const params = $derived(Object.fromEntries(Object.entries(action ?? {}).filter(([k]) => k !== 'type')));
	const own = $derived(action?.type ? action.type.charAt(0).toLowerCase() + action.type.slice(1) : '');
	const shown = $derived(Object.keys(params).length === 1 && own in params ? params[own] : params);
</script>

<div class="action">
	<span class="type mono">{action?.type ?? 'unknown'}</span>
	{#if shown && typeof shown === 'object' && Object.keys(shown).length}
		<div class="params"><Value value={shown} /></div>
	{/if}
</div>

<style>
	.type {
		font-weight: 600;
	}
	.params {
		margin-top: 6px;
	}
</style>
