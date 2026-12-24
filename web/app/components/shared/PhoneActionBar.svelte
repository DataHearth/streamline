<script lang="ts">
	import type { Snippet } from "svelte";

	// A detail page's actions on a phone, pinned above the bottom nav so they
	// are in reach from anywhere in the page. The page under it keeps `pb-24`
	// below md, or the bar covers its end.
	let {
		label,
		above,
		children,
	}: {
		label: string;
		// A line over the buttons, such as SearchOutcome.
		above?: Snippet;
		children: Snippet;
	} = $props();
</script>

<fieldset
	class="fixed inset-x-0 bottom-[calc(env(safe-area-inset-bottom)+3.5rem)] z-30 flex min-w-0 flex-col gap-2.5 border-t border-border bg-bg-elevated/95 px-3 pb-4 pt-2.5 backdrop-blur-md md:hidden"
	aria-label={label}
>
	{@render above?.()}
	<div class="flex items-center gap-2">
		{@render children()}
	</div>
</fieldset>
