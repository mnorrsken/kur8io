<script lang="ts">
	import { age, ago, datetime } from '../format';
	import { live } from '../live.svelte';

	// short: "3m" instead of "3 minutes ago".
	let { iso, empty = '—', short = false }: { iso?: string | null; empty?: string; short?: boolean } = $props();
	// Worked out again on every live update.
	const text = $derived.by(() => {
		void live.cluster;
		return iso ? (short ? age : ago)(iso) : '';
	});
</script>

{#if iso}<time datetime={iso} title={datetime(iso)}>{text}</time>{:else}<span class="muted">{empty}</span>{/if}
