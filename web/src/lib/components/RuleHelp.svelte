<script lang="ts">
	// What the field at the cursor means.
	import { catalogHref } from '../catalog';
	import { typeName, type Help } from '../rulehelp';
	import type { CatalogField } from '../types';

	let { help }: { help?: Help } = $props();
	const def = $derived(help?.schema.default);
	// The schema's texts are wrapped at 80 columns; only an empty line is a new paragraph.
	const flow = (s: string) => s.replace(/([^\n])\n(?=[^\n\s-])/g, '$1 ');
</script>

{#snippet list(rows: CatalogField[])}
	<ul>
		{#each rows as f (f.name)}
			<li><span class="mono">{f.name}</span> <span class="muted">{f.type}</span><br />{f.description}</li>
		{/each}
	</ul>
{/snippet}

<aside class="card pad" aria-label="Help">
	{#if help}
		<h2 class="section-title mono">{help.path}</h2>
		<p class="muted">
			{typeName(help.schema)}{help.required ? ', required' : ''}{#if def !== undefined && typeof def !== 'object'}, default
				<span class="mono">{def}</span>{/if}
		</p>
		{#if help.schema.description}<p class="text">{flow(help.schema.description)}</p>{/if}
		{#if help.schema.enum}
			<p>One of {#each help.schema.enum as v, i (v)}{i ? ', ' : ''}<span class="mono">{v}</span>{/each}.</p>
		{/if}
		{#if help.entry}
			<div class="entry">
				<a class="link mono" href={catalogHref(help.entry)} target="_blank">{help.entry.name}</a>
				{#if help.entry.description}<p class="text">{flow(help.entry.description)}</p>{/if}
			</div>
		{/if}
		{#if help.variables.length}
			<h3>It can read</h3>
			{@render list(help.variables)}
		{/if}
		{#if help.results.length}
			<h3>Fields of <span class="mono">result</span></h3>
			{@render list(help.results)}
		{/if}
		{#if help.fields.length}
			<h3>Fields</h3>
			<ul>
				{#each help.fields as f (f.name)}
					<li title={f.description}>
						<span class="mono" class:set={f.set}>{f.name}</span>
						<span class="muted">{f.type}{f.required ? ', required' : ''}{f.set ? ', set' : ''}</span>
					</li>
				{/each}
			</ul>
		{/if}
	{:else}
		<h2 class="section-title">Help</h2>
		<p>Put the cursor on a line under <span class="mono">spec</span> to see what it means.</p>
		<p class="muted">Ctrl+Space shows what can be written there.</p>
	{/if}
</aside>

<style>
	aside {
		font-size: 13px;
		margin: 0;
		max-height: var(--editor-height);
		overflow: auto;
	}
	aside > :global(* + *) {
		margin-top: 10px;
	}
	.section-title {
		margin: 0;
		overflow-wrap: anywhere;
	}
	h3 {
		font-weight: 600;
	}
	.text {
		white-space: pre-line;
	}
	.entry {
		border-left: 2px solid var(--hairline);
		padding-left: 10px;
	}
	.set {
		color: var(--muted);
	}
	li {
		padding: 2px 0;
		overflow-wrap: anywhere;
	}
</style>
