<script lang="ts">
	// The Policy of a team's namespace in Kuratio Workloads, at
	// /p/<namespace>/policy.
	import { page } from '$app/state';
	import Conditions from '#lib/components/Conditions.svelte';
	import Events from '#lib/components/Events.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import Mode from '#lib/components/Mode.svelte';
	import Section from '#lib/components/Section.svelte';
	import Time from '#lib/components/Time.svelte';
	import Yaml from '#lib/components/Yaml.svelte';
	import { api } from '#lib/api.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { duration } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import { namespaceOf, objectPath } from '#lib/namespace.ts';
	import type { Detail, PolicyObject } from '#lib/types.ts';

	const namespace = $derived(namespaceOf(page.url.pathname) ?? '');
	const f = new Fetcher<Detail<PolicyObject>>();
	$effect(() => {
		live.cluster;
		const p = objectPath('policies', 'default', namespace);
		f.run(() => api<Detail<PolicyObject>>(p), p);
	});
	const d = $derived(f.data);
	const o = $derived(d?.object);
	const spec = $derived(o?.spec ?? {});
	const st = $derived(o?.status ?? {});
	const canRepair = $derived(st.conditions?.find((c) => c.type === 'CanRepair'));
	const asked = (domain: string) => spec.domains?.find((x) => x.name === domain)?.mode ?? spec.defaultMode ?? 'observe';
	/** The controller reports the modes by domain, and * for the default. */
	const since = (domain: string) => (st.domains?.find((x) => x.name === domain) ?? st.domains?.find((x) => x.name === '*'))?.sinceTime;
</script>

<svelte:head><title>{namespace} · Policy · Kuratio</title></svelte:head>

<p class="crumb"><a href="/policies">Policies</a> /</p>
<h1 class="page-title">Policy of <span class="mono">{namespace}</span></h1>
<p class="prose-sm intro">
	What Kuratio may do in this namespace. The platform's Policy sets the most that it allows, for all namespaces.
</p>

<Loading {f}>
	{#if d && o}
		{#if d.paused}
			<p class="banner warn">Paused, by this Policy or by the platform's: Kuratio repairs nothing here.</p>
		{/if}
		{#if canRepair?.status === 'False'}
			<p class="banner warn"><span class="mono">{canRepair.reason}</span>: {canRepair.message}.</p>
		{/if}

		<Section title="Modes" flush>
			<p class="prose-sm lead">
				A domain moves to enforce only after {duration(spec.soakPeriod ?? '168h')} in suggest with no failed or rejected
				remediation. When the platform allows less, the lower mode is in force.
			</p>
			<div class="scroll-x">
				<table class="table">
					<thead><tr><th>Domain</th><th>Asked for</th><th>In force</th><th>Since</th></tr></thead>
					<tbody>
						{#each d.domains ?? [] as r (r.name)}
							<tr>
								<td>{r.name}</td>
								<td><Mode mode={asked(r.name)} /></td>
								<td><Mode mode={r.mode} /></td>
								<td><Time iso={since(r.name)} /></td>
							</tr>
						{/each}
					</tbody>
				</table>
			</div>
		</Section>

		<div class="grid2">
			<Section title="Limits">
				<dl class="kv">
					<dt>Repairs per hour</dt>
					<dd class="num">{spec.rateLimits?.maxActionsPerHour ?? 'default'}</dd>
					<dt>Backoff</dt>
					<dd>
						{duration(spec.rateLimits?.backoffBase) || 'default'} up to {duration(spec.rateLimits?.backoffMax) || 'default'}
					</dd>
					<dt>Breaker opens after</dt>
					<dd class="num">{spec.rateLimits?.circuitBreakerFailures ?? 'default'} failed verifications</dd>
				</dl>
			</Section>
			<Section title="Maintenance windows" count={spec.maintenanceWindows?.length ?? 0}>
				{#if spec.maintenanceWindows?.length}
					<table class="table">
						<thead><tr><th>Name</th><th>Schedule</th><th>Length</th></tr></thead>
						<tbody>
							{#each spec.maintenanceWindows as w (w.name)}
								<tr><td class="mono">{w.name}</td><td class="mono">{w.schedule}</td><td>{duration(w.duration)}</td></tr>
							{/each}
						</tbody>
					</table>
					<p class="muted prose-sm note">Nothing is repaired inside a window. The platform can have windows too.</p>
				{:else}
					<p class="muted prose-sm">None here. The platform can have its own.</p>
				{/if}
			</Section>
		</div>

		<Section title="Conditions"><Conditions conditions={st.conditions} /></Section>
		<Section title="Events" count={d.events.length}><Events events={d.events} error={d.eventsError} /></Section>
		<Yaml yaml={d.yaml} />
	{/if}
</Loading>

<style>
	.intro {
		margin: 4px 0 16px;
	}
	.lead {
		padding: 4px 16px 8px;
	}
	.note {
		margin-top: 8px;
	}
</style>
