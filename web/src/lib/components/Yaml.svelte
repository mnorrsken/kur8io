<script lang="ts">
	let { yaml }: { yaml: string } = $props();
	let open = $state(false);
	let copied = $state(false);

	async function copy() {
		try {
			await navigator.clipboard.writeText(yaml);
			copied = true;
			setTimeout(() => (copied = false), 1500);
		} catch {
			/* clipboard blocked */
		}
	}
</script>

{#snippet simple()}<pre class="block">{yaml}</pre>{/snippet}

<details class="card pad" bind:open>
	<summary class="section-title">YAML</summary>
	<div class="bar"><button class="btn" onclick={copy}>{copied ? 'Copied' : 'Copy'}</button></div>
	{#if open}
		{#await import('./CodeEditor.svelte')}
			{@render simple()}
		{:then { default: CodeEditor }}
			<CodeEditor text={yaml} label="YAML" readonly />
		{:catch}
			{@render simple()}
		{/await}
	{/if}
</details>

<style>
	summary {
		cursor: pointer;
		margin: 0;
	}
	.bar {
		display: flex;
		justify-content: flex-end;
		margin: 8px 0;
	}
</style>
