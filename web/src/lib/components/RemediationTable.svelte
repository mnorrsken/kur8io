<script lang="ts">
	import Pill from './Pill.svelte';
	import Time from './Time.svelte';
	import { app } from '../app.svelte';
	import { href, targetText } from '../format';
	import { rowKey } from '../namespace';
	import { finished, tone } from '../status';
	import type { RemediationRow } from '../types';

	let { rows, empty = 'No remediations.' }: { rows: RemediationRow[]; empty?: string } = $props();
</script>

{#if rows.length}
	<div class="scroll-x">
		<table class="table">
			<thead>
				<tr>
					<th>Remediation</th>{#if app.workloads}<th>Namespace</th>{/if}<th>Phase</th><th>Risk</th><th>Runbook</th><th>Target</th><th>Steps</th><th>Why</th><th
						>Created</th
					>
				</tr>
			</thead>
			<tbody>
				{#each rows as r (rowKey(r))}
					<tr class={{ done: finished(r.phase) }}>
						<td><a class="link mono" href={href('remediations', r.name, r.namespace)}>{r.name}</a>
							{#if r.joined?.length}<span class="pill" title={[r.incident, ...r.joined].join('\n')}
									>for {r.joined.length + 1} incidents</span
								>{/if}</td
						>
						{#if app.workloads}<td class="mono">{r.namespace}</td>{/if}
						<td>
							<Pill tone={tone('remediation', r.phase)} text={r.phase || 'New'} />
							{#if r.dryRun}<span class="pill">dry run</span>{/if}
						</td>
						<td><Pill tone={tone('risk', r.risk)} text={r.risk} /></td>
						<td><a class="link mono" href={href('runbooks', r.runbook)}>{r.runbook}</a></td>
						<td class="target">
							{targetText(r.target)}{#if r.node && r.node !== r.target.name}<span class="muted"> on {r.node}</span>{/if}
						</td>
						<td class="num">{r.stepsDone}/{r.steps}</td>
						<td class="why" title={r.progressing?.message}>{r.progressing?.message ?? ''}</td>
						<td><Time iso={r.created} /></td>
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
		max-width: 320px;
		color: var(--ink-2);
	}
	.empty {
		padding: 4px 16px 14px;
	}
</style>
