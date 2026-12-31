<script lang="ts">
	// Approve or reject a remediation that waits for a human, as the signed-in
	// user. What it will do is shown next to the button that says yes.
	import { api, post } from '../api';
	import { app } from '../app.svelte';
	import { href, targetText } from '../format';
	import { loginHref, renewLogin } from '../login';
	import { objectPath } from '../namespace';
	import { tone } from '../status';
	import type { RemediationDetail, UserState } from '../types';
	import Pill from './Pill.svelte';

	let { d, onanswer }: { d: RemediationDetail; onanswer: () => void } = $props();

	const o = $derived(d.object);
	const name = $derived(o.metadata.name);
	const namespace = $derived(o.metadata.namespace);
	const page = $derived(href('remediations', name, namespace));
	const path = $derived('me/' + objectPath('remediations', name, namespace) + '/approval');
	const joined = $derived(d.incidents ?? []);
	const steps = $derived(d.runbookObject?.spec?.steps ?? []);

	let access = $state<UserState | null>(null);
	let answer = $state<'Approved' | 'Rejected' | null>(null);
	let sending = $state(false);
	let renewing = $state(false);
	let sent = $state(false);
	let error = $state('');

	// The login for changes ends before the one for reading. The provider can
	// often renew it without asking, and then the page just loads again.
	async function loadAccess() {
		const s = await api<UserState>(path);
		// In Kuratio Workloads there is one login, for reading too.
		renewing = !app.workloads && renewLogin(s.state, page);
		access = s;
	}

	$effect(() => {
		loadAccess().catch((e) => (error = String(e.message ?? e)));
	});

	async function choose(a: 'Approved' | 'Rejected') {
		sending = true;
		error = '';
		try {
			// The login may have ended since the page was opened.
			await loadAccess();
			if (access?.state === 'ok') answer = a;
		} catch (e) {
			error = e instanceof Error ? e.message : String(e);
		} finally {
			sending = false;
		}
	}

	async function send() {
		if (!answer || sending) return;
		sending = true;
		error = '';
		try {
			await post(path, { approval: answer, uid: o.metadata.uid });
			sent = true;
			onanswer();
		} catch (e) {
			error = e instanceof Error ? e.message : String(e);
			// The login may have ended, or somebody else answered.
			await loadAccess().catch(() => {});
			onanswer();
		} finally {
			sending = false;
			answer = null;
		}
	}
</script>

<section class="card pad approval" aria-label="Approval">
	<h2 class="section-title">This remediation waits for a human</h2>
	<dl class="kv">
		{#if d.checkDescription}<dt>What is wrong</dt>
			<dd class="text">{d.checkDescription}</dd>{/if}
		{#if d.runbookObject?.spec?.description}<dt>What it does</dt>
			<dd class="text">{d.runbookObject.spec.description}</dd>{/if}
		<dt>Risk</dt>
		<dd><Pill tone={tone('risk', o.spec?.risk)} text={o.spec?.risk ?? 'not known'} /></dd>
		<dt>Target</dt>
		<dd>{targetText(o.spec?.target)}</dd>
		{#if o.spec?.nodeName}<dt>Node</dt>
			<dd class="mono">{o.spec.nodeName}</dd>{/if}
		{#if joined.length}<dt>For incidents</dt>
			<dd>
				{#each [o.spec?.incidentRef ?? '', ...joined.map((i) => i.name)] as n (n)}
					<div><a class="link mono" href={href('incidents', n, namespace)}>{n}</a></div>
				{/each}
			</dd>{/if}
		<dt>Steps</dt>
		<dd>
			{#each steps as s, i (s.name)}{i ? ', then ' : ''}<span class="mono">{s.name}</span>
				<span class="muted">({s.action.type})</span>{:else}not known: the runbook is gone{/each}
		</dd>
		{#if o.spec?.dryRun}<dt>Dry run</dt>
			<dd>yes, nothing is changed</dd>{/if}
		{#if d.evidence?.length}<dt>Evidence</dt>
			<dd class="value">
				{#each d.evidence as e (e.name)}<div><span class="mono muted">{e.name}</span> {e.value}</div>{/each}
			</dd>{/if}
	</dl>

	{#if error}<p class="banner bad" role="alert">{error}</p>{/if}

	{#if sent}
		<p class="prose-sm" role="status">Your answer is saved. Waiting for the cluster to show it.</p>
	{:else if access?.state === 'ok'}
		{#if answer}
			<p class="prose-sm">
				{#if answer === 'Approved'}
					Approve it? Kuratio may start at once. Its safety rules still apply.
				{:else}
					Reject it? Kuratio will not run this remediation.
				{/if}
				{#if joined.length}The answer counts for all {joined.length + 1} incidents.{/if}
				The answer cannot be changed.
			</p>
			<div class="row">
				<button class="btn primary" onclick={send} disabled={sending}>
					{answer === 'Approved' ? 'Yes, approve' : 'Yes, reject'}
				</button>
				<button class="btn" onclick={() => (answer = null)} disabled={sending}>Cancel</button>
			</div>
		{:else}
			<div class="row">
				<button class="btn" onclick={() => choose('Approved')} disabled={sending}>Approve…</button>
				<button class="btn" onclick={() => choose('Rejected')} disabled={sending}>Reject…</button>
				<span class="muted">as {access.user}</span>
			</div>
		{/if}
	{:else if renewing}
		<p class="prose-sm" role="status">Renewing your login…</p>
	{:else if access?.state === 'signin'}
		<p class="prose-sm">
			To approve or reject, <a
				class="link"
				href={loginHref(page)}
				data-sveltekit-reload>sign in again</a
			>. Your login for changes has ended.
		</p>
	{:else if access?.state === 'denied'}
		<p class="prose-sm">You cannot answer it here: {access.message}.</p>
	{:else if access?.state === 'off'}
		<p class="prose-sm">
			Approvals are not turned on in this UI. Set <span class="code">spec.approval</span> with kubectl.
		</p>
	{/if}
</section>

<style>
	.approval {
		margin-bottom: 18px;
		border-color: var(--accent);
		display: flex;
		flex-direction: column;
		gap: 12px;
	}
	.approval .section-title,
	.approval .banner {
		margin-bottom: 0;
	}
	.row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 10px;
		font-size: 13px;
	}
	.value,
	.text {
		overflow-wrap: anywhere;
	}
	.text {
		max-width: 80ch;
	}
	.primary {
		border-color: var(--accent);
		background: var(--accent-wash);
		color: var(--accent-ink);
		font-weight: 600;
	}
	.btn:disabled {
		opacity: 0.6;
	}
</style>
