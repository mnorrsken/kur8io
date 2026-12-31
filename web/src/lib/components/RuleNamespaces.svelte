<script lang="ts">
	// What a shared rule does in each of the user's namespaces.
	import Mode from './Mode.svelte';
	import Pill from './Pill.svelte';
	import Section from './Section.svelte';
	import { nextHelp } from '../status';
	import type { RuleInNamespace } from '../types';

	let { rows }: { rows: RuleInNamespace[] } = $props();
	const next = $derived(rows.some((r) => r.next));
</script>

<Section title="In your namespaces" count={rows.length} flush>
	<div class="scroll-x">
		<table class="table">
			<thead><tr><th>Namespace</th><th>Mode</th>{#if next}<th>What happens</th><th>Why</th>{/if}</tr></thead>
			<tbody>
				{#each rows as r (r.namespace)}
					<tr>
						<td><a class="link mono" href="/p/{encodeURIComponent(r.namespace)}/policy">{r.namespace}</a></td>
						<td><Mode mode={r.mode} /> {#if r.paused}<Pill tone="warn" text="paused" />{/if}</td>
						{#if r.next}
							<td><Pill tone={nextHelp(r.next.next).tone} text={nextHelp(r.next.next).short} /></td>
							<td>{r.next.message}</td>
						{/if}
					</tr>
				{:else}
					<tr><td colspan="4" class="muted">None that you may see.</td></tr>
				{/each}
			</tbody>
		</table>
	</div>
</Section>
