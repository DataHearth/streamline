<script lang="ts">
	import { Check, CircleAlert, Layers } from "@lucide/svelte";
	import Select from "@components/forms/Select.svelte";
	import type { HoldReview, Piece } from "@lib/hold-review.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import Finding from "./Finding.svelte";
	import SlotRow from "./SlotRow.svelte";

	// An album held on little: what it is about first, the rest folded behind
	// its count.
	let {
		review,
		asked,
		approval,
		onEdition,
	}: {
		review: HoldReview;
		// The files a person has to answer for.
		asked: ReadonlySet<string>;
		// Nothing was found wrong: the settings ask for a person on every import.
		approval: boolean;
		onEdition: () => void;
	} = $props();

	let open = $state<"rows" | "aside" | null>(null);
	const settle = $derived(review.pieces.filter((p) => asked.has(p.id)));
	const empty = $derived(review.rows.filter((r) => r.state === "empty"));
	const quality = $derived(review.qualityBanner);
	const tagged = $derived(review.taggedAlbum);
	const recognised = $derived(
		review.rows.filter((r) => (r.piece && !asked.has(r.piece.id)) || r.state === "kept"),
	);
	const aside = $derived(review.groups.flatMap((g) => g.files).filter((f) => !asked.has(f.piece.id)));
	// With files to settle, the footer tells what stays empty.
	const incomplete = $derived(empty.length > (settle.length > 0 ? settle.length : 0));
	const clean = $derived(settle.length === 0 && !incomplete && !quality && !tagged);

	const options = $derived([
		{ value: "", label: i18n.hold_skip_file() },
		...review.slots.map((s) => ({ value: String(s.id), label: review.label(s) })),
	]);
	function pick(p: Piece, value: string) {
		const slot = review.slotOf(p.id);
		if (value) review.place(p.id, Number(value));
		else if (slot) review.remove(slot.id);
	}
	function why(p: Piece): string {
		const note = review.groups.flatMap((g) => g.files).find((f) => f.piece.id === p.id)?.note;
		if (p.match === "near") {
			return review.missing === 0 && review.slotOf(p.id) ? i18n.hold_why_near_only() : i18n.hold_why_near();
		}
		if (p.otherAlbum) return i18n.hold_tagged({ album: p.otherAlbum });
		return note || (review.slotOf(p.id) ? "" : i18n.hold_why_none());
	}
</script>

{#snippet heading(text: string, ok = false)}
	<h3 class={["flex items-center gap-2 text-base font-semibold", ok ? "text-status-available" : "text-status-wanted"]}>
		{#if ok}
			<Check size={18} class="shrink-0" aria-hidden="true" />
		{:else}
			<CircleAlert size={18} class="shrink-0" aria-hidden="true" />
		{/if}
		{text}
	</h3>
{/snippet}

{#snippet fold(key: "rows" | "aside", text: string)}
	<button
		type="button"
		aria-expanded={open === key}
		onclick={() => (open = open === key ? null : key)}
		class="flex min-h-11 w-full items-center gap-2 text-left text-sm font-medium text-fg lg:min-h-10"
	>
		{#if key === "rows"}
			<Check size={18} class="shrink-0 text-status-available" aria-hidden="true" />
		{:else}
			<CircleAlert size={18} class="shrink-0 text-fg-subtle" aria-hidden="true" />
		{/if}
		<span class="flex-1">{text}</span>
		<span class="font-normal text-fg-subtle">{open === key ? i18n.common_hide() : i18n.common_show()}</span>
	</button>
{/snippet}

<div class="flex flex-col gap-3.5">
	{#if settle.length > 0}
		{@render heading((settle.length === 1 ? i18n.hold_confirm_one : i18n.hold_confirm_other)({ count: settle.length }))}
		{#each settle as p (p.id)}
			{const text = $derived(why(p))}
			<div class="flex flex-col gap-2.5 rounded-lg border border-border bg-bg-base p-4" data-hold-settle={p.name}>
				<div class="flex items-baseline gap-3">
					<span class="min-w-0 flex-1 font-mono text-[13px] text-fg [overflow-wrap:anywhere]" title={p.id}>{p.name}</span>
					<span class="whitespace-nowrap font-mono text-xs text-fg-subtle">{p.size}</span>
				</div>
				<Select
					label={i18n.hold_place_track()}
					value={String(review.slotOf(p.id)?.id ?? "")}
					{options}
					onChange={(v) => pick(p, v)}
					searchable={options.length > 10}
					maxHeight={240}
				/>
				{#if text}<p class="text-[13px] text-fg-subtle">{text}</p>{/if}
			</div>
		{/each}
	{/if}

	{#if tagged}
		{@render heading(i18n.hold_banner_tagged({ album: tagged }))}
	{/if}

	{#if quality}
		{@render heading(quality.title)}
		{#if quality.body}<p class="text-sm text-fg-muted">{quality.body}</p>{/if}
	{/if}

	{#if incomplete}
		{@render heading((empty.length === 1 ? i18n.hold_missing_one : i18n.hold_missing_other)({ count: empty.length }))}
		<p class="text-sm text-fg-muted">
			{i18n.hold_missing_body({
				filled: (review.filled === 1 ? i18n.hold_filled_tracks_one : i18n.hold_filled_tracks_other)({
					count: review.filled,
					total: review.total,
				}),
			})}
		</p>
		<ul class="max-h-60 overflow-y-auto rounded-lg border border-border bg-bg-base px-4 py-1">
			{#each empty as r (r.slot.id)}
				<Finding label={r.slot.title} expected={i18n.hold_track_word()} actual={review.trackNumber(r.slot)} />
			{/each}
		</ul>
	{/if}

	{#if clean}
		{@render heading(i18n.hold_nothing(), true)}
		{#if approval}<p class="text-sm text-fg-muted">{i18n.hold_nothing_body()}</p>{/if}
	{/if}

	{#if recognised.length > 0}
		<div>
			{@render fold(
				"rows",
				(recognised.length === 1 ? i18n.hold_recognised_one : i18n.hold_recognised_other)({ count: recognised.length }),
			)}
			{#if open === "rows"}
				<ul class="max-h-72 overflow-y-auto pr-3">
					{#each recognised as row (row.slot.id)}<SlotRow {review} {row} compact />{/each}
				</ul>
			{/if}
		</div>
	{/if}
	{#if aside.length > 0}
		<div>
			{@render fold(
				"aside",
				(aside.length === 1 ? i18n.hold_aside_files_one : i18n.hold_aside_files_other)({ count: aside.length }),
			)}
			{#if open === "aside"}
				<ul class="max-h-60 overflow-y-auto">
					{#each aside as f (f.piece.id)}
						<li class="flex min-h-11 items-center gap-3 border-b border-white/[0.06]">
							<span class="min-w-0 flex-1">
								<span class="block truncate font-mono text-xs text-fg-muted" title={f.piece.id}>{f.piece.name}</span>
								{#if f.note}<span class="block truncate text-xs text-fg-subtle">{f.note}</span>{/if}
							</span>
							<span class="whitespace-nowrap font-mono text-xs text-fg-subtle">{f.piece.size}</span>
						</li>
					{/each}
				</ul>
			{/if}
		</div>
	{/if}

	{#if incomplete || tagged || settle.length > 0}
		<button
			type="button"
			onclick={onEdition}
			class="inline-flex min-h-11 items-center gap-1.5 self-start text-sm font-semibold text-accent-text lg:min-h-10"
		>
			<Layers size={16} aria-hidden="true" />
			{i18n.music_edition_change()}
		</button>
	{/if}
</div>
