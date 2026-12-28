<script lang="ts">
	import type { Tone } from '../status';

	let { tone = 'none', text, title }: { tone?: Tone; text: string; title?: string } = $props();
</script>

<span class="pill {tone}" {title}><span class="dot"></span>{text}</span>
