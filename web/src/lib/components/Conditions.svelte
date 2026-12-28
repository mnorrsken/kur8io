<script lang="ts">
	import Pill from './Pill.svelte';
	import Time from './Time.svelte';
	import { tone } from '../status';
	import type { Condition } from '../types';

	let { conditions }: { conditions?: Condition[] } = $props();
</script>

{#if conditions?.length}
	<div class="scroll-x">
		<table class="table">
			<thead><tr><th>Type</th><th>Status</th><th>Reason</th><th>Message</th><th>Changed</th></tr></thead>
			<tbody>
				{#each conditions as c (c.type)}
					<tr>
						<td>{c.type}</td>
						<td><Pill tone={tone('condition', c.status)} text={c.status} /></td>
						<td class="mono">{c.reason ?? ''}</td>
						<td>{c.message ?? ''}</td>
						<td><Time iso={c.lastTransitionTime} /></td>
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
{:else}
	<p class="muted prose-sm">No conditions reported.</p>
{/if}
