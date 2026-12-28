<script lang="ts">
	import Mode from './Mode.svelte';
	import Pill from './Pill.svelte';
	import { duration, href } from '../format';
	import { nextHelp, tone } from '../status';
	import type { RunbookRow } from '../types';

	let { rows, empty = 'No runbooks.' }: { rows: RunbookRow[]; empty?: string } = $props();
</script>

{#if rows.length}
	<div class="scroll-x">
		<table class="table">
			<thead>
				<tr>
					<th>Runbook</th><th class="col-md">Domain</th><th class="col-md">Mode</th><th class="col-lg">Diagnosis</th><th>Checks</th><th>Risk</th><th>What happens</th><th>Actions</th><th
						class="col-xl">Cooldown</th
					><th class="r" title="Open circuit breakers">Breakers</th>
				</tr>
			</thead>
			<tbody>
				{#each rows as r (r.name)}
					<tr>
						<td>
							<a class="link mono" href={href('runbooks', r.name)}>{r.name}</a>
							{#if r.ready && r.ready.status !== 'True'}
								<Pill tone="bad" text="not ready" title={r.ready.message} />
							{/if}
						</td>
						<td class="col-md">{r.domain}</td>
						<td class="col-md"><Mode mode={r.mode} /></td>
						<td class="mono col-lg">{r.diagnosis}</td>
						<td>
							{#each r.checks as c, i (c)}{#if i > 0}{', '}{/if}<a class="link mono" href={href('checks', c)}>{c}</a>{/each}
						</td>
						<td>
							<Pill tone={tone('risk', r.risk)} text={r.risk} />
							{#if r.offline}<span class="pill" title="may run from the agent's cache while the API is down">offline</span>{/if}
							{#if r.lastResort}<span class="pill" title="runs only after the low-risk runbooks failed, API down">last resort</span>{/if}
						</td>
						<td><Pill tone={nextHelp(r.next.next).tone} text={nextHelp(r.next.next).short} title={r.next.message} /></td>
						<td class="mono">{r.actions.join(' → ')}</td>
						<td class="num col-xl">{duration(r.cooldown) || '—'}</td>
						<td class="r num">{#if r.openBreakers}<Pill tone="bad" text={String(r.openBreakers)} />{/if}</td>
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
