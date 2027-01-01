<script lang="ts">
	import { Check, CircleAlert, CircleDashed, CircleMinus, Library, X } from "@lucide/svelte";
	import Button from "@components/shared/Button.svelte";
	import type { HoldReview, SlotRow } from "@lib/hold-review.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// One track (or album) and what is on it. `compact` is the phone and tablet
	// row, whose tap asks for its file in a sheet; the desktop row is itself where
	// a picked file is dropped.
	let { review, row, compact }: { review: HoldReview; row: SlotRow; compact: boolean } = $props();

	const icon = $derived(compact ? 18 : 16);
	const held = $derived.by(() => {
		const quality = row.slot.heldQuality;
		if (compact) return quality ? i18n.hold_have_short_quality({ quality }) : i18n.hold_have_short();
		return quality ? i18n.hold_have_quality({ quality }) : i18n.hold_have();
	});
	const content = $derived.by(() => {
		if (row.state === "kept") return held;
		if (row.piece) return row.piece.name;
		if (row.state === "cut") return review.folders ? i18n.hold_not_asked() : i18n.hold_unmonitored();
		return review.folders ? i18n.hold_no_folder() : i18n.hold_no_file();
	});
	const note = $derived(
		row.state === "kept" && row.note && compact ? i18n.hold_ignored_short() : row.note,
	);
	const target = $derived(!compact && review.picked !== null);
	const placeLabel = $derived(row.piece || row.slot.held ? i18n.hold_replace() : i18n.hold_place());
</script>

{#snippet status()}
	{#if row.state === "sure"}
		<Check size={icon} class="shrink-0 text-status-available" aria-hidden="true" />
	{:else if row.state === "doubt"}
		<CircleAlert size={icon} class="shrink-0 text-status-wanted" aria-hidden="true" />
	{:else if row.state === "kept"}
		<Library size={icon} class="shrink-0 text-fg-subtle" aria-hidden="true" />
	{:else if row.state === "cut"}
		<CircleMinus size={icon} class="shrink-0 text-fg-subtle" aria-hidden="true" />
	{:else}
		<CircleDashed size={icon} class="shrink-0 text-fg-subtle" aria-hidden="true" />
	{/if}
{/snippet}

{#snippet file()}
	<span
		class={[
			"block truncate font-mono",
			compact ? "text-xs" : "text-[13px]",
			row.piece && row.state !== "kept" && !compact ? "text-fg-muted" : "text-fg-subtle",
		]}
		title={row.piece?.id}
	>
		{content}
	</span>
	{#if note}
		<span
			class={["block text-xs", row.noteDoubt ? "text-status-wanted" : "text-fg-subtle", { truncate: !compact }]}
			title={compact ? undefined : note}
		>
			{note}
		</span>
	{/if}
{/snippet}

<li
	data-hold-slot={row.slot.id}
	data-state={row.state}
	class={[
		"flex items-center border-b border-white/[0.06]",
		compact ? "min-h-[60px] gap-3 py-1" : "min-h-[52px] gap-4 py-1",
		target &&
			row.state === "empty" &&
			"relative isolate before:absolute before:-inset-x-3 before:inset-y-0 before:-z-10 before:rounded-md before:bg-accent-soft",
	]}
>
	<span
		class={["shrink-0 font-mono text-fg-subtle", compact ? "text-xs" : "min-w-6 text-[13px]"]}
	>
		{row.slot.number}
	</span>
	{#if compact}
		<button
			type="button"
			aria-haspopup="dialog"
			onclick={() => (review.choosing = row.slot.id)}
			class="flex min-h-11 min-w-0 flex-1 items-center gap-3 text-left active:opacity-70"
		>
			{@render status()}
			<span class="min-w-0 flex-1">
				<span class="block truncate text-sm font-medium text-fg" title={row.slot.title}>{row.slot.title}</span>
				{@render file()}
			</span>
		</button>
	{:else}
		<span
			class={["shrink-0 truncate text-sm font-medium text-fg", review.folders ? "w-52 xl:w-[300px]" : "w-44 xl:w-[250px]"]}
			title={row.slot.title}
		>
			{row.slot.title}
		</span>
		<span class="flex min-w-0 flex-1 items-center gap-2.5">
			{@render status()}
			<span class="min-w-0">{@render file()}</span>
		</span>
	{/if}

	{#if target}
		<Button
			variant="secondary"
			class="h-9 px-3 text-[13px] text-accent-text"
			aria-label={i18n.hold_place_on({
				file: review.pieces.find((p) => p.id === review.picked)?.name ?? "",
				title: row.slot.title,
			})}
			onclick={() => review.picked !== null && review.place(review.picked, row.slot.id)}
		>
			{placeLabel}
		</Button>
	{:else if row.canReplace}
		<Button
			variant="secondary"
			class={["px-3 text-[13px]", !compact && "h-9"]}
			aria-label={i18n.hold_replace_track({ title: row.slot.title })}
			onclick={() => review.replaceHeld(row.slot.id)}
		>
			{i18n.hold_replace()}
		</Button>
	{:else if row.canRemove}
		<button
			type="button"
			aria-label={i18n.hold_remove({ title: row.slot.title })}
			onclick={() => review.remove(row.slot.id)}
			class={[
				"grid shrink-0 place-items-center rounded-full text-fg-subtle transition hover:bg-surface hover:text-fg",
				compact ? "-mr-3 size-11" : "size-9",
			]}
		>
			<X size={16} aria-hidden="true" />
		</button>
	{/if}
</li>
