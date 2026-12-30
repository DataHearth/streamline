<script lang="ts">
	import { CircleAlert } from "@lucide/svelte";
	import Button from "@components/shared/Button.svelte";
	import { createAction, MUSIC, updateFailed } from "@lib/actions";
	import { editionName, editionPlace } from "@lib/album-editions";
	import { followChange, keepChange } from "@lib/metadata-changes";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import type { MetadataChange } from "@lib/types";

	// MusicBrainz moved the edition an album follows, asked on the album's own
	// card. Comparing is the first answer: nothing else here says which files
	// would keep a track.
	let {
		change: c,
		compact = false,
		onCompare,
	}: {
		change: MetadataChange;
		compact?: boolean;
		// Opens the comparison, on the edition MusicBrainz has instead if any.
		onCompare: (mbid?: string) => void;
	} = $props();

	const provider = "MusicBrainz";
	const upstream = $derived(c.details.upstream);
	const current = $derived(Array.isArray(c.details.current) ? c.details.current[0] : c.details.current);
	const removed = $derived(c.kind === "edition_removed");
	const title = $derived.by(() => {
		if (removed) return i18n.edition_ask_removed();
		if (c.kind === "edition_merged") return i18n.edition_ask_merged();
		const year = upstream?.date?.slice(0, 4);
		let name = editionName(upstream ?? {});
		// Two "CD 2007" are told apart by where they came out.
		if (name && upstream?.country && name === editionName(current ?? {})) {
			name = i18n.edition_name_place({ name, place: editionPlace(upstream.country) });
			return i18n.edition_ask_preferred({ name });
		}
		if (year && upstream?.formats?.length && upstream.formats.every((f) => f === "Digital Media")) {
			return i18n.edition_ask_preferred_digital({ year });
		}
		return name ? i18n.edition_ask_preferred({ name }) : i18n.edition_ask_preferred_other();
	});
	const why = $derived.by(() => {
		if (c.kind !== "edition_preferred" || !upstream?.tracks || !current?.tracks) return i18n.edition_ask_keeps();
		const more = upstream.tracks - current.tracks;
		if (more === 0) return i18n.edition_ask_same();
		if (more > 0) return more === 1 ? i18n.edition_ask_more_one() : i18n.edition_ask_more_other({ count: more });
		return more === -1 ? i18n.edition_ask_fewer_one() : i18n.edition_ask_fewer_other({ count: -more });
	});

	const follow = createAction(() => ({
		run: () => followChange(c.id),
		refresh: [["metadata-changes"], ["album-editions", c.owner.id], ["artist-track-credits"], ...MUSIC],
		failed: updateFailed,
		succeeded: () => i18n.change_followed({ provider }),
	}));
	const keep = createAction(() => ({
		run: () => keepChange(c.id),
		refresh: [["metadata-changes"]],
		failed: updateFailed,
		succeeded: () => i18n.change_kept(),
	}));
	const busy = $derived(follow.isPending || keep.isPending);
</script>

<div
	role="status"
	data-edition-question
	class={[
		"flex flex-col gap-3 border-t border-status-wanted/30 bg-status-wanted/[0.06]",
		compact ? "px-3 py-3.5" : "px-5 py-4",
	]}
>
	<div class={["flex items-start", compact ? "gap-3" : "gap-4"]}>
		<span class={["flex shrink-0 justify-center pt-0.5 text-status-wanted", compact ? "w-10" : "w-11"]}>
			<CircleAlert size={20} aria-hidden="true" />
		</span>
		<div class="min-w-0 flex-1">
			<p class="text-[15px] font-semibold text-fg">{title}</p>
			<p class="text-[13px] leading-normal text-fg-muted">{why}</p>
		</div>
	</div>
	<div class={["flex flex-wrap gap-2", !compact && "pl-[60px]"]}>
		<Button disabled={busy} class={compact && "w-full"} onclick={() => onCompare(removed ? undefined : upstream?.mbid)}>
			{removed ? i18n.edition_pick_other() : i18n.edition_compare()}
		</Button>
		{#if !removed}
			<Button variant="secondary" disabled={busy} class={compact && "flex-1 px-2"} onclick={() => follow.mutate()}>
				{compact ? i18n.change_follow_short() : i18n.change_follow({ provider })}
			</Button>
		{/if}
		<Button
			variant={compact ? "secondary" : "ghost"}
			disabled={busy}
			class={compact && "flex-1 px-2"}
			onclick={() => keep.mutate()}
		>
			{i18n.change_keep()}
		</Button>
	</div>
</div>
