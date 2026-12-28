<script lang="ts">
	import Pill from './Pill.svelte';
	import Time from './Time.svelte';
	import { tone } from '../status';
	import type { KEvent } from '../types';

	let { events, error }: { events: KEvent[]; error?: string } = $props();
</script>

{#if error}
	<p class="banner warn">Events could not be read: {error}</p>
{:else if events.length}
	<div class="scroll-x">
		<table class="table">
			<thead><tr><th>Time</th><th>Type</th><th>Reason</th><th>Message</th><th class="r">Count</th><th>From</th></tr></thead>
			<tbody>
				{#each events as e, i (i)}
					<tr>
						<td><Time iso={e.time} /></td>
						<td><Pill tone={tone('event', e.type)} text={e.type} /></td>
						<td class="mono">{e.reason}</td>
						<td>{e.message}</td>
						<td class="r num">{e.count}</td>
						<td class="muted">{e.source ?? ''}</td>
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
{:else}
	<p class="muted prose-sm">No events. Kubernetes keeps events for about an hour.</p>
{/if}
