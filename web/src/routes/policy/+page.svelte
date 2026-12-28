<script lang="ts">
	import Conditions from '#lib/components/Conditions.svelte';
	import DomainModes from '#lib/components/DomainModes.svelte';
	import EditLink from '#lib/components/EditLink.svelte';
	import Events from '#lib/components/Events.svelte';
	import Loading from '#lib/components/Loading.svelte';
	import Maintenance from '#lib/components/Maintenance.svelte';
	import Mode from '#lib/components/Mode.svelte';
	import Pill from '#lib/components/Pill.svelte';
	import Section from '#lib/components/Section.svelte';
	import Value from '#lib/components/Value.svelte';
	import Yaml from '#lib/components/Yaml.svelte';
	import { clusterPolicy } from '#lib/api.ts';
	import { Fetcher } from '#lib/fetcher.svelte.ts';
	import { duration, href } from '#lib/format.ts';
	import { live } from '#lib/live.svelte.ts';
	import { nodeAgentOff, pluginActionAllowed, tone } from '#lib/status.ts';
	import type { Detail, PolicyObject } from '#lib/types.ts';

	const f = new Fetcher<Detail<PolicyObject> | null>();
	$effect(() => {
		live.cluster;
		f.run(clusterPolicy, 'cluster');
	});
	const d = $derived(f.data);
	const o = $derived(d?.object);
	const spec = $derived(o?.spec ?? {});
	const st = $derived(o?.status ?? {});
</script>

<svelte:head><title>Policy · Kuratio</title></svelte:head>

<h1 class="page-title">Policy</h1>
<div class="intro">
	<p class="prose-sm">The cluster Policy: what Kuratio may do in each domain, and its limits.</p>
	{#if o}<EditLink resource="policies" name="cluster" />{/if}
</div>

{#if f.data === null && !f.loading && !f.error}
	<p class="banner warn">
		There is no Policy named <span class="mono">cluster</span>. Without it every domain observes: Kuratio records
		incidents and changes nothing.
	</p>
{:else}
	<Loading {f}>
		{#if d && o}
			{#if d.paused}
				<p class="banner warn">Paused: Kuratio runs no action anywhere until the Policy is unpaused.</p>
			{/if}

			{#if nodeAgentOff(o)}
				<p class="banner info">Kuratio says: {nodeAgentOff(o)}.</p>
			{/if}

			{#if spec.autoApprove?.includes('*')}
				<p class="banner warn">
					Every high-risk runbook is auto-approved: in a domain in enforce, none of them waits for a human.
				</p>
			{/if}

			<Section title="Domains" flush>
				<p class="prose-sm lead">
					Default mode <Mode mode={spec.defaultMode ?? 'observe'} source="default" />. A domain moves to enforce only after
					{duration(spec.soakPeriod ?? '168h')} in suggest with no failed or rejected remediation.
				</p>
				<p class="prose-sm lead">
					High-risk runbooks that run without approval in enforce:
					{#each spec.autoApprove ?? [] as r, i (r)}{#if i > 0}, {/if}{#if r === '*'}all{:else}<a
								class="link mono"
								href={href('runbooks', r)}>{r}</a
							>{/if}{:else}none{/each}.
				</p>
				<DomainModes policy={o} />
			</Section>

			<div class="grid2">
				<Section title="Nodes in maintenance" count={st.maintenance?.length ?? 0}>
					<Maintenance policy={o} />
					<p class="muted prose-sm note">
						A node back from a reboot settles for {duration(spec.settlePeriod ?? '5m')}.
					</p>
				</Section>
				<Section title="Rate limits">
					<dl class="kv">
						<dt>Actions per hour</dt>
						<dd class="num">{spec.rateLimits?.maxActionsPerHour ?? 'default'}</dd>
						<dt>Backoff</dt>
						<dd>
							{duration(spec.rateLimits?.backoffBase) || 'default'} up to {duration(spec.rateLimits?.backoffMax) ||
								'default'}
						</dd>
						<dt>Breaker opens after</dt>
						<dd class="num">{spec.rateLimits?.circuitBreakerFailures ?? 'default'} failed verifications</dd>
						{#if spec.volumeExpansion?.maxSize}
							<dt>Volumes grow up to</dt>
							<dd><span class="mono">{spec.volumeExpansion.maxSize}</span> unless the claim sets its own size</dd>
						{/if}
					</dl>
				</Section>
			</div>

			<div class="grid2">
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
						<p class="muted prose-sm note">No action runs inside a window.</p>
					{:else}
						<p class="muted prose-sm">None.</p>
					{/if}
				</Section>
				<Section title="Exclusions">
					<dl class="kv">
						<dt>Namespaces</dt>
						<dd class="mono">{spec.exclusions?.namespaces?.join(', ') || 'none'}</dd>
						<dt>Nodes</dt>
						<dd>
							{#if spec.exclusions?.nodeSelector}<Value value={spec.exclusions.nodeSelector} />{:else}none{/if}
						</dd>
					</dl>
				</Section>
				<Section title="Infrastructure namespaces" count={spec.infraNamespaces?.length ?? 0}>
					<p class="mono">{spec.infraNamespaces?.join(', ') || 'none'}</p>
					<p class="muted prose-sm note">
						The rules about resource limits and quotas look at these, and always at kube-system and Kuratio's own
						namespace. Needs Kuratio v0.7.0.
					</p>
				</Section>
			</div>

			<div class="grid2">
				<Section title="Notification">
					<dl class="kv">
						<dt>Webhook</dt>
						<dd>
							{#if spec.notification?.webhookURL}
								from Secret <span class="mono">{spec.notification.webhookURL.name}</span>, key
								<span class="mono">{spec.notification.webhookURL.key}</span>
							{:else}none{/if}
						</dd>
						<dt>Alertmanager</dt>
						<dd class="mono">{spec.notification?.alertmanagerURL || 'none'}</dd>
					</dl>
				</Section>
			</div>
			<Section title="Plugins" count={st.plugins?.length ?? 0}>
				{#if st.plugins?.length}
					<div class="scroll-x">
						<table class="table">
							<thead><tr><th>Plugin</th><th>Scope</th><th>Node</th><th>Version</th><th>Probes</th><th>Actions</th></tr></thead>
							<tbody>
								{#each st.plugins as p (p.name + '/' + p.node)}
									<tr>
										<td class="mono">
											{p.name}
											{#if p.error}<Pill tone="bad" text="error" title={p.error} />{/if}
										</td>
										<td>{p.scope ?? 'Node'}</td>
										<td class="mono">{p.node}</td>
										<td>{p.version ?? ''}</td>
										<td class="mono">{p.probes?.join(', ') ?? ''}</td>
										<td>
											{#each p.actions ?? [] as a (a.name)}
												<span class="act"
													><span class="mono">{a.name}</span>
													<Pill tone={tone('risk', a.risk)} text={a.risk} />
													{#if !pluginActionAllowed(o, p.name, a.name)}<Pill
															tone="none"
															text="not allowed"
															title="the Policy's spec.plugins does not list this action, so no runbook may run it"
														/>{/if}</span
												>
											{/each}
										</td>
									</tr>
								{/each}
							</tbody>
						</table>
					</div>
				{:else}
					<p class="muted prose-sm">No plugin has registered.</p>
				{/if}
			</Section>

			<Section title="Conditions"><Conditions conditions={st.conditions} /></Section>
			<Section title="Events" count={d.events.length}><Events events={d.events} error={d.eventsError} /></Section>
			<Yaml yaml={d.yaml} />
		{/if}
	</Loading>
{/if}

<style>
	.intro {
		display: flex;
		align-items: center;
		gap: 12px;
		margin: 4px 0 16px;
	}
	.lead {
		padding: 6px 16px 10px;
	}
	.note {
		margin-top: 8px;
	}
	.act {
		display: inline-flex;
		flex-wrap: wrap;
		gap: 6px;
		align-items: center;
		margin-right: 10px;
	}
</style>
