<script lang="ts">
	import { celTokens } from '../cel';

	let { expr = '' }: { expr?: string } = $props();
</script>

<span class="code">{#each celTokens(expr) as t, i (i)}{#if t.kind}<span class={t.kind}>{t.text}</span>{:else}{t.text}{/if}{/each}</span>

<style>
	.string {
		color: var(--code-string);
	}
	.literal {
		color: var(--code-literal);
	}
	.function {
		color: var(--code-function);
	}
	.operator,
	.comment {
		color: var(--muted);
	}
</style>
