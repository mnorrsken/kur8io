<script lang="ts">
	import Pill from './Pill.svelte';
	import { modeHelp, modeSourceHelp, tone } from '../status';

	let { mode, source }: { mode?: string; source?: string } = $props();
	const title = $derived([modeHelp(mode), modeSourceHelp(source)].filter(Boolean).join('; '));
</script>

{#if mode}<Pill tone={tone('mode', mode)} text={mode} {title} />{/if}
