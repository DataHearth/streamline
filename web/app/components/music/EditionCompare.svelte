<script lang="ts">
	import { ArrowUpDown, Check, CircleAlert, Plus, Search } from "@lucide/svelte";
	import { createQuery } from "@tanstack/svelte-query";
	import Modal from "@components/modals/Modal.svelte";
	import BottomSheet from "@components/shared/BottomSheet.svelte";
	import Button from "@components/shared/Button.svelte";
	import Skeleton from "@components/shared/Skeleton.svelte";
	import { createAction, MUSIC, updateFailed } from "@lib/actions";
	import {
		editionName,
		editionNote,
		editionPlace,
		editionTracks,
		extraLine,
		groupEditions,
		keptLine,
		storedComparison,
		toFindLine,
		type Comparison,
	} from "@lib/album-editions";
	import { api } from "@lib/api";
	import { changesFor, isEditionKind, pendingChangesQuery, unlistedTracks } from "@lib/metadata-changes";
	import type { Release } from "@lib/music-books";
	import { NOUN_FILE } from "@lib/nouns";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import { albumPosterUrl, lookupPosterUrl } from "@lib/posters";
	import { fold } from "@lib/text";
	import type { MusicAlbumEdition, MusicAlbumEditions } from "@lib/types";
	import { BELOW_MD, createMediaQuery } from "@lib/viewport.svelte";
	import ReleaseCover from "./ReleaseCover.svelte";

	// Which edition an album follows, compared before changing it: the editions
	// by identical track list, and what the picked one does to the album's
	// tracks and files. Listing them asks MusicBrainz, so it waits for the
	// dialog, which opens on what the album already knows of its own edition.
	let {
		open,
		albumId,
		release,
		pick,
		files,
		downloadName,
		note,
		onChanged,
		onClose,
	}: {
		open: boolean;
		albumId: number;
		// The album when the page has it, else it is read here.
		release?: Release;
		// The edition to open on.
		pick?: string;
		// The files a held download of the album has: an edition with as many
		// tracks comes first and starts picked.
		files?: number;
		// That download's release, whose name often says which edition it is.
		downloadName?: string;
		// What changing costs where the dialog was opened.
		note?: string;
		onChanged?: () => void;
		onClose: () => void;
	} = $props();

	const belowMd = createMediaQuery(BELOW_MD);
	const read = createQuery<Release>(() => ({
		queryKey: ["music", "album", albumId],
		queryFn: () => api<Release>(`/music/albums/${albumId}`),
		enabled: open && !release,
	}));
	const editions = createQuery<MusicAlbumEditions>(() => ({
		queryKey: ["album-editions", albumId],
		queryFn: () => api<MusicAlbumEditions>(`/music/albums/${albumId}/editions`),
		enabled: open,
		retry: false,
		refetchOnWindowFocus: false,
	}));
	const changes = pendingChangesQuery();

	const album = $derived(release ?? read.data);
	const tracks = $derived(album?.tracks ?? []);
	const unlisted = $derived(unlistedTracks(changes.data?.items, albumId));
	const own = $derived(storedComparison(tracks, unlisted));
	const current = $derived(editions.data?.current ?? album?.edition?.mbid ?? "");
	const groups = $derived(
		editions.data ? groupEditions(editions.data.editions, current, tracks, unlisted, files) : [],
	);
	const all = $derived(groups.flatMap((g) => g.editions));
	// The current edition from the album itself: all there is while MusicBrainz
	// is asked, and the only trace of one it dropped.
	const standing = $derived.by((): MusicAlbumEdition | undefined => {
		const e = album?.edition;
		if (!e || all.some((x) => x.current)) return undefined;
		return {
			...e,
			title: album.title,
			label: album.label,
			// MusicBrainz's word for a release known to have none.
			catalog_number: album.catalog_number === "[none]" ? undefined : album.catalog_number,
			official: true,
			censored: false,
			cover: false,
			tracks: own.rows.length,
			discs: 1,
			tracklist: [],
		};
	});

	// What a person picked, until then the edition the dialog was opened for.
	let chosen = $state<string | null>(null);
	$effect(() => {
		if (open) chosen = null;
	});
	const first = $derived(
		all.find((e) => e.edition.mbid === pick) ??
			(files === undefined ? undefined : all.find((e) => e.current && e.comparison.rows.length === files)) ??
			(files === undefined ? undefined : all.find((e) => e.comparison.rows.length === files)),
	);
	const selected = $derived(chosen ?? first?.edition.mbid ?? current);
	const shown = $derived.by((): { edition: MusicAlbumEdition; comparison: Comparison } | undefined => {
		const hit = all.find((e) => e.edition.mbid === selected);
		if (hit) return hit;
		return standing && { edition: standing, comparison: own };
	});
	const same = $derived(selected === current);

	const choose = createAction<string>(() => ({
		run: (release_mbid) => api(`/music/albums/${albumId}/editions`, { method: "PUT", body: { release_mbid } }),
		refresh: [["album-editions", albumId], ["artist-track-credits"], ["metadata-changes"], ["activity", "queue"], ...MUSIC],
		failed: updateFailed,
		succeeded: () => i18n.music_edition_changed(),
		after: () => {
			onChanged?.();
			onClose();
		},
	}));
	// The automatic pick is not the current edition when one was pinned, or when
	// MusicBrainz moved and asks.
	const asked = $derived(changesFor(changes.data?.items, "album", albumId).some((c) => isEditionKind(c.kind)));
	function automatic() {
		if (editions.data?.chosen || asked) choose.mutate("");
		else chosen = current;
	}

	const name = (e: MusicAlbumEdition) => editionName(e) || i18n.hold_edition_undated();
	const details = (e: MusicAlbumEdition) =>
		[
			album && e.title && fold(e.title) !== fold(album.title) ? e.title : "",
			editionNote(e.disambiguation),
			e.official ? "" : i18n.edition_unofficial(),
			// Release names often carry the catalog number.
			[e.label, e.catalog_number].filter(Boolean).join(" "),
		].filter(Boolean);
	const editionsCount = $derived(
		all.length === 1 ? i18n.edition_count_one() : i18n.edition_count_other({ count: all.length }),
	);
	const subtitle = $derived(
		[
			album?.title,
			editions.data &&
				[
					editionsCount,
					groups.length === 1 ? i18n.edition_lists_one() : i18n.edition_lists_other({ count: groups.length }),
				].join(", "),
		]
			.filter(Boolean)
			.join(" · "),
	);
	const sheetSubtitle = $derived(
		editions.data
			? [
					editionsCount,
					own.files === 0
						? ""
						: own.files === 1
							? i18n.edition_yours_one()
							: i18n.edition_yours_other({ count: own.files }),
				]
					.filter(Boolean)
					.join(", ")
			: (album?.title ?? ""),
	);
	// The download has more files than the edition has tracks, or fewer.
	const differs = (c: Comparison) => c.files === 0 && files !== undefined && files !== c.rows.length;
	const filesLine = (c: Comparison) => {
		if (c.files > 0 || files === undefined) return keptLine(c);
		const held = { files: NOUN_FILE.count(files) };
		return differs(c)
			? i18n.edition_download_differs({ ...held, tracks: editionTracks(c.rows.length) })
			: i18n.edition_download_holds(held);
	};

	// Opens on the picked row even when it is far down the list.
	const reveal = (on: boolean) => (el: HTMLElement) => {
		if (on) el.scrollIntoView({ block: "nearest" });
	};
	const pill = "shrink-0 whitespace-nowrap rounded-full border px-2.5 py-0.5 text-xs font-semibold";
	const accentPill = `${pill} border-accent-line bg-accent-soft text-accent-text`;
	const wantedPill = `${pill} border-status-wanted/30 bg-status-wanted/15 text-status-wanted`;
</script>

{#snippet downloaded(klass: string)}
	{#if downloadName}
		<p class={["font-mono text-xs leading-snug text-fg-muted [overflow-wrap:anywhere]", klass]}>{downloadName}</p>
	{/if}
{/snippet}

{#snippet mark(c: Comparison)}
	{#if differs(c)}
		<CircleAlert size={18} class="shrink-0 text-status-wanted" aria-hidden="true" />
	{:else}
		<Check size={18} class="shrink-0 text-status-available" aria-hidden="true" />
	{/if}
{/snippet}

{#snippet cover(e: MusicAlbumEdition, size: string, radius: string)}
	<span class={["block shrink-0", size]}>
		<ReleaseCover
			src={e === standing ? albumPosterUrl(albumId) : e.cover ? lookupPosterUrl("editions", e.mbid) : undefined}
			class={radius}
		/>
	</span>
{/snippet}

{#snippet row(e: MusicAlbumEdition, isCurrent: boolean)}
	{const on = $derived(e.mbid === selected)}
	{const sub = $derived(details(e).join(" · "))}
	<button
		type="button"
		onclick={() => (chosen = e.mbid)}
		aria-pressed={on}
		{@attach reveal(on)}
		class={[
			"flex min-h-14 w-full items-center gap-3 rounded-md border px-2.5 py-1.5 text-left transition",
			on ? "border-accent-line bg-accent-soft" : "border-transparent hover:bg-surface",
		]}
	>
		{@render cover(e, "w-[42px]", "rounded-sm")}
		<span class="min-w-0 flex-1">
			<span class="block text-sm font-medium text-fg">
				{name(e)}
				{#if e.country}<span class="font-normal text-fg-muted">· {editionPlace(e.country)}</span>{/if}
			</span>
			<span class="block truncate text-[13px] text-fg-subtle" title={sub}>{sub}</span>
		</span>
		{#if isCurrent}<span class={accentPill}>{i18n.edition_current()}</span>{/if}
	</button>
{/snippet}

{#snippet waiting()}
	{#if editions.isError && !editions.isFetching}
		<div role="alert" class="mt-3 flex flex-col items-start gap-3 rounded-md border border-status-wanted/30 bg-status-wanted/[0.06] p-4">
			<div>
				<p class="text-sm font-semibold text-status-wanted">{i18n.edition_failed()}</p>
				<p class="text-[13px] text-fg-muted">{i18n.edition_failed_body()}</p>
			</div>
			<Button variant="secondary" onclick={() => editions.refetch()}>{i18n.common_retry()}</Button>
		</div>
	{:else if !editions.data}
		<p role="status" class="mx-2.5 mb-3 mt-4 text-[13px] text-fg-muted">{i18n.edition_loading()}</p>
		<div class="flex flex-col gap-1" aria-hidden="true">
			{#each ["58%", "46%", "64%", "50%", "56%", "44%"] as w (w)}
				<div class="flex min-h-14 items-center gap-3 px-2.5">
					<Skeleton w="42px" h={42} round="md" />
					<div class="flex flex-1 flex-col gap-2"><Skeleton {w} h={12} /><Skeleton w="42%" h={10} /></div>
				</div>
			{/each}
		</div>
	{/if}
{/snippet}

{#snippet list()}
	{#if standing}
		{#if editions.data}
			<h3 class="px-2.5 pb-1.5 pt-3 text-[13px] text-fg-subtle">
				<span class="font-semibold text-fg">{editionTracks(own.rows.length)}</span> · {i18n.edition_diff_current()}
			</h3>
		{/if}
		<div class={editions.data ? undefined : "pt-3"}>{@render row(standing, true)}</div>
	{/if}
	{#each groups as g, i (i)}
		<section class="pt-3">
			<h3 class="px-2.5 pb-1.5 text-[13px] leading-snug text-fg-subtle">
				<span class="font-semibold text-fg">{g.count}</span> · {g.text}
			</h3>
			{#each g.editions as e (e.edition.mbid)}{@render row(e.edition, e.current)}{/each}
		</section>
	{/each}
	{@render waiting()}
{/snippet}

{#snippet tracklist(c: Comparison)}
	<ol>
		{#each c.rows as t, i (i)}
			<li class={["flex min-h-10 items-center gap-3.5 border-t border-border/75 px-4", t.isNew && "bg-accent/[0.08]"]}>
				<span class="w-7 shrink-0 text-right font-mono text-xs text-fg-subtle">{t.label}</span>
				<span class={["min-w-0 flex-1 truncate text-sm", t.held ? "text-fg" : "text-fg-muted"]} title={t.title}>{t.title}</span>
				{#if t.isNew}
					<span class={accentPill}>{i18n.edition_track_new()}</span>
				{:else}
					{#if t.was}
						<span class="inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap text-[13px] text-fg-subtle">
							<ArrowUpDown size={13} aria-hidden="true" />{i18n.edition_track_was({ number: t.was })}
						</span>
					{/if}
					{#if !t.held && c.files > 0}<span class={wantedPill}>{i18n.music_track_missing()}</span>{/if}
				{/if}
				<span class="w-10 shrink-0 text-right font-mono text-xs text-fg-muted">{t.time}</span>
			</li>
		{/each}
		{#each c.out as t, i (i)}
			<li class="flex min-h-11 items-center gap-3.5 border-t border-dashed border-white/20 px-4">
				<span class="w-7 shrink-0 text-right text-fg-subtle" aria-hidden="true">–</span>
				<span class="min-w-0 flex-1 truncate text-sm text-fg-muted" title={t.title}>{t.title}</span>
				<span class="shrink-0 text-[13px] text-fg-subtle">{t.held ? i18n.edition_out_kept() : i18n.edition_out_gone()}</span>
			</li>
		{/each}
	</ol>
{/snippet}

{#snippet use(klass: string)}
	<Button
		class={klass}
		disabled={!editions.data || same || choose.isPending}
		onclick={() => choose.mutate(selected)}
	>
		{editions.data && same ? i18n.edition_is_current() : i18n.hold_edition_use()}
	</Button>
{/snippet}

{#snippet card(e: MusicAlbumEdition, c: Comparison, isCurrent: boolean)}
	{const on = $derived(e.mbid === selected)}
	{const sub = $derived([isCurrent ? i18n.edition_current() : "", editionPlace(e.country), ...details(e)].filter(Boolean).join(" · "))}
	<div class={["rounded-[14px] border", on ? "border-accent-line bg-accent/10" : "border-transparent"]} {@attach reveal(on)}>
		<button
			type="button"
			aria-expanded={on}
			onclick={() => (chosen = e.mbid)}
			class="flex min-h-16 w-full items-center gap-3 p-2 text-left"
		>
			{@render cover(e, "w-12", "rounded-lg")}
			<span class="min-w-0 flex-1">
				<span class="block text-[15px] font-medium text-fg">{name(e)}</span>
				<span class="line-clamp-2 text-[13px] leading-snug text-fg-subtle">{sub}</span>
			</span>
			<span class="whitespace-nowrap pr-1 text-[13px] text-fg-muted">{editionTracks(c.rows.length)}</span>
		</button>
		{#if on}
			<ul class="flex flex-col gap-2 px-3 pb-3.5 pt-1 text-sm leading-snug text-fg">
				<li class="flex gap-2.5">{@render mark(c)}{filesLine(c)}</li>
				{#if c.added.length}
					<li class="flex gap-2.5"><Plus size={18} class="shrink-0 text-accent-text" aria-hidden="true" />{extraLine(c)}</li>
				{/if}
				{#if c.reordered}
					<li class="flex gap-2.5"><ArrowUpDown size={18} class="shrink-0 text-fg-subtle" aria-hidden="true" />{i18n.edition_reordered()}</li>
				{/if}
				{#if c.files > 0}
					<li class="flex gap-2.5 text-status-wanted"><Search size={18} class="shrink-0" aria-hidden="true" />{toFindLine(c)}</li>
				{/if}
			</ul>
		{/if}
	</div>
{/snippet}

{#if belowMd()}
	{#if open}
		<BottomSheet {onClose} label={i18n.music_edition_change()} hideFrom="md" headerClass="border-b border-border pb-3" bodyClass="px-2 py-2">
			{#snippet header()}
				<div class="min-w-0">
					<h2 class="text-[17px] font-semibold tracking-tight text-fg">{i18n.music_edition_change()}</h2>
					<p class="truncate text-[13px] text-fg-subtle">{sheetSubtitle}</p>
					{@render downloaded("pt-1.5")}
				</div>
			{/snippet}
			{#if note}<p class="px-2 pb-2 text-[13px] text-fg-subtle">{note}</p>{/if}
			{#if standing}{@render card(standing, own, true)}{/if}
			{#each all as e (e.edition.mbid)}{@render card(e.edition, e.comparison, e.current)}{/each}
			{@render waiting()}
			{#if editions.data && (editions.data.chosen || asked)}
				<Button variant="ghost" class="mt-1 w-full text-accent-text" disabled={choose.isPending} onclick={automatic}>
					{i18n.edition_auto()}
				</Button>
			{/if}
			{#snippet footer()}{@render use("h-12 w-full")}{/snippet}
		</BottomSheet>
	{/if}
{:else}
	<Modal {open} title={i18n.music_edition_change()} {subtitle} size="4xl" flush {onClose}>
		<div class="flex h-[min(690px,calc(85vh-8.5rem))]">
			<div class="w-[320px] shrink-0 overflow-y-auto overscroll-contain border-r border-border px-3 pb-4 lg:w-[420px]">
				{@render downloaded("sticky top-0 z-10 border-b border-border bg-bg-elevated px-2.5 py-3")}
				{#if note}<p class="px-2.5 pt-3 text-[13px] text-fg-subtle">{note}</p>{/if}
				{@render list()}
			</div>
			<div class="flex min-w-0 flex-1 flex-col">
				{#if shown}
					<div class="flex items-center gap-4 px-6 py-[18px]">
						{@render cover(shown.edition, "w-[88px]", "rounded-md")}
						<div class="flex min-w-0 flex-col gap-1" aria-live="polite">
							<h3 class="text-xl font-semibold leading-snug tracking-tight text-fg">
								{[name(shown.edition), editionPlace(shown.edition.country)].filter(Boolean).join(" · ")}
							</h3>
							<p class="flex gap-2 text-sm text-fg-muted">{#if files !== undefined && shown.comparison.files === 0}{@render mark(shown.comparison)}{/if}{filesLine(shown.comparison)}</p>
							{#if shown.comparison.files > 0}
								<p class={["text-[13px]", shown.comparison.toFind ? "text-status-wanted" : "text-status-available"]}>
									{toFindLine(shown.comparison)}
								</p>
							{/if}
						</div>
					</div>
					<div class="min-h-0 flex-1 overflow-y-auto overscroll-contain">{@render tracklist(shown.comparison)}</div>
				{/if}
			</div>
		</div>
		{#snippet footer()}
			{#if editions.data}
				<Button variant="ghost" class="mr-auto text-accent-text sm:-ml-4" disabled={choose.isPending} onclick={automatic}>
					{i18n.edition_auto()}
				</Button>
			{/if}
			<Button variant="ghost" onclick={onClose}>{i18n.common_cancel()}</Button>
			{@render use("")}
		{/snippet}
	</Modal>
{/if}
