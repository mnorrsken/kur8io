<script lang="ts">
	import Mode from './Mode.svelte';
	import Pill from './Pill.svelte';
	import Time from './Time.svelte';
	import { duration, href } from '../format';
	import { nodesText, tone } from '../status';
	import type { CheckRow } from '../types';

	let { rows, empty = 'No checks.' }: { rows: CheckRow[]; empty?: string } = $props();
</script>

{#if rows.length}
	<div class="scroll-x">
		<table class="table">
			<thead>
				<tr>
					<th>Check</th><th>Severity</th><th class="col-md">Domain</th><th>Mode</th><th>Source</th><th class="col-md">Every</th><th>Last result</th><th class="r">Last run</th><th
						class="r">Open</th
					><th class="r col-lg">Runbooks</th>
				</tr>
			</thead>
			<tbody>
				{#each rows as r (r.name)}
					<tr>
						<td>
							<a class="link mono" href={href('checks', r.name)}>{r.name}</a>
							{#if r.ready && r.ready.status !== 'True'}
								<Pill tone="bad" text="not ready" title={r.ready.message} />
							{/if}
						</td>
						<td>{#if r.severity}<Pill tone={tone('severity', r.severity)} text={r.severity} />{/if}</td>
						<td class="col-md">{r.domain}</td>
						<td><Mode mode={r.mode} /></td>
						<td>{r.source}{#if r.probe}{' '}<span class="muted">· {r.probe}</span>{/if}</td>
						<td class="num col-md">
							{duration(r.interval) || '—'}{#if r.for}{' '}<span class="muted">for {duration(r.for)}</span>{/if}
						</td>
						<td>
							{#if r.lastResult}<Pill tone={tone('result', r.lastResult)} text={r.lastResult} />{/if}
							{#if r.nodes}<span class="muted nodes">{nodesText(r.nodes)}</span>{/if}
						</td>
						<td class="r num"><Time iso={r.lastRun} short /></td>
						<td class="r num">{r.openIncidents || ''}</td>
						<td class="r num col-lg">{r.runbooks.length || ''}</td>
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
{:else}
	<p class="muted prose-sm empty">{empty}</p>
{/if}

<style>
	.nodes {
		white-space: nowrap;
	}
	.empty {
		padding: 4px 16px 14px;
	}
</style>
