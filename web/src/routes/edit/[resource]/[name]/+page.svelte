<script lang="ts">
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import RuleHelp from '#lib/components/RuleHelp.svelte';
	import { api, APIError, post } from '#lib/api.ts';
	import { dropDraft, readDraft, saveDraft } from '#lib/draft.ts';
	import { helpAt, type RuleContext, type Schema } from '#lib/rulehelp.ts';
	import type { Catalog, CheckRow, Editable, EditResult, RunbookRow } from '#lib/types.ts';

	const resource = $derived(page.params.resource ?? '');
	const name = $derived(page.params.name ?? '');
	const id = $derived(`${resource}/${encodeURIComponent(name)}`);
	const back = $derived(resource === 'policies' ? '/policy' : '/' + id);

	let object = $state<Editable | null>(null);
	let text = $state('');
	let ctx = $state.raw<RuleContext>();
	let cursor = $state({ line: 0, col: 0 });
	let review = $state<EditResult | null>(null);
	let busy = $state(false);
	let error = $state('');
	let note = $state('');

	const changed = $derived(object?.yaml !== undefined && text !== object.yaml);
	const help = $derived(ctx && helpAt(ctx, text, cursor.line, cursor.col));
	const comments = $derived(/(^|\s)#/m.test(text));
	const message = (e: unknown) => (e instanceof Error ? e.message : String(e));

	$effect(() => {
		const of = id;
		object = null;
		review = null;
		ctx = undefined;
		error = note = '';
		api<Editable>('me/edit/' + of)
			.then((o) => {
				if (of !== id) return;
				const draft = readDraft(of);
				text = o.yaml ?? '';
				if (o.state === 'ok' && draft && draft.text !== o.yaml) {
					text = draft.text;
					note = 'This is your text from before. It is not saved yet.';
					if (draft.version !== o.version) note += ' The object has changed since then, so look at the changes with care.';
				}
				object = o;
			})
			.catch((e) => of === id && (error = message(e)));
		loadHelp(of);
	});

	// Without help the editor still works, so nothing here is an error.
	async function loadHelp(of: string) {
		const or = <T,>(p: Promise<T>) => p.catch(() => undefined);
		const [spec, catalog, checks, runbooks] = await Promise.all([
			or(api<Schema>('schemas/' + resource)),
			or(api<Catalog>('catalog')),
			or(api<CheckRow[]>('checks')),
			or(api<RunbookRow[]>('runbooks'))
		]);
		if (spec && of === id) ctx = { spec, catalog, checks, runbooks };
	}

	// The text outlives a new login and a look at another page.
	$effect(() => {
		if (!object?.version) return;
		if (changed) saveDraft(id, { text, version: object.version });
		else dropDraft(id);
	});

	async function send(dryRun: boolean) {
		const from = object;
		if (busy || !from) return;
		busy = true;
		error = '';
		try {
			const res = await post<EditResult>('me/edit/' + id, { yaml: text, version: from.version, dryRun });
			if (dryRun) {
				review = res;
				note = '';
			} else {
				dropDraft(id);
				// Nothing is left to save as a draft.
				object = null;
				await goto(back);
			}
		} catch (e) {
			review = null;
			error = message(e);
			// Somebody changed it, or the login has ended: keep the text, and
			// compare it with the object as it is now.
			const now = e instanceof APIError && (e.status === 409 || e.status === 403) && (await api<Editable>('me/edit/' + id).catch(() => null));
			if (now) {
				if (now.state === 'ok' && now.version !== from.version) {
					error += '. Your text is still here. Review it again: the comparison is now with the new version, and what they changed would go back unless you add it.';
				}
				object = now.state === 'ok' ? now : { ...from, state: now.state, message: now.message, user: now.user };
			}
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head><title>Edit {name} · Kuratio</title></svelte:head>

<p class="crumb"><a href={back}>{resource === 'policies' ? 'Policy' : name}</a> /</p>
<h1 class="page-title">Edit <span class="mono">{name}</span></h1>

{#if error}<p class="banner bad error" role="alert">{error}</p>{/if}
{#if note}<p class="banner info" role="status">{note}</p>{/if}

{#if object?.state === 'signin'}
	<p class="banner warn">
		To change it, <a class="link" href={'/auth/login?rd=' + encodeURIComponent(page.url.pathname)} data-sveltekit-reload
			>sign in again</a
		>. Your login for changes has ended.{#if changed}{' '}Your text is kept in this browser tab.{/if}
	</p>
{:else if object?.state === 'off'}
	<p class="banner warn">Editing is not turned on in this UI.</p>
{:else if object?.state === 'denied'}
	<p class="banner warn">You cannot change it here: {object.message}.</p>
{/if}

{#if object?.yaml !== undefined}
	{#await import('#lib/components/CodeEditor.svelte')}
		<p class="muted">Loading the editor…</p>
	{:then { default: CodeEditor }}
		{#if object.state === 'ok' && object.managedBy}
			<p class="banner warn">
				{object.managedBy.tool} writes this object{#if object.managedBy.name}{' '}(application
					<span class="mono">{object.managedBy.name}</span>){/if}. Its next sync puts back every field that git has. A field
				that you add, and that git does not have, stays. To keep a change, make it in git too.
			</p>
		{/if}
		{#if review}
			<section aria-label="Changes">
				{#if review.before === review.after}
					<p class="banner info">Nothing would change.</p>
				{:else}
					<p class="prose-sm lead">
						This is what saving would change. Kubernetes has checked it, but not saved it.
						{#if comments}Comments are not kept.{/if}
					</p>
					<CodeEditor text={review.after} before={review.before} label="Changes" />
				{/if}
				<div class="row">
					{#if review.before !== review.after}
						<button class="btn primary" onclick={() => send(false)} disabled={busy}>Save</button>
					{/if}
					<button class="btn" onclick={() => (review = null)} disabled={busy}>Back to editing</button>
					<span class="muted">as {object.user}</span>
				</div>
			</section>
		{/if}
		<!-- Stays there during the review, with its undo steps. -->
		<div class="edit" hidden={!!review}>
			<div class="cols">
				<div>
					<CodeEditor
						bind:text
						label="YAML of {name}"
						readonly={object.state === 'denied'}
						{ctx}
						oncursor={(line, col) => (cursor = { line, col })}
					/>
					{#if object.state === 'ok'}
						<div class="row">
							<button class="btn primary" onclick={() => send(true)} disabled={busy || !changed}>Review changes</button>
							<button class="btn" onclick={() => ((text = object?.yaml ?? ''), (error = note = ''))} disabled={busy || !changed}
								>Undo all</button
							>
							<a class="btn" href={back}>Close</a>
							<span class="muted">as {object.user}. Nothing is saved before you have seen the changes.</span>
						</div>
					{/if}
				</div>
				<RuleHelp {help} />
			</div>
		</div>
	{:catch}
		<p class="banner bad">The editor could not be loaded. Reload the page.</p>
	{/await}
{:else if !object && !error}
	<p class="muted">Loading…</p>
{/if}

<style>
	h1 {
		margin-bottom: 16px;
	}
	.banner {
		margin-bottom: 14px;
	}
	.error {
		white-space: pre-line;
		overflow-wrap: anywhere;
	}
	.lead {
		margin-bottom: 10px;
	}
	.cols,
	section {
		--editor-height: max(320px, calc(100vh - 250px));
	}
	.cols {
		display: grid;
		grid-template-columns: minmax(0, 1fr) 340px;
		gap: 14px;
		align-items: start;
	}
	@media (max-width: 1100px) {
		.cols {
			grid-template-columns: minmax(0, 1fr);
		}
	}
	.row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 10px;
		margin-top: 12px;
		font-size: 13px;
	}
	.btn:disabled {
		opacity: 0.6;
	}
	.primary {
		border-color: var(--accent);
		background: var(--accent-wash);
		color: var(--accent-ink);
		font-weight: 600;
	}
</style>
