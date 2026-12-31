<script lang="ts">
	import CheckTable from '#lib/components/CheckTable.svelte';
	import GroupTable from '#lib/components/GroupTable.svelte';
	import IncidentTable from '#lib/components/IncidentTable.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import Maintenance from '#lib/components/Maintenance.svelte';
	import MultiSelect from '#lib/components/MultiSelect.svelte';
	import NamespaceTable from '#lib/components/NamespaceTable.svelte';
	import Mode from '#lib/components/Mode.svelte';
	import RemediationTable from '#lib/components/RemediationTable.svelte';
	import RunbookTable from '#lib/components/RunbookTable.svelte';
	import Section from '#lib/components/Section.svelte';
	import { page } from '$app/state';
	import { api } from '#lib/api.ts';
	import { app } from '#lib/app.svelte.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { qs } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import { namespaceQuery } from '#lib/namespace.ts';
	import { nodeAgentOff } from '#lib/status.ts';
	import type { Overview } from '#lib/types.ts';

	const f = new Fetcher<Overview>();
	const query = $derived(app.workloads ? namespaceQuery(page.url.searchParams) : '');
	$effect(() => {
		live.cluster;
		const path = 'overview' + query;
		f.run(() => api<Overview>(path), path);
	});
	/** A list with this filter, and with the namespace filter that is on. */
	const list = (path: string, params: Record<string, string>) => path + (query ? query + '&' + qs(params).slice(1) : qs(params));
	const o = $derived(f.data);
	const undiagnosed = $derived(o?.openByPhase['Undiagnosed'] ?? 0);
	const problems = $derived((o?.checksFailing.length ?? 0) + (o?.runbooksFailing.length ?? 0));
</script>

<svelte:head><title>Overview · Kuratio</title></svelte:head>

<h1 class="page-title">Overview</h1>
{#if app.workloads}
	<p class="prose-sm intro">What needs a human now, in all namespaces that you may see.</p>
{:else}
	<p class="prose-sm intro">What needs a human now, and how far Kuratio may act in each domain.</p>
{/if}

<Loading {f}>
	{#if o}
		{#if !o.synced}
			<p class="banner info">Reading the cluster…</p>
		{:else if !o.installed}
			<p class="banner warn">
				Kuratio is not installed in this cluster, or this UI may not read its resources (API group
				<span class="mono">{app.workloads ? 'workloads.' : ''}kur8io.nlforge.se</span>). The UI checks again every minute.
			</p>
		{/if}
		{#if o.paused}
			<p class="banner warn">The Policy is paused: Kuratio runs no action anywhere.</p>
		{:else if o.installed && !o.policy && !app.workloads}
			<p class="banner warn">
				No Policy named <span class="mono">cluster</span>: every domain observes and nothing is changed.
			</p>
		{/if}

		{#if nodeAgentOff(o.policy)}
			<p class="banner info">Kuratio says: {nodeAgentOff(o.policy)}.</p>
		{/if}

		{#if (o.allNamespaces?.length ?? 0) > 1}
			<div class="filter">
				<MultiSelect key="namespace" label="Namespaces" values={(o.allNamespaces ?? []).map((value) => ({ value }))} />
				{#if query}<a class="link" href="/">Clear</a>{/if}
			</div>
		{/if}

		<div class="tiles">
			<a class="card tile" class:alert={o.counts.critical} href={list('/incidents', { state: 'open' })}>
				<span class="muted">Open incidents</span>
				<strong class="num">{o.counts.open}</strong>
				<span class="muted small">of {o.counts.incidents}{o.counts.critical ? `, ${o.counts.critical} critical` : ''}</span>
			</a>
			<a class="card tile" class:alert={o.awaitingApproval.length} href={list('/remediations', { phase: 'AwaitingApproval' })}>
				<span class="muted">Waiting for approval</span>
				<strong class="num">{o.awaitingApproval.length}</strong>
				<span class="muted small">remediations</span>
			</a>
			<a class="card tile" class:alert={undiagnosed} href={list('/incidents', { phase: 'Undiagnosed' })}>
				<span class="muted">Undiagnosed</span>
				<strong class="num">{undiagnosed}</strong>
				<span class="muted small">need a human</span>
			</a>
			<a class="card tile" class:alert={problems} href="#rules">
				<span class="muted">Rules with problems</span>
				<strong class="num">{problems}</strong>
				<span class="muted small">of {o.counts.checks} checks, {o.counts.runbooks} runbooks</span>
			</a>
		</div>

		<Section title="Waiting for approval" count={o.awaitingApproval.length} flush>
			<RemediationTable rows={o.awaitingApproval} empty="Nothing waits for approval." />
		</Section>

		{#if o.held.length}
			<Section title="Held by Kuratio for now" count={o.held.length} flush>
				<RemediationTable rows={o.held} />
			</Section>
		{/if}

		<Section title="Open incidents" count={o.openIncidents.length} flush>
			<IncidentTable rows={o.openIncidents} empty="No open incidents." />
		</Section>

		{#if o.openGroups.length}
			<Section title="Incidents that began together" count={o.openGroups.length} flush>
				<GroupTable rows={o.openGroups} />
			</Section>
		{/if}

		{#if app.workloads}
		<Section title="Namespaces" count={o.namespaces?.length ?? 0} flush>
			<NamespaceTable rows={o.namespaces ?? []} />
		</Section>
		{:else}
		<div class="grid2">
			<Section title="Domains" count={o.domains.length} flush>
				{#if o.domains.length}
					<div class="scroll-x">
						<table class="table">
							<thead>
								<tr><th>Domain</th><th>Mode</th><th class="r">Open</th><th class="r">Undiagnosed</th><th class="r">Checks</th><th
										class="r">Runbooks</th
									></tr>
							</thead>
							<tbody>
								{#each o.domains as d (d.name)}
									<tr>
										<td><a class="link" href="/incidents{qs({ domain: d.name })}">{d.name}</a></td>
										<td><Mode mode={d.mode} source={d.modeSource} /></td>
										<td class="r num">{d.open || ''}</td>
										<td class="r num">{d.undiagnosed || ''}</td>
										<td class="r num"><a class="link" href="/checks{qs({ domain: d.name })}">{d.checks}</a></td>
										<td class="r num"><a class="link" href="/runbooks{qs({ domain: d.name })}">{d.runbooks}</a></td>
									</tr>
								{/each}
							</tbody>
						</table>
					</div>
				{:else}
					<p class="muted prose-sm empty">No domains yet.</p>
				{/if}
			</Section>
			<Section title="Nodes in maintenance" count={o.policy?.status?.maintenance?.length ?? 0}>
				{#if o.policy}<Maintenance policy={o.policy} />{:else}<p class="muted prose-sm">No Policy.</p>{/if}
			</Section>
		</div>
		{/if}

		<div id="rules">
			{#if o.checksFailing.length}
				<Section title="Checks with errors" count={o.checksFailing.length} flush>
					<CheckTable rows={o.checksFailing} />
				</Section>
			{/if}
			{#if o.runbooksFailing.length}
				<Section title="Runbooks not ready or with open breakers" count={o.runbooksFailing.length} flush>
					<RunbookTable rows={o.runbooksFailing} />
				</Section>
			{/if}
		</div>

		<Section title="Recently finished remediations" count={o.recentRemediations.length} flush>
			<RemediationTable rows={o.recentRemediations} empty="No remediation has finished yet." />
		</Section>
	{/if}
</Loading>

<style>
	.intro {
		margin: 4px 0 16px;
	}
	.filter {
		display: flex;
		align-items: center;
		gap: 12px;
		margin-bottom: 14px;
		font-size: 13px;
	}
	.tiles {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
		gap: 12px;
		margin-bottom: 16px;
	}
	.tile {
		display: flex;
		flex-direction: column;
		gap: 2px;
		padding: 14px 16px;
		font-size: 13px;
	}
	.tile:hover {
		background: var(--surface-2);
	}
	.tile strong {
		font-size: 26px;
		font-weight: 650;
	}
	.tile.alert {
		border-left: 4px solid var(--st-high);
	}
	.small {
		font-size: 12px;
	}
	#rules > :global(section) {
		margin-bottom: 16px;
	}
	.empty {
		padding: 4px 16px 14px;
	}
</style>
