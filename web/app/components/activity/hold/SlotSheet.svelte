<script lang="ts">
	import BottomSheet from "@components/shared/BottomSheet.svelte";
	import type { HoldReview, SlotRow } from "@lib/hold-review.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// Phones and tablets: the picked file's track, chosen from the whole list.
	let { review, file }: { review: HoldReview; file: string } = $props();

	const title = $derived(review.folders ? i18n.hold_sheet_album() : i18n.hold_sheet_track());
	const name = $derived(review.pieces.find((p) => p.id === file)?.name ?? "");
	const state = (r: SlotRow) => {
		if (!r.piece && !r.slot.held) return i18n.hold_slot_empty();
		return review.folders ? i18n.hold_slot_folder() : i18n.hold_slot_file();
	};
</script>

<BottomSheet onClose={() => (review.picked = null)} label={title}>
	{#snippet header()}
		<div class="min-w-0">
			<h2 class="text-base font-semibold tracking-tight text-fg">{title}</h2>
			<p class="truncate font-mono text-xs text-fg-subtle">{name}</p>
		</div>
	{/snippet}
	<ul class="pb-[max(env(safe-area-inset-bottom),14px)]">
		{#each review.rows as r (r.slot.id)}
			<li>
				<button
					type="button"
					onclick={() => review.place(file, r.slot.id)}
					class="flex min-h-12 w-full items-center gap-3 border-b border-white/[0.06] text-left text-sm text-fg active:bg-surface"
				>
					<span class="shrink-0 font-mono text-xs text-fg-subtle">{review.trackNumber(r.slot)}</span>
					<span class="min-w-0 flex-1 truncate">{r.slot.title}</span>
					<span class="shrink-0 text-xs text-fg-subtle">{state(r)}</span>
				</button>
			</li>
		{/each}
	</ul>
</BottomSheet>
