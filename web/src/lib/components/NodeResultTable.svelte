<script lang="ts">
	import Pill from './Pill.svelte';
	import Time from './Time.svelte';
	import { href } from '../format';
	import { tone } from '../status';
	import type { NodeResult } from '../types';

	// by: what the first column names, the check or the node.
	let { rows, by, empty }: { rows: NodeResult[]; by: 'check' | 'node'; empty: string } = $props();
	const messages = $derived(rows.some((r) => r.message));
</script>

{#if rows.length}
	<div class="scroll-x">
		<table class="table">
			<thead>
				<tr>
					{#if by === 'check'}
						<th>Check</th><th>Result</th><th>Since</th><th>Severity</th><th class="col-md">Domain</th>
					{:else}
						<th>Node</th><th>Result</th><th>Since</th><th>Reported</th>
					{/if}
					{#if messages}<th>Why there is no answer</th>{/if}
				</tr>
			</thead>
			<tbody>
				{#each rows as r (r.node + ' ' + r.check)}
					<tr>
						<td>
							{#if by === 'check'}<a class="link mono" href={href('checks', r.check)}>{r.check}</a>
							{:else}<a class="link mono" href={href('nodes', r.node)}>{r.node}</a>{/if}
						</td>
						<td>
							{#if r.stale}<Pill text="unknown" title="The last report said {r.result}. It is too old." />
							{:else}<Pill tone={tone('result', r.result)} text={r.result} />{/if}
						</td>
						<td>{#if !r.stale}<Time iso={r.since} />{/if}</td>
						{#if by === 'check'}
							<td>{#if r.severity}<Pill tone={tone('severity', r.severity)} text={r.severity} />{/if}</td>
							<td class="col-md">{r.domain ?? ''}</td>
						{:else}
							<td><Time iso={r.reported} empty="never" /></td>
						{/if}
						{#if messages}<td class="why">{r.stale ? '' : (r.message ?? '')}</td>{/if}
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
{:else}
	<p class="muted prose-sm empty">{empty}</p>
{/if}

<style>
	.why {
		overflow-wrap: anywhere;
		min-width: 180px;
	}
	.empty {
		padding: 4px 16px 14px;
	}
</style>
