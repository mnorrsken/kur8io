<script lang="ts">
	import type { Snippet } from 'svelte';

	let {
		title,
		count,
		flush = false,
		children
	}: { title: string; count?: number; flush?: boolean; children: Snippet } = $props();
</script>

<section class="card" class:pad={!flush}>
	<h2 class="section-title" class:flush>
		{title}{#if count !== undefined}<span class="muted num">{" · "}{count}</span>{/if}
	</h2>
	{@render children()}
</section>

<style>
	h2.flush {
		padding: 14px 16px 0;
	}
</style>
