<script lang="ts">
	// What Kuratio does with an incident this runbook diagnoses. The answer
	// comes from Kuratio's own rules; the state of the cluster can still hold
	// a remediation, and the banner says so.
	import { nextHelp } from '../status';
	import type { Next } from '../types';

	let {
		next,
		lead,
		paused = false,
		openBreakers = 0
	}: { next: Next; lead: string; paused?: boolean; openBreakers?: number } = $props();
	const help = $derived(nextHelp(next.next));
	const acts = $derived(next.next === 'Run' || next.next === 'Approval');
	const warn = $derived(help.tone === 'warn' || next.reason === 'AutoApproved' || (acts && (paused || openBreakers > 0)));
</script>

<p class="banner {warn ? 'warn' : 'info'}">
	{lead}: {help.text}. <span class="mono">{next.reason}</span>: {next.message}.
	{#if acts}
		{#if paused}
			<strong>But the Policy is paused now: no action starts until it is unpaused.</strong>
		{/if}
		{#if openBreakers}
			<strong>Its breaker is open for {openBreakers} target{openBreakers > 1 ? 's' : ''}: there Kuratio skips it.</strong>
		{/if}
		<span class="muted">
			A maintenance window, a cooldown, a limit, or a pause on the node or namespace can still hold it. Once there is a
			remediation, it says what holds it.
		</span>
	{/if}
</p>
