<script lang="ts">
	import { LoaderCircle } from "@lucide/svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// The engine re-adding its torrents after a start: how far it has got, and
	// why nothing on the rows answers yet.
	let { restoring }: { restoring: { done: number; total: number } | null } =
		$props();
</script>

{#if restoring}
	<div
		role="status"
		class="mt-2 mb-3 rounded-md border border-status-fetching/25 bg-status-fetching/[0.08] px-3 py-2.5 text-status-fetching"
	>
		<div class="flex items-center gap-2.5">
			<LoaderCircle
				size={14}
				class="shrink-0 motion-safe:animate-spin"
				aria-hidden="true"
			/>
			<p class="text-xs font-medium">
				{i18n.torrent_restoring({ done: restoring.done, total: restoring.total })}
			</p>
		</div>
		<p class="mt-1 text-[11.5px] leading-relaxed text-status-fetching/80">
			{i18n.torrent_restoring_help()}
		</p>
	</div>
{/if}
