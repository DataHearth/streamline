<script lang="ts">
	import ChangeBanners from "@components/changes/ChangeBanners.svelte";
	import type { SearchState } from "@lib/auto-search.svelte";
	import SearchButtons from "@components/shared/SearchButtons.svelte";
	import SearchOutcome from "@components/shared/SearchOutcome.svelte";
	import { Tags, Upload } from "@lucide/svelte";
	import MonitorToggle from "@components/shared/MonitorToggle.svelte";
	import DownloadLink, { downloadsRelease } from "@components/shared/DownloadLink.svelte";
	import LabelPill from "@components/shared/LabelPill.svelte";
	import ReleaseCover from "./ReleaseCover.svelte";
	import Tracklist from "./Tracklist.svelte";
	import ReleaseCredits from "./ReleaseCredits.svelte";
	import ReleaseEdition from "./ReleaseEdition.svelte";
	import { peopleList, qualityNote, releaseFacts, releasePill, releaseTypeLabel, releaseYear, sharedWith, type Release, type Track } from "@lib/music-books";
	import { pendingChangesQuery, unlistedTracks } from "@lib/metadata-changes";
	import { albumPosterUrl } from "@lib/posters";
	import { heldImportQuery } from "@lib/release-queue";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// The selected release, right of the list from md. Two searches, as on every
	// page (SearchButtons), the automatic one while the release is wanted.
	// Monitoring is per release too.
	let {
		release: r,
		artistId,
		canEdit = false,
		search,
		onSearch,
		onManualSearch,
		onMonitor,
		monitorPending = false,
		onManualSearchTrack,
		onDeleteTrack,
		onMonitorTrack,
		monitorTrackPending = null,
		onTags,
		onUpload,
		onUploadTrack,
	}: {
		release: Release;
		// The artist whose page the release is on.
		artistId: number;
		canEdit?: boolean;
		// The release's own automatic search.
		search: SearchState;
		onSearch: () => void;
		onManualSearch: () => void;
		onMonitor: () => void;
		// The monitor write is in flight.
		monitorPending?: boolean;
		// A track is never grabbed on its own: its manual search lists the
		// releases of its album.
		onManualSearchTrack?: () => void;
		onDeleteTrack?: (t: Track) => void;
		onMonitorTrack?: (t: Track) => void;
		// The track whose monitor write is in flight.
		monitorTrackPending?: number | null;
		// The release's tag panel, for a release holding files.
		onTags?: () => void;
		// Files onto the release, or onto one of its tracks (a file may come with a drop).
		onUpload?: () => void;
		onUploadTrack?: (t: Track, file?: File) => void;
	} = $props();

	let up = $derived(r.status === "upcoming");
	let failed = $derived(r.status === "failed");
	const heldImport = heldImportQuery(() => r, () => artistId);
	let held = $derived(heldImport());
	const changes = pendingChangesQuery();
	let unlisted = $derived(unlistedTracks(changes.data?.items, r.id));
	// The facts count what is there and the bands below say what waits, so the
	// pill is for what neither says.
	let pill = $derived(held || r.status === "available" || (r.status === "wanted" && r.tracks_have > 0) ? null : releasePill(r));
	let facts = $derived(releaseFacts(r, unlisted.size));
	let shared = $derived(sharedWith(r, artistId));
	const caps = "eyebrow text-[11px] text-fg-muted";
</script>

<section aria-labelledby="release-title" class="min-w-0">
	<ChangeBanners type="album" id={r.id} class="mb-3" />
	<div class="overflow-hidden rounded-lg border border-border bg-bg-elevated/70">
	<div class="flex items-start gap-4 p-4 lg:gap-6 lg:p-5">
		<div class="w-[112px] shrink-0 lg:w-[148px]">
			<ReleaseCover src={albumPosterUrl(r.id)} dim={up} dashed={up} />
		</div>
		<!-- A container, so Manual search can drop its label where this column
		     is narrow (tablet, and lg until ~1180px) instead of wrapping the
		     bookmark onto a line of its own. -->
		<div class="@container min-w-0 flex-1">
			<div class="flex flex-wrap items-center gap-2">
				{#if pill}
					<DownloadLink status={r.status} match={(q) => downloadsRelease(q, artistId, r)}>
						<LabelPill token={pill.token} label={pill.label} size="md" variant="translucent" live={pill.live} />
					</DownloadLink>
				{/if}
				<span class={caps}>{releaseTypeLabel(r.type)}</span>
				{#if !up && releaseYear(r)}
					<span class="text-fg-faint" aria-hidden="true">·</span>
					<span class={caps}>{releaseYear(r)}</span>
				{/if}
			</div>
			<h2 id="release-title" class="mt-2.5 text-2xl font-bold leading-[1.15] tracking-tight text-fg lg:text-[32px]">{r.title}</h2>
			{#if shared.length}
				<p class="mt-1 text-[13px] text-fg-muted">{i18n.music_shared_with({ names: peopleList(shared) })}</p>
			{/if}
			<div class="mt-2.5 flex flex-wrap items-center gap-2 text-sm text-fg-muted">
				{#each facts as f, i (i)}
					{#if i > 0}<span class="text-fg-faint" aria-hidden="true">·</span>{/if}
					<span class={i === 0 ? "font-medium text-fg" : undefined}>{f}</span>
				{/each}
			</div>
			{#if failed}
				<div class="mt-3 text-[13px] leading-snug">
					{#if r.failure_reason}
						<p class="font-mono text-xs text-status-failed">{r.failure_reason}</p>
					{/if}
					<p class="mt-1 text-fg-muted">{i18n.music_import_failed()}</p>
				</div>
			{/if}
			{#if canEdit}
				<div class="mt-4 flex flex-wrap items-center gap-1.5">
					{#if !up}
						<SearchButtons size="panel" labelFrom={448} onAuto={r.status === "wanted" ? onSearch : undefined} {search} onManual={onManualSearch} />
					{/if}
					{#if onTags && r.tracks_have > 0}
						<button
							type="button"
							onclick={onTags}
							aria-label={i18n.music_tags_panel_button()}
							title={i18n.music_tags_panel_button()}
							class="inline-flex h-11 min-w-11 items-center justify-center gap-2 rounded-md border border-border-strong bg-white/[0.06] px-2 text-[13px] font-medium text-fg transition hover:bg-white/[0.12] lg:h-9 lg:min-w-9 @md:px-3"
						>
							<Tags size={15} aria-hidden="true" />
							<span class="hidden @md:inline">{i18n.music_tags_panel_button()}</span>
						</button>
					{/if}
					{#if onUpload && !up}
						<button
							type="button"
							onclick={onUpload}
							aria-label={i18n.upload_button()}
							title={i18n.upload_button()}
							class="inline-flex h-11 min-w-11 items-center justify-center gap-2 rounded-md border border-border-strong bg-white/[0.06] px-2 text-[13px] font-medium text-fg transition hover:bg-white/[0.12] lg:h-9 lg:min-w-9 @md:px-3"
						>
							<Upload size={15} aria-hidden="true" />
							<span class="hidden @md:inline">{i18n.upload_button()}</span>
						</button>
					{/if}
					<MonitorToggle monitored={r.monitored} onToggle={onMonitor} pending={monitorPending} size="sm" class="rounded-md" />
					{#if up}
						<span class="text-[13px] text-fg-muted">
							{r.monitored ? i18n.music_upcoming_monitored() : i18n.music_upcoming_unmonitored()}
						</span>
					{/if}
				</div>
				<SearchOutcome {search} onRetry={onSearch} onManual={onManualSearch} class="mt-3" />
			{/if}
		</div>
	</div>
	{#key r.id}
		<ReleaseEdition release={r} {canEdit} {held} {unlisted} />
	{/key}
	</div>

	<div class="mt-4">
		{#if r.tracks?.length}
			<Tracklist
				tracks={r.tracks}
				release={r}
				{artistId}
				qualityNote={qualityNote(r)}
				markMissing={(r.status === "wanted" || !!held) && r.tracks_have > 0}
				{unlisted}
				{canEdit}
				onManualSearch={onManualSearchTrack ? () => onManualSearchTrack() : undefined}
				onDeleteFile={onDeleteTrack}
				onMonitor={onMonitorTrack}
				monitorPendingId={monitorTrackPending}
				onUpload={onUploadTrack}
			/>
		{:else if r.tracks_pending}
			<div class="rounded-lg border border-dashed border-border-strong px-6 py-10 text-center">
				<p class="text-[14px] font-medium text-fg-muted">{i18n.music_tracks_fetching()}</p>
			</div>
		{:else}
			<div class="rounded-lg border border-dashed border-border-strong px-6 py-10 text-center">
				<p class="text-[14px] font-medium text-fg-muted">{i18n.music_tracklist_unannounced()}</p>
				<p class="mt-1 text-[12.5px] text-fg-subtle">{i18n.music_tracklist_unannounced_hint()}</p>
			</div>
		{/if}
	</div>

	<div class="mt-6">
		<ReleaseCredits release={r} />
	</div>
</section>
