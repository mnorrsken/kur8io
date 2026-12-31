<script lang="ts">
	// What keeps an incident's remediation from going on, in Kuratio's own
	// words. Shows nothing when it runs or is about to.
	import { href } from '../format';
	import { blockedText } from '../status';
	import type { RemediationRow } from '../types';

	let { row }: { row: RemediationRow } = $props();
	const text = $derived(blockedText(row.blocked));
</script>

{#if text}
	<p class="banner warn">
		{text}
		{#if row.progressing?.message}
			<span class="mono">{row.progressing.reason}</span>: {row.progressing.message}.
		{/if}
		<a class="link" href={href('remediations', row.name, row.namespace)}>See the remediation</a>
	</p>
{/if}
