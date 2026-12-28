<script lang="ts">
	// Each domain: the mode the Policy asks for, the mode in force (the
	// controller holds enforce back until the soak period has passed), and
	// how far the soak has come.
	import Mode from './Mode.svelte';
	import Time from './Time.svelte';
	import { datetime, duration, durationMs } from '../format';
	import type { PolicyObject } from '../types';

	let { policy }: { policy: PolicyObject } = $props();

	const soak = $derived(policy.spec?.soakPeriod ?? '168h');
	const rows = $derived.by(() => {
		const spec = new Map((policy.spec?.domains ?? []).map((d) => [d.name, d.mode]));
		const names = new Set([...spec.keys(), ...(policy.status?.domains ?? []).map((d) => d.name)]);
		return [...names].sort().map((name) => {
			const st = policy.status?.domains?.find((d) => d.name === name);
			const asked = spec.get(name) ?? policy.spec?.defaultMode ?? 'observe';
			let enforceFrom: string | undefined;
			if (asked === 'enforce' && st && st.mode !== 'enforce' && st.sinceTime) {
				const ms = durationMs(soak);
				if (ms !== null) enforceFrom = new Date(new Date(st.sinceTime).getTime() + ms).toISOString();
			}
			return { name, asked, st, enforceFrom };
		});
	});
</script>

<div class="scroll-x">
	<table class="table">
		<thead>
			<tr><th>Domain</th><th>Asked for</th><th>In force</th><th>Since</th><th>Enforce</th><th>Last problem</th></tr>
		</thead>
		<tbody>
			{#each rows as r (r.name)}
				<tr>
					<td>{r.name}</td>
					<td><Mode mode={r.asked} source={policy.spec?.domains?.some((d) => d.name === r.name) ? 'spec' : 'default'} /></td>
					<td>{#if r.st}<Mode mode={r.st.mode} source="status" />{:else}<span class="muted">not reported</span>{/if}</td>
					<td><Time iso={r.st?.sinceTime} /></td>
					<td>
						{#if r.st?.enforceTime}
							since <Time iso={r.st.enforceTime} />
						{:else if r.enforceFrom}
							<span title="after {duration(soak)} in suggest with no failed or rejected remediation"
								>soaking, from {datetime(r.enforceFrom)}</span
							>
						{:else}
							<span class="muted">—</span>
						{/if}
					</td>
					<td>
						{#if r.st?.lastProblem}{r.st.lastProblem} <span class="muted">(<Time iso={r.st.lastProblemTime} />)</span
							>{:else}<span class="muted">—</span>{/if}
					</td>
				</tr>
			{:else}
				<tr><td colspan="6" class="muted">No domains listed: every domain uses the default mode.</td></tr>
			{/each}
		</tbody>
	</table>
</div>
