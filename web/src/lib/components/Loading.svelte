<script lang="ts">
	// Shows a fetcher's first load and errors; renders children once there
	// is data.
	import type { Snippet } from 'svelte';
	import { page } from '$app/state';
	import type { Fetcher } from '../fetcher.svelte';
	import { loginHref } from '../login';

	let { f, children }: { f: Fetcher<unknown>; children: Snippet } = $props();
</script>

{#if f.signin}
	<p class="banner bad">
		{f.error}.
		<a class="link" href={loginHref(page.url.pathname + page.url.search)} data-sveltekit-reload>Sign in again</a>
	</p>
{:else if f.error && !f.data}
	<p class="banner bad">{f.error}</p>
{:else if !f.data}
	<p class="muted prose-sm">Loading…</p>
{:else}
	{#if f.error}<p class="banner warn">Could not refresh: {f.error}</p>{/if}
	{@render children()}
{/if}
