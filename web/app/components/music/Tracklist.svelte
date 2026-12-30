<script lang="ts">
	import { Bookmark, BookmarkX, Info, Search, Trash2, Upload } from "@lucide/svelte";
	import { twMerge } from "tailwind-merge";
	import LabelPill from "@components/shared/LabelPill.svelte";
	import MonitorToggle from "@components/shared/MonitorToggle.svelte";
	import KebabMenu, { type KebabItem } from "@components/shared/KebabMenu.svelte";
	import TrackDetailModal from "./TrackDetailModal.svelte";
	import { otherTrackArtists, peopleList, trackTime, type Release, type Track } from "@lib/music-books";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// A plain numbered tracklist. Quality is stated once in the header rather
	// than on every row; a track carries a mark only when it is missing. Each row
	// has the episode table's actions — monitor, details, search, delete file —
	// inline from lg, folded into one kebab below it, where those 44px targets
	// would squeeze the title out. The title itself opens the details.
	let {
		tracks,
		release,
		artistId,
		qualityNote = "",
		markMissing = false,
		compact = false,
		canEdit = false,
		onManualSearch,
		onUpload,
		onDeleteFile,
		onMonitor,
		monitorPendingId = null,
		unlisted,
	}: {
		tracks: Track[];
		release?: Release;
		// The artist whose page the list is on; a track by anyone else says so.
		artistId?: number;
		qualityNote?: string;
		markMissing?: boolean;
		compact?: boolean;
		canEdit?: boolean;
		onManualSearch?: (t: Track) => void;
		onDeleteFile?: (t: Track) => void;
		// A file picked for the track, or dropped on its row.
		onUpload?: (t: Track, file?: File) => void;
		onMonitor?: (t: Track) => void;
		// The track whose monitor write is in flight.
		monitorPendingId?: number | null;
		// Tracks the followed edition does not list, kept for their file: they
		// close the list, with no number.
		unlisted?: ReadonlySet<number>;
	} = $props();

	let detailId = $state<number | null>(null);
	let detail = $derived(tracks.find((t) => t.id === detailId) ?? null);
	let listed = $derived(unlisted?.size ? tracks.filter((t) => !unlisted.has(t.id)) : tracks);
	let out = $derived(unlisted?.size ? tracks.filter((t) => unlisted.has(t.id)) : []);
	let multiDisc = $derived(new Set(listed.map((t) => t.disc)).size > 1);
	let canSearch = $derived(canEdit && !!onManualSearch);
	let canUpload = $derived(canEdit && !!onUpload);
	let canMonitor = $derived(canEdit && !!onMonitor);
	// A track cut from a monitored album is not owed a file.
	const missing = (t: Track) => markMissing && !t.has_file && (t.monitored || !release?.monitored);
	let dropOver = $state(-1);
	function dropFile(e: DragEvent, t: Track) {
		dropOver = -1;
		const file = e.dataTransfer?.files[0];
		if (!canUpload || !file) return;
		e.preventDefault();
		onUpload?.(t, file);
	}
	const canDelete = (t: Track) => canEdit && !!onDeleteFile && t.has_file;
	const items = (t: Track): KebabItem[] => [
		{ key: "info", label: i18n.common_details(), icon: Info, onSelect: () => (detailId = t.id) },
		...(canMonitor
			? [
					{
						key: "monitor",
						label: t.monitored ? i18n.action_stop_monitoring_track() : i18n.action_monitor_track(),
						icon: t.monitored ? BookmarkX : Bookmark,
						disabled: monitorPendingId === t.id,
						onSelect: () => onMonitor?.(t),
					} satisfies KebabItem,
				]
			: []),
		...(canSearch ? [{ key: "search", label: i18n.action_manual_search_ellipsis(), icon: Search, onSelect: () => onManualSearch?.(t) } satisfies KebabItem] : []),
		...(canUpload ? [{ key: "upload", label: i18n.upload_button(), icon: Upload, onSelect: () => onUpload?.(t) } satisfies KebabItem] : []),
		...(canDelete(t)
			? [{ key: "delete", label: i18n.action_delete_file(), icon: Trash2, danger: true, dividerBefore: true, onSelect: () => onDeleteFile?.(t) } satisfies KebabItem]
			: []),
	];
	const iconBtn =
		"grid h-7 w-7 place-items-center rounded-md text-fg-subtle transition hover:bg-surface hover:text-fg focus-visible:ring-2 focus-visible:ring-accent-ring";
</script>

<div class="overflow-hidden rounded-lg border border-border bg-bg-elevated/70">
	{#if !compact}
		<div
			class="flex items-center justify-between gap-3 border-b border-border px-4 py-2.5 eyebrow text-[10px] text-fg-subtle"
		>
			<span>{i18n.music_tracklist()}</span>
			{#if qualityNote}
				<span class="truncate">{qualityNote}</span>
			{/if}
		</div>
	{/if}
	<ol>
		{#each listed as t (t.id)}
			<li
				ondragover={canUpload
					? (e) => {
							e.preventDefault();
							dropOver = t.id;
						}
					: undefined}
				ondragleave={() => (dropOver = -1)}
				ondrop={(e) => dropFile(e, t)}
				class={twMerge(
					"flex min-h-11 items-center border-b border-border/60 last:border-b-0",
					compact ? "gap-3 pl-3 pr-0.5" : "gap-4 pl-4 pr-1 lg:min-h-10 lg:pr-3",
					canMonitor && "lg:pl-2",
					dropOver === t.id && "bg-accent/10",
				)}
			>
				{#if canMonitor}
					<MonitorToggle
						monitored={t.monitored}
						onToggle={() => onMonitor?.(t)}
						pending={monitorPendingId === t.id}
						variant="ghost"
						size="xs"
						startLabel={i18n.action_monitor_track()}
						stopLabel={i18n.action_stop_monitoring_track()}
						class="hidden lg:grid"
					/>
				{/if}
				<span
					class={twMerge(
						"shrink-0 text-right font-mono text-fg-subtle",
						compact ? "text-[11px]" : "text-xs",
						multiDisc ? (compact ? "w-8" : "w-9") : compact ? "w-5" : "w-6",
					)}
				>
					{multiDisc ? `${t.disc}.${t.number}` : t.number}
				</span>
				<button
					type="button"
					onclick={() => (detailId = t.id)}
					class={twMerge(
						"min-w-0 flex-1 truncate py-2.5 text-left transition hover:text-accent-text",
						compact ? "text-[13.5px]" : "text-[14px]",
						missing(t) ? "text-fg-muted" : "text-fg",
					)}
					title={t.title}
				>
					{t.title}{#if otherTrackArtists(t, artistId).length}{" "}<span class="text-fg-subtle">{i18n.music_track_by({ name: peopleList(otherTrackArtists(t, artistId)) })}</span>{/if}{#if t.featuring?.length && !compact}{" "}<span class="text-fg-subtle">{i18n.music_featuring({ name: peopleList(t.featuring) })}</span>{/if}
				</button>
				{#if t.bonus && !compact}
					<span class="shrink-0 rounded-md border border-border bg-surface px-1.5 py-0.5 text-[11px] font-medium text-fg-muted">
						{i18n.music_bonus()}
					</span>
				{/if}
				{#if missing(t)}
					<LabelPill token="wanted" label={i18n.music_track_missing()} variant="translucent" />
				{/if}
				{#if t.missing_from_disk}
					<LabelPill token="wanted" label={i18n.file_missing_from_disk()} variant="translucent" />
				{/if}
				<span class={twMerge("shrink-0 text-right font-mono text-fg-muted", compact ? "text-[11px]" : "w-10 text-xs")}>
					{trackTime(t.duration)}
				</span>
				<div class="hidden w-[116px] shrink-0 items-center justify-end gap-0.5 lg:flex">
					{#if canUpload}
						<button type="button" onclick={() => onUpload?.(t)} aria-label={i18n.upload_button()} title={i18n.upload_button()} class={iconBtn}>
							<Upload size={14} aria-hidden="true" />
						</button>
					{/if}
					{#if canSearch}
						<button
							type="button"
							onclick={() => onManualSearch?.(t)}
							aria-label={i18n.music_track_manual_search_for({ title: t.title })}
							title={i18n.action_manual_search_ellipsis()}
							class={iconBtn}
						>
							<Search size={14} aria-hidden="true" />
						</button>
					{/if}
					{#if canDelete(t)}
						<button
							type="button"
							onclick={() => onDeleteFile?.(t)}
							aria-label={i18n.music_track_delete_for({ title: t.title })}
							title={i18n.action_delete_file()}
							class={twMerge(iconBtn, "hover:bg-status-failed/10 hover:text-status-failed")}
						>
							<Trash2 size={14} aria-hidden="true" />
						</button>
					{/if}
					<button type="button" onclick={() => (detailId = t.id)} aria-label={i18n.common_details()} title={i18n.common_details()} class={iconBtn}>
						<Info size={14} aria-hidden="true" />
					</button>
				</div>
				<div class="shrink-0 lg:hidden">
					<KebabMenu items={items(t)} variant="row" />
				</div>
			</li>
		{/each}
		{#each out as t (t.id)}
			<li class={twMerge("flex min-h-11 items-center border-t border-dashed border-white/20", compact ? "gap-3 pl-3 pr-0.5" : "gap-4 pl-4 pr-1 lg:pr-3", canMonitor && "lg:pl-2")}>
				{#if canMonitor}<span class="hidden w-7 shrink-0 lg:block" aria-hidden="true"></span>{/if}
				<span
					class={twMerge("shrink-0 text-right font-mono text-xs text-fg-subtle", multiDisc ? (compact ? "w-8" : "w-9") : compact ? "w-5" : "w-6")}
					aria-hidden="true">–</span
				>
				<div class="min-w-0 flex-1 py-1.5">
					<button
						type="button"
						onclick={() => (detailId = t.id)}
						class="block max-w-full truncate text-left text-[14px] text-fg-muted transition hover:text-accent-text"
						title={t.title}>{t.title}</button
					>
					{#if compact}<p class="text-[12px] text-fg-subtle">{i18n.edition_out_kept()}</p>{/if}
				</div>
				{#if !compact}<span class="shrink-0 text-[13px] text-fg-subtle">{i18n.edition_out_kept()}</span>{/if}
				<div class="shrink-0"><KebabMenu items={items(t)} variant="row" /></div>
			</li>
		{/each}
	</ol>
</div>

<TrackDetailModal
	track={detail}
	{release}
	{qualityNote}
	{canEdit}
	onManualSearch={canSearch ? onManualSearch : undefined}
	{onDeleteFile}
	onClose={() => (detailId = null)}
/>
