<script lang="ts">
	import { page } from '$app/state';
	import Events from '#lib/components/Events.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import Pill from '#lib/components/Pill.svelte';
	import Section from '#lib/components/Section.svelte';
	import Time from '#lib/components/Time.svelte';
	import Yaml from '#lib/components/Yaml.svelte';
	import { api } from '#lib/api.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { between, datetime, href, targetText } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import { tone } from '#lib/status.ts';
	import type { Detail } from '#lib/types.ts';

	const name = $derived(page.params.name ?? '');
	const f = new Fetcher<Detail>();
	$effect(() => {
		live.cluster;
		const n = name;
		f.run(() => api<Detail>('groups/' + encodeURIComponent(n)), n);
	});
	const d = $derived(f.data);
	const g = $derived(d?.group);
	const members = $derived(d?.members ?? []);
</script>

<svelte:head><title>{name} · Incident groups · Kuratio</title></svelte:head>

<p class="crumb"><a href="/groups">Incident groups</a> /</p>
<h1 class="page-title mono">{name}</h1>

<Loading {f}>
	{#if d && g}
		<div class="head">
			{#if g.end}<Pill tone="ok" text="all faults gone" />{:else}<Pill tone="warn" text="faults present" />{/if}
			{#if g.severity}<Pill tone={tone('severity', g.severity)} text={g.severity} />{/if}
			<span>{g.count} {g.count === 1 ? 'incident' : 'incidents'}</span>
			<span class="muted">began</span>
			<Time iso={g.start ?? g.created} />
			{#if g.end}<span class="muted">lasted</span> {between(g.start, g.end)}{/if}
		</div>
		<p class="prose-sm intro">
			These faults began at about the same time. Kuratio only looks at the time: the first one need not be the cause, and
			some may have nothing to do with the others.
		</p>

		<Section title="Incidents, the one seen first on top" count={g.count} flush>
			<div class="scroll-x">
				<table class="table">
					<thead>
						<tr>
							<th class="r">Began</th><th>Incident</th><th>Target</th><th>Severity</th><th class="col-md">Check</th><th
								class="col-md">Domain</th
							><th class="col-lg">Node</th><th>Fault</th><th>Phase now</th>
						</tr>
					</thead>
					<tbody>
						{#each members as m (m.name)}
							<tr class={{ done: m.end }}>
								<td class="r num" title={datetime(m.start)}>+{between(g.start, m.start)}</td>
								<td class="name">
									{#if m.exists}<a class="link mono" href={href('incidents', m.name)}>{m.name}</a>{:else}<span class="mono"
											>{m.name}</span
										>{/if}
								</td>
								<td class="target">{targetText(m.target)}</td>
								<td>{#if m.severity}<Pill tone={tone('severity', m.severity)} text={m.severity} />{/if}</td>
								<td class="col-md"><a class="link mono" href={href('checks', m.check)}>{m.check}</a></td>
								<td class="col-md">{m.domain}</td>
								<td class="mono col-lg">{m.node ?? ''}</td>
								<td>{m.end ? `gone after ${between(m.start, m.end)}` : 'present'}</td>
								<td>
									{#if m.phase}<Pill tone={tone('incident', m.phase)} text={m.phase} />{:else}<span class="muted"
											>{m.exists ? 'has a later fault' : 'deleted'}</span
										>{/if}
								</td>
							</tr>
						{/each}
					</tbody>
				</table>
			</div>
			{#if g.count > g.listed}
				<p class="muted prose-sm more">Kuratio lists only {g.listed} of the {g.count} incidents.</p>
			{/if}
		</Section>

		<Section title="Events" count={d.events.length}><Events events={d.events} error={d.eventsError} /></Section>
		<Yaml yaml={d.yaml} />
	{/if}
</Loading>

<style>
	.head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 8px;
		margin: 8px 0 12px;
		font-size: 13.5px;
	}
	.intro {
		margin-bottom: 16px;
	}
	.name {
		overflow-wrap: anywhere;
	}
	.more {
		padding: 10px 16px 14px;
	}
</style>
