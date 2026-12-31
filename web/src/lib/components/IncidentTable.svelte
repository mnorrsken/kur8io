<script lang="ts">
	import Pill from './Pill.svelte';
	import Time from './Time.svelte';
	import { app } from '../app.svelte';
	import { href, targetText } from '../format';
	import { rowKey } from '../namespace';
	import { finished, tone } from '../status';
	import type { IncidentRow } from '../types';

	let { rows, empty = 'No incidents.' }: { rows: IncidentRow[]; empty?: string } = $props();
</script>

{#if rows.length}
	<div class="scroll-x">
		<table class="table">
			<thead>
				<tr>
					<th>Incident</th>{#if app.workloads}<th>Namespace</th>{/if}<th>Severity</th><th>Phase</th><th class="col-lg">Fault</th>{#if !app.workloads}<th class="col-md">Domain</th>{/if}<th>Target</th>{#if !app.workloads}<th class="col-lg">Node</th>{/if}<th class="col-md">Runbook</th><th
						>Remediation</th
					><th>First seen</th>
				</tr>
			</thead>
			<tbody>
				{#each rows as r (rowKey(r))}
					<tr class={{ done: finished(r.phase) }}>
						<td><a class="link mono" href={href('incidents', r.name, r.namespace)}>{r.name}</a></td>
						{#if app.workloads}<td class="mono">{r.namespace}</td>{/if}
						<td>{#if r.severity}<Pill tone={tone('severity', r.severity)} text={r.severity} />{/if}</td>
						<td>
							<Pill tone={tone('incident', r.phase)} text={r.phase || 'New'} />
							{#if r.undiagnosedReason}<span class="muted"> {r.undiagnosedReason}</span>{/if}
						</td>
						<td class="col-lg">{r.faultPresent ? 'present' : 'gone'}</td>
						{#if !app.workloads}<td class="col-md">{r.domain}</td>{/if}
						<td class="target">{targetText(r.target)}</td>
						{#if !app.workloads}<td class="mono col-lg">{r.node ?? ''}</td>{/if}
						<td class="col-md">{#if r.runbook}<a class="link mono" href={href('runbooks', r.runbook)}>{r.runbook}</a>{/if}</td>
						<td>
							{#if r.remediation}
								<a class="link" href={href('remediations', r.remediation, r.namespace)}>
									<Pill tone={tone('remediation', r.remediationPhase)} text={r.remediationPhase || 'open'} />
								</a>
							{/if}
						</td>
						<td><Time iso={r.firstSeen ?? r.created} /></td>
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
