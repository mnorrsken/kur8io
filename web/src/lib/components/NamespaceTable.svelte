<script lang="ts">
	// How each of the user's namespaces stands in Kuratio Workloads.
	import Mode from './Mode.svelte';
	import Pill from './Pill.svelte';
	import { qs } from '../format';
	import { repairState } from '../status';
	import type { NamespaceRow } from '../types';

	let { rows }: { rows: NamespaceRow[] } = $props();
</script>

{#if rows.length}
	<div class="scroll-x">
		<table class="table">
			<thead>
				<tr>
					<th>Namespace</th><th>Mode</th><th>Repairs</th><th class="r">Open</th><th class="r">Critical</th><th class="r">Undiagnosed</th><th
						class="r">Waiting for approval</th
					><th></th>
				</tr>
			</thead>
			<tbody>
				{#each rows as r (r.name)}
					{@const repairs = repairState(r)}
					<tr>
						<td><a class="link mono" href="/incidents{qs({ namespace: r.name, state: 'open' })}">{r.name}</a></td>
						<td>{#if r.mode}<Mode mode={r.mode} />{:else}<span class="muted">by domain</span>{/if}</td>
						<td>
							{#if repairs}<Pill tone={repairs.tone} text={repairs.text} title={repairs.title} />{/if}
						</td>
						<td class="r num">{r.open || ''}</td>
						<td class="r num">{r.critical || ''}</td>
						<td class="r num">{r.undiagnosed || ''}</td>
						<td class="r num">{r.awaitingApproval || ''}</td>
						<td class="r"><a class="link" href="/p/{encodeURIComponent(r.name)}/policy">Policy</a></td>
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
{:else}
	<p class="muted prose-sm empty">
		Kuratio is not on in any namespace that you may see. A namespace joins when it has a Policy named
		<span class="mono">default</span>.
	</p>
{/if}

<style>
	.empty {
		padding: 4px 16px 14px;
	}
</style>
