<script lang="ts">
	import '../app.css';
	import { page } from '$app/state';
	import { onMount } from 'svelte';
	import { api } from '#lib/api.ts';
	import { app } from '#lib/app.svelte.ts';
	import { live } from '#lib/live.svelte.ts';
	import { namespaceQuery, pagePath } from '#lib/namespace.ts';
	import type { LayoutProps } from './$types';

	let { children }: LayoutProps = $props();
	let menu = $state(false);
	let theme = $state<'auto' | 'light' | 'dark'>('auto');
	let user = $state<{ name?: string; email?: string } | null>(null);

	// Kuratio Workloads has no nodes, groups or plugins, and a Policy per
	// namespace. The namespace filter stays on between its pages.
	const all = [
		{ href: '/', label: 'Overview', exact: true, workloads: true },
		{ href: '/incidents', label: 'Incidents', workloads: true },
		{ href: '/groups', label: 'Incident groups' },
		{ href: '/remediations', label: 'Remediations', workloads: true },
		{ href: '/nodes', label: 'Nodes' }
	];
	const allRules = [
		{ href: '/checks', label: 'Checks', workloads: true },
		{ href: '/runbooks', label: 'Runbooks', workloads: true },
		{ href: '/policy', label: 'Policy' },
		{ href: '/policies', label: 'Policies', workloads: true, cluster: false, namespaces: true },
		{ href: '/catalog', label: 'Catalog', workloads: true }
	];
	const nav = $derived(all.filter((n) => n.workloads || !app.workloads));
	const ruleNav = $derived(allRules.filter((n) => (app.workloads ? n.workloads : n.cluster !== false)));
	const query = $derived(app.workloads ? namespaceQuery(page.url.searchParams) : '');

	function isActive(href: string, exact = false) {
		const p = pagePath(page.url.pathname);
		return exact ? p === href : p === href || p.startsWith(href + '/');
	}

	onMount(() => {
		live.start();
		api<{ version: string; fixture: boolean; editing: boolean; workloads: boolean }>('version')
			.then((v) => Object.assign(app, v))
			.catch(() => {})
			.finally(() => (app.ready = true));
		// Only answers when OIDC login is enabled.
		fetch('/auth/me')
			.then((r) => (r.ok ? r.json() : null))
			.then((u) => (user = u))
			.catch(() => {});
		try {
			const t = localStorage.getItem('kur8io-ui-theme');
			if (t === 'light' || t === 'dark') theme = t;
		} catch {
			/* storage blocked */
		}
	});

	function cycleTheme() {
		theme = theme === 'auto' ? 'dark' : theme === 'dark' ? 'light' : 'auto';
		if (theme === 'auto') delete document.documentElement.dataset.theme;
		else document.documentElement.dataset.theme = theme;
		try {
			if (theme === 'auto') localStorage.removeItem('kur8io-ui-theme');
			else localStorage.setItem('kur8io-ui-theme', theme);
		} catch {
			/* storage blocked */
		}
	}

	$effect(() => {
		page.url.pathname;
		menu = false;
	});
</script>

<svelte:head>
	<title>Kuratio</title>
</svelte:head>

<div class="shell">
	<header class="mobile">
		<button class="burger" onclick={() => (menu = !menu)} aria-label="Menu">☰</button>
		<a href="/" class="brand">Kuratio</a>
	</header>
	<nav class:open={menu}>
		<a href="/" class="brand desktop">
			<img src="/favicon.svg" alt="" width="22" height="22" />
			Kuratio{#if app.workloads}{' '}Workloads{/if}
		</a>
		<ul>
			{#each app.ready ? nav : [] as n (n.href)}
				<li><a href={n.href + query} class:active={isActive(n.href, n.exact)}>{n.label}</a></li>
			{/each}
		</ul>
		<div class="navhead">Rules</div>
		<ul>
			{#each app.ready ? ruleNav : [] as n (n.href)}
				<li><a href={n.href + (n.namespaces ? query : '')} class:active={isActive(n.href)}>{n.label}</a></li>
			{/each}
		</ul>
		{#if user}
			<div class="user">
				<span class="trunc" title={user.email}>{user.name || user.email}</span>
				<a href="/auth/logout" data-sveltekit-reload>Sign out</a>
			</div>
		{/if}
		<div class="foot">
			<span class="live" class:on={live.connected} title={live.connected ? 'Live updates on' : 'Live updates off'}
				><span class="dot"></span>{live.connected ? 'Live' : 'Offline'}</span
			>
			<button class="theme" onclick={cycleTheme} title="Theme: {theme}">
				{theme === 'auto' ? 'Auto' : theme === 'dark' ? 'Dark' : 'Light'}
			</button>
			{#if app.version}<span class="ver">{app.version}</span>{/if}
		</div>
	</nav>
	<main>
		{#if app.fixture}
			<p class="banner info fixture">Fixture mode: this is a made-up cluster, not a real one.</p>
		{/if}
		{#if app.ready}{@render children()}{/if}
	</main>
</div>

<style>
	.shell {
		display: grid;
		grid-template-columns: 228px minmax(0, 1fr);
		min-height: 100vh;
	}
	nav {
		position: sticky;
		top: 0;
		height: 100vh;
		display: flex;
		flex-direction: column;
		gap: 14px;
		padding: 18px 14px;
		background: var(--nav);
		color: var(--nav-ink-2);
	}
	nav :focus-visible,
	.mobile :focus-visible {
		outline-color: var(--nav-on);
	}
	.brand {
		display: flex;
		align-items: center;
		gap: 9px;
		font-weight: 650;
		font-size: 16px;
		letter-spacing: -0.01em;
		padding: 0 4px;
		color: var(--nav-ink);
	}
	ul {
		display: flex;
		flex-direction: column;
		gap: 1px;
	}
	.navhead {
		font-size: 11px;
		font-weight: 600;
		letter-spacing: 0.04em;
		text-transform: uppercase;
		padding: 0 10px;
		margin-bottom: -8px;
	}
	ul a {
		display: block;
		padding: 7px 10px;
		border-radius: 6px;
		font-size: 13.5px;
	}
	ul a:hover {
		background: rgba(255, 255, 255, 0.07);
		color: var(--nav-ink);
	}
	ul a.active {
		background: rgba(255, 255, 255, 0.13);
		box-shadow: inset 3px 0 var(--nav-on);
		color: var(--nav-ink);
		font-weight: 550;
	}
	.user {
		margin-top: auto;
		display: flex;
		justify-content: space-between;
		gap: 8px;
		font-size: 12.5px;
		padding: 0 4px;
	}
	.user a {
		color: var(--nav-ink);
		text-decoration: underline;
		text-underline-offset: 3px;
		flex: none;
	}
	.user + .foot {
		margin-top: 0;
	}
	.foot {
		margin-top: auto;
		display: flex;
		align-items: center;
		gap: 10px;
		font-size: 12px;
		padding: 0 4px;
	}
	.live {
		display: inline-flex;
		align-items: center;
		gap: 6px;
	}
	.live .dot {
		width: 7px;
		height: 7px;
		border-radius: 999px;
		background: var(--nav-ink-2);
		opacity: 0.5;
	}
	.live.on .dot {
		background: var(--nav-on);
		opacity: 1;
	}
	.theme {
		border: 1px solid var(--nav-line);
		border-radius: 5px;
		padding: 1px 7px;
	}
	.ver {
		margin-left: auto;
	}
	.fixture {
		margin-bottom: 16px;
	}
	main {
		padding: 24px 28px 48px;
		min-width: 0;
		max-width: 1440px;
	}
	.mobile {
		display: none;
	}
	@media (max-width: 860px) {
		.shell {
			grid-template-columns: minmax(0, 1fr);
		}
		.mobile {
			display: flex;
			align-items: center;
			gap: 10px;
			padding: 10px 16px;
			background: var(--nav);
			color: var(--nav-ink);
			position: sticky;
			top: 0;
			z-index: 20;
		}
		.burger {
			font-size: 18px;
			width: 32px;
			height: 32px;
		}
		.desktop {
			display: none;
		}
		nav {
			display: none;
			position: fixed;
			top: 53px;
			left: 0;
			right: 0;
			bottom: 0;
			height: auto;
			z-index: 40;
		}
		nav.open {
			display: flex;
		}
		main {
			padding: 16px 16px 40px;
		}
	}
</style>
