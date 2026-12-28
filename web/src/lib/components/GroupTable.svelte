<script lang="ts">
	import Pill from './Pill.svelte';
	import Time from './Time.svelte';
	import { between, href, targetText } from '../format';
	import { tone } from '../status';
	import type { GroupRow } from '../types';

	let { rows, empty = 'No groups.' }: { rows: GroupRow[]; empty?: string } = $props();
</script>

{#if rows.length}
	<div class="scroll-x">
		<table class="table">
			<thead>
				<tr>
					<th>Seen first</th><th>Target</th><th>Severity</th><th class="r">Incidents</th><th>Faults</th><th class="col-md">Domains</th><th
						class="col-lg">Lasted</th
					><th>Began</th>
				</tr>
			</thead>
			<tbody>
				{#each rows as r (r.name)}
					<tr class={{ done: r.end }}>
						<td><a class="link mono" href={href('groups', r.name)}>{r.firstCheck ?? r.name}</a></td>
						<td class="target">{targetText(r.firstTarget)}</td>
						<td>{#if r.severity}<Pill tone={tone('severity', r.severity)} text={r.severity} />{/if}</td>
						<td class="r num">{r.count}</td>
						<td>
							{#if r.end}<Pill tone="ok" text="all gone" />{:else}<Pill
									tone="warn"
									text={r.ongoing ? `${r.ongoing} present` : 'present'}
								/>{/if}
						</td>
						<td class="col-md">{r.domains.join(', ')}</td>
						<td class="col-lg">{r.end ? between(r.start, r.end) : ''}</td>
						<td><Time iso={r.start ?? r.created} /></td>
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
{:else}
	<p class="muted prose-sm empty">{empty}</p>
{/if}

<style>
	.empty {
		padding: 4px 16px 14px;
	}
</style>
