<script lang="ts">
	import { app } from '../app.svelte';

	let { resource, name }: { resource: 'checks' | 'runbooks' | 'policies'; name: string } = $props();
</script>

{#if app.editing}
	<a class="btn edit" href="/edit/{resource}/{encodeURIComponent(name)}">Edit</a>
{/if}

<style>
	.edit {
		margin-left: auto;
	}
</style>
