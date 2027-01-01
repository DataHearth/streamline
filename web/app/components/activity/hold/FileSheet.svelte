<script lang="ts">
	import { Check } from "@lucide/svelte";
	import BottomSheet from "@components/shared/BottomSheet.svelte";
	import type { HoldReview, Slot } from "@lib/hold-review.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// Phones and tablets: the file of a track, chosen from the whole download,
	// those no track took first.
	let { review, slot }: { review: HoldReview; slot: Slot } = $props();

	const title = $derived((review.folders ? i18n.hold_sheet_folder : i18n.hold_sheet_file)({ title: slot.title }));
	// A track that keeps its own file has none chosen: the one it was sent is
	// left out of the import.
	const kept = $derived(review.rows.find((r) => r.slot.id === slot.id)?.state === "kept");
	const current = $derived(kept ? undefined : review.pieceOn(slot.id)?.id);
	const files = $derived(
		review.pieces
			.map((piece) => ({ piece, on: review.slotOf(piece.id) }))
			.toSorted((a, b) => Number(!!a.on) - Number(!!b.on)),
	);
</script>

{#snippet option(name: string, where: string, on: boolean, choose: () => void)}
	<li>
		<button
			type="button"
			aria-pressed={on}
			onclick={choose}
			class="flex min-h-12 w-full items-center gap-3 border-b border-white/[0.06] py-1.5 text-left active:bg-surface"
		>
			<span class="min-w-0 flex-1">
				<span class="block font-mono text-[13px] text-fg [overflow-wrap:anywhere]">{name}</span>
				{#if where}<span class="block truncate text-xs text-fg-subtle">{where}</span>{/if}
			</span>
			{#if on}<Check size={18} class="shrink-0 text-accent-text" aria-hidden="true" />{/if}
		</button>
	</li>
{/snippet}

<BottomSheet onClose={() => (review.choosing = null)} label={title}>
	{#snippet header()}
		<h2 class="min-w-0 text-base font-semibold tracking-tight text-fg">{title}</h2>
	{/snippet}
	<ul class="pb-[max(env(safe-area-inset-bottom),14px)]">
		{#each files as f (f.piece.id)}
			{const on = $derived(f.piece.id === current)}
			{@render option(f.piece.name, f.on && !on ? review.label(f.on) : "", on, () => review.place(f.piece.id, slot.id))}
		{/each}
		{@render option(review.folders ? i18n.hold_no_folder() : i18n.hold_no_file(), "", !current && !kept, () => review.remove(slot.id))}
	</ul>
</BottomSheet>
