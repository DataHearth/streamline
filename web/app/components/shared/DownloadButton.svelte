<script lang="ts">
	import { ListVideo } from "@lucide/svelte";
	import { downloadHref } from "@lib/activity-nav";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// From an event to the download it came from.
	let { id }: { id: number } = $props();
</script>

<a
	href={downloadHref(id)}
	title={i18n.activity_open_download()}
	class="touch-hit inline-flex rounded-sm p-1 text-fg-subtle transition hover:text-accent-text focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring"
>
	<ListVideo size={14} aria-hidden="true" />
	<span class="sr-only">{i18n.activity_open_download()}</span>
</a>
