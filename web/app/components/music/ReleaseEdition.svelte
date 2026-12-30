<script lang="ts">
	import { ChevronRight, CircleAlert, Disc3 } from "@lucide/svelte";
	import Button from "@components/shared/Button.svelte";
	import { editionNote, editionPlace, editionTracks, followedName, importReason, pickReason } from "@lib/album-editions";
	import { holdHref } from "@lib/hold-resolve";
	import { changesFor, isEditionKind, pendingChangesQuery } from "@lib/metadata-changes";
	import type { Release } from "@lib/music-books";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import type { QueueEntry } from "@lib/types";
	import EditionCompare from "./EditionCompare.svelte";
	import EditionQuestion from "./EditionQuestion.svelte";

	// The lower bands of a release's card: the edition its tracks come from, the
	// finished download that waits on someone, and what MusicBrainz asks about
	// the edition. compact is the phone's shape.
	let {
		release: r,
		canEdit = false,
		held,
		unlisted,
		compact = false,
	}: {
		release: Release;
		canEdit?: boolean;
		held?: QueueEntry;
		unlisted: ReadonlySet<number>;
		compact?: boolean;
	} = $props();

	const changes = pendingChangesQuery();
	const asks = $derived(changesFor(changes.data?.items, "album", r.id).filter((c) => isEditionKind(c.kind)));
	const edition = $derived(r.tracks_pending ? undefined : r.edition);
	const about = $derived(
		edition
			? [editionPlace(edition.country), compact ? "" : r.label, editionNote(edition.disambiguation)].filter(Boolean)
			: [],
	);
	const tracks = $derived(editionTracks(r.track_count - unlisted.size));
	// With a question open, the line says what stands meanwhile instead of why
	// the edition was picked.
	const line = $derived.by(() => {
		if (!edition) return "";
		if (asks.length === 0 || r.tracks_have === 0) return pickReason(edition);
		return asks.some((c) => c.kind === "edition_preferred") ? i18n.edition_files_match() : i18n.edition_files_stay();
	});
	// An edition that is gone is replaced from the question itself.
	const canChange = $derived(canEdit && !asks.some((c) => c.kind === "edition_removed"));
	const reason = $derived(held ? importReason(held, r.tracks ?? [], unlisted, compact) : "");
	const heldHref = $derived(held ? holdHref(held.id) : "");

	let comparing = $state(false);
	let picked = $state<string | undefined>();
	function compare(mbid?: string) {
		picked = mbid;
		comparing = true;
	}
</script>

{#if edition}
	{#if compact}
		<svelte:element
			this={canChange ? "button" : "div"}
			type={canChange ? "button" : undefined}
			role={canChange ? "button" : undefined}
			onclick={canChange ? () => compare() : undefined}
			class="flex min-h-16 w-full items-center gap-3 px-3 py-2 text-left"
		>
			<span class="grid size-10 shrink-0 place-items-center rounded-md bg-accent-soft text-accent-text">
				<Disc3 size={20} aria-hidden="true" />
			</span>
			<span class="min-w-0 flex-1">
				<span class="block text-[15px] font-semibold text-fg">{followedName(edition)}</span>
				<span class="block text-[13px] text-fg-subtle">{[...about, tracks].join(" · ")}</span>
			</span>
			{#if canChange}<span class="text-sm font-medium text-accent-text">{i18n.edition_change_short()}</span>{/if}
		</svelte:element>
	{:else}
		<div class="flex items-center gap-4 border-t border-border bg-white/[0.03] px-5 py-3.5">
			<span class="grid size-11 shrink-0 place-items-center rounded-md bg-accent-soft text-accent-text">
				<Disc3 size={22} aria-hidden="true" />
			</span>
			<div class="min-w-0 flex-1">
				<p class="text-[15px] font-semibold text-fg">
					{followedName(edition)}
					{#if about.length}<span class="font-normal text-fg-muted">· {about.join(" · ")}</span>{/if}
				</p>
				<p class="text-[13px] text-fg-subtle">{line ? `${tracks}. ${line}` : tracks}</p>
			</div>
			{#if canChange}
				<Button variant="secondary" onclick={() => compare()}>{i18n.music_edition_change()}</Button>
			{/if}
		</div>
	{/if}
{/if}

{#if held}
	{#if compact}
		<a href={heldHref} class="flex items-center gap-3 border-t border-border px-3 py-2.5 first:border-t-0">
			<span class="flex w-10 shrink-0 justify-center text-status-wanted"><CircleAlert size={20} aria-hidden="true" /></span>
			<span class="min-w-0 flex-1">
				<span class="block text-sm font-semibold text-status-wanted">{i18n.edition_import()}</span>
				<span class="block text-[13px] leading-snug text-fg-muted">{reason}</span>
			</span>
			<ChevronRight size={18} class="shrink-0 text-fg-subtle" aria-hidden="true" />
		</a>
	{:else}
		<div class="flex items-center gap-4 border-t border-border px-5 py-3">
			<span class="flex w-11 shrink-0 justify-center text-status-wanted"><CircleAlert size={20} aria-hidden="true" /></span>
			<div class="min-w-0 flex-1">
				<p class="text-sm font-semibold text-status-wanted">{i18n.edition_import()}</p>
				<p class="text-[13px] text-fg-muted">{reason}</p>
			</div>
			<Button variant="ghost" href={heldHref} class="text-accent-text">{i18n.edition_import_check()}</Button>
		</div>
	{/if}
{/if}

{#each asks as c (c.id)}
	<EditionQuestion change={c} {compact} onCompare={compare} />
{/each}

{#if canEdit}
	<EditionCompare open={comparing} albumId={r.id} release={r} pick={picked} onClose={() => (comparing = false)} />
{/if}
