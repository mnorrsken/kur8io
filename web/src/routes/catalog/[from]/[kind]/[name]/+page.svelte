<script lang="ts">
	import { page } from '$app/state';
	import FieldTable from '#lib/components/FieldTable.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import Pill from '#lib/components/Pill.svelte';
	import Section from '#lib/components/Section.svelte';
	import { api } from '#lib/api.ts';
	import { availableHelp, expressionsFor, findEntry } from '#lib/catalog.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { href } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import { tone } from '#lib/status.ts';
	import type { Catalog } from '#lib/types.ts';

	const f = new Fetcher<Catalog>();
	$effect(() => {
		live.cluster;
		f.run(() => api<Catalog>('catalog'), 'catalog');
	});
	const name = $derived(page.params.name ?? '');
	const e = $derived(findEntry(f.data?.entries ?? [], page.params.from, page.params.kind, name));
	const available = $derived(e && availableHelp(e.available, e.from));
	const expressions = $derived(e ? expressionsFor(e, f.data?.expressions ?? []) : []);
</script>

<svelte:head><title>{name} · Catalog · Kuratio</title></svelte:head>

<p class="crumb"><a href="/catalog">Catalog</a> /</p>
<h1 class="page-title mono">{name}</h1>

<Loading {f}>
	{#if e}
		<div class="head">
			<span class="pill">{e.kind}</span>
			<span class="muted">from</span>
			{e.from === 'core' ? 'Kuratio itself' : `the plugin ${e.from}`}
			{#if e.runsIn.length}<span class="muted">runs in</span> {e.runsIn.join(' or ')}{/if}
			{#if e.risk}<Pill
					tone={tone('risk', e.risk)}
					text="{e.risk} risk"
					title="a runbook with this action has at least this risk"
				/>{/if}
			{#if e.offline}<span class="pill" title="a runbook with this action may run while the API is down">offline</span>{/if}
			{#if available}<Pill tone={available.tone} text={available.short} title={available.text} />{/if}
		</div>
		{#if e.available === 'noPlugin' || e.available === 'notOffered' || e.available === 'notAllowed'}
			<p class="banner info">{available?.text}</p>
		{/if}
		{#if !e.known}
			<p class="banner info">
				This catalog does not describe it: it belongs to a plugin that does not ship with Kuratio, or to another version of
				Kuratio.
			</p>
		{:else}
			<Section title="What it does">
				<p class="prose-sm">{e.description}</p>
				<dl class="kv about">
					{#if e.target}
						<dt>{e.kind === 'Action' ? 'Works on' : 'Incidents are about'}</dt>
						<dd>{e.target}</dd>
					{/if}
					{#if e.ok}
						<dt><span class="mono">result.ok</span> is true when</dt>
						<dd>{e.ok}</dd>
					{/if}
				</dl>
				{#if e.notes.length}
					<ul class="notes prose-sm">
						{#each e.notes as n (n)}<li>{n}</li>{/each}
					</ul>
				{/if}
			</Section>
			{#if e.example}
				<Section title="Example"><pre class="block">{e.example}</pre></Section>
			{/if}
			{#if e.params.length}
				<Section title="Parameters" count={e.params.length} flush>
					{#if e.paramsIn}<p class="muted prose-sm lead">Under <span class="mono">{e.paramsIn}</span>.</p>{/if}
					<FieldTable rows={e.params} params />
				</Section>
			{/if}
			{#if e.results.length}
				<Section title="Fields of result" count={e.results.length} flush>
					<p class="muted prose-sm lead">
						Read them in <span class="mono">faultWhen</span> and in evidence, such as
						<span class="mono">result.{e.results[0].name}</span>.
					</p>
					<FieldTable rows={e.results} />
				</Section>
			{/if}
		{/if}
		<Section title="Used by" count={e.checks.length + e.runbooks.length}>
			{#if e.checks.length + e.runbooks.length}
				<dl class="kv">
					{#if e.checks.length}
						<dt>Checks</dt>
						<dd>
							{#each e.checks as c, i (c)}{#if i > 0}, {/if}<a class="link mono" href={href('checks', c)}>{c}</a>{/each}
						</dd>
					{/if}
					{#if e.runbooks.length}
						<dt>Runbooks</dt>
						<dd>
							{#each e.runbooks as r, i (r)}{#if i > 0}, {/if}<a class="link mono" href={href('runbooks', r)}>{r}</a>{/each}
						</dd>
					{/if}
				</dl>
			{:else}
				<p class="muted prose-sm">No rule in this cluster uses it.</p>
			{/if}
		</Section>
		{#each expressions as x (x.where + (x.sources?.join() ?? ''))}
			<Section title="Variables in {x.where}" flush><FieldTable rows={x.variables} /></Section>
		{/each}
	{:else}
		<p class="banner warn">The catalog has no such entry.</p>
	{/if}
</Loading>

<style>
	.head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 8px;
		margin: 8px 0 18px;
		font-size: 13.5px;
	}
	.about {
		margin-top: 10px;
	}
	.notes {
		list-style: disc;
		padding-left: 18px;
		margin-top: 10px;
	}
	.lead {
		padding: 0 16px 6px;
	}
</style>
