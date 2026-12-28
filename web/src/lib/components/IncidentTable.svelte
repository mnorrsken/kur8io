<script lang="ts">
	import Pill from './Pill.svelte';
	import Time from './Time.svelte';
	import { href, targetText } from '../format';
	import { finished, tone } from '../status';
	import type { IncidentRow } from '../types';

	let { rows, empty = 'No incidents.' }: { rows: IncidentRow[]; empty?: string } = $props();
</script>

{#if rows.length}
	<div class="scroll-x">
		<table class="table">
			<thead>
				<tr>
					<th>Incident</th><th>Severity</th><th>Phase</th><th class="col-lg">Fault</th><th class="col-md">Domain</th><th>Target</th><th class="col-lg">Node</th><th class="col-md">Runbook</th><th
						>Remediation</th
					><th>First seen</th>
				</tr>
			</thead>
			<tbody>
				{#each rows as r (r.name)}
					<tr class={{ done: finished(r.phase) }}>
						<td><a class="link mono" href={href('incidents', r.name)}>{r.name}</a></td>
						<td>{#if r.severity}<Pill tone={tone('severity', r.severity)} text={r.severity} />{/if}</td>
						<td>
							<Pill tone={tone('incident', r.phase)} text={r.phase || 'New'} />
							{#if r.undiagnosedReason}<span class="muted"> {r.undiagnosedReason}</span>{/if}
						</td>
						<td class="col-lg">{r.faultPresent ? 'present' : 'gone'}</td>
						<td class="col-md">{r.domain}</td>
						<td class="target">{targetText(r.target)}</td>
						<td class="mono col-lg">{r.node ?? ''}</td>
						<td class="col-md">{#if r.runbook}<a class="link mono" href={href('runbooks', r.runbook)}>{r.runbook}</a>{/if}</td>
						<td>
							{#if r.remediation}
								<a class="link" href={href('remediations', r.remediation)}>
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
