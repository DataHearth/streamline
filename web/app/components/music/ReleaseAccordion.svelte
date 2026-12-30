<script lang="ts">
	import { markIndex, pendingChangesQuery, unlistedTracks } from "@lib/metadata-changes";
	import type { SearchState } from "@lib/auto-search.svelte";
	import SearchButtons from "@components/shared/SearchButtons.svelte";
	import SearchOutcome from "@components/shared/SearchOutcome.svelte";
	import { ChevronRight, Tags, Upload } from "@lucide/svelte";
	import MonitorToggle from "@components/shared/MonitorToggle.svelte";
	import { slide } from "svelte/transition";
	import { cubicOut } from "svelte/easing";
	import { twMerge } from "tailwind-merge";
	import { formatDateShort } from "@lib/dates";
	import DownloadLink, { downloadsRelease } from "@components/shared/DownloadLink.svelte";
	import LabelPill from "@components/shared/LabelPill.svelte";
	import ReleaseCover from "./ReleaseCover.svelte";
	import ReleaseMark from "./ReleaseMark.svelte";
	import Tracklist from "./Tracklist.svelte";
	import ReleaseCredits from "./ReleaseCredits.svelte";
	import ReleaseEdition from "./ReleaseEdition.svelte";
	import { peopleList, qualityNote, releaseFacts, releaseGroups, releaseLine, releasePill, releaseTypeLabel, sharedWith, type Release, type Track } from "@lib/music-books";
	import { albumPosterUrl } from "@lib/posters";
	import { heldImportQuery } from "@lib/release-queue";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// Phone shape of the discography, the way SeasonAccordion is for seasons:
	// one release open at a time, its tracks inside it. An open release offers
	// both searches (SearchButtons), in the pinned bars' shape.
	let {
		releases,
		artistId,
		openId,
		onToggle,
		canEdit = false,
		searchOf,
		onSearch,
		onManualSearch,
		onMonitor,
		monitorPending = false,
		onMonitorGroup,
		onManualSearchTrack,
		onDeleteTrack,
		onMonitorTrack,
		monitorTrackPending = null,
		onTags,
		onUpload,
		onUploadTrack,
	}: {
		releases: Release[];
		// The artist whose page the releases are on.
		artistId: number;
		openId: number | undefined;
		onToggle: (id: number) => void;
		canEdit?: boolean;
		// Where a release's own automatic search stands.
		searchOf: (r: Release) => SearchState;
		onSearch: (r: Release) => void;
		onManualSearch: (r: Release) => void;
		onMonitor: (r: Release) => void;
		// The monitor write is in flight.
		monitorPending?: boolean;
		onMonitorGroup?: (releases: Release[], monitored: boolean) => void;
		// A track is never grabbed on its own: its manual search lists the
		// releases of its album.
		onManualSearchTrack?: (r: Release) => void;
		onDeleteTrack?: (t: Track) => void;
		onMonitorTrack?: (t: Track) => void;
		// The track whose monitor write is in flight.
		monitorTrackPending?: number | null;
		onTags?: (r: Release) => void;
		onUpload?: (r: Release) => void;
		onUploadTrack?: (t: Track, file?: File) => void;
	} = $props();

	let groups = $derived(releaseGroups(releases));
	const changes = pendingChangesQuery();
	// Of the one open release.
	const heldImport = heldImportQuery(() => releases.find((r) => r.id === openId), () => artistId);
	const markFor = $derived(markIndex(changes.data?.items));
</script>

{#snippet row(r: Release)}
	{const open = $derived(r.id === openId)}
	{const up = $derived(r.status === "upcoming")}
	{const pill = $derived(releasePill(r))}
	<div class={twMerge("border-b border-border", open && "bg-surface")}>
		<button
			type="button"
			onclick={() => onToggle(r.id)}
			aria-expanded={open}
			class="flex min-h-11 w-full items-center gap-3 px-4 py-3 text-left"
		>
			<div class="w-12 shrink-0">
				<ReleaseCover
					src={albumPosterUrl(r.id)}
					mark={markFor("album", r.id)}
					compact
					dim={up || (r.status === "wanted" && r.tracks_have === 0)}
					dashed={up}
					class="rounded"
				/>
			</div>
			<div class="min-w-0 flex-1">
				<p class="truncate text-[14px] font-medium text-fg">{r.title}</p>
				{#if sharedWith(r, artistId).length}
					<p class="truncate text-[12px] text-fg-muted">{i18n.music_shared_with({ names: peopleList(sharedWith(r, artistId)) })}</p>
				{/if}
				<p class="truncate font-mono text-[11px] text-fg-subtle">
					{up
						? [releaseTypeLabel(r.type), formatDateShort(r.release_date)].filter(Boolean).join(" · ")
						: releaseLine(r)}
				</p>
			</div>
			<ReleaseMark release={r} />
			<ChevronRight size={16} class={twMerge("shrink-0 text-fg-subtle transition", open && "rotate-90")} aria-hidden="true" />
		</button>
		{#if open}
			{const held = $derived(open ? heldImport() : undefined)}
			{const unlisted = $derived(unlistedTracks(changes.data?.items, r.id))}
			<div class="px-4 pb-4" transition:slide={{ duration: 200, easing: cubicOut }}>
				<div class="flex flex-wrap items-center gap-2">
					{#if pill && !held && r.status !== "available" && !(r.status === "wanted" && r.tracks_have > 0)}
						<DownloadLink status={r.status} match={(q) => downloadsRelease(q, artistId, r)}>
							<LabelPill token={pill.token} label={pill.label} variant="translucent" live={pill.live} />
						</DownloadLink>
					{/if}
					<span class="text-[13px] text-fg-muted">
						{#each releaseFacts(r, unlisted.size) as f, i (i)}{#if i > 0}{" · "}{/if}<span class={i === 0 ? "font-medium text-fg" : undefined}>{f}</span>{/each}
					</span>
				</div>
				{#if r.status === "failed"}
					<div class="mt-2 text-[12.5px] leading-snug">
						{#if r.failure_reason}
							<p class="font-mono text-[11px] text-status-failed">{r.failure_reason}</p>
						{/if}
						<p class="mt-1 text-fg-muted">{i18n.music_import_failed()}</p>
					</div>
				{/if}
				<div class="mt-3 overflow-hidden rounded-lg border border-border bg-bg-elevated empty:hidden">
					<ReleaseEdition release={r} {canEdit} {held} {unlisted} compact />
				</div>
				{#if canEdit}
					<div class="mt-3 flex gap-2">
						{#if !up}
							<SearchButtons bar onAuto={r.status === "wanted" ? () => onSearch(r) : undefined} search={searchOf(r)} onManual={() => onManualSearch(r)} />
						{/if}
						{#if onTags && r.tracks_have > 0}
							<button
								type="button"
								onclick={() => onTags(r)}
								aria-label={i18n.music_tags_panel_button()}
								title={i18n.music_tags_panel_button()}
								class="grid h-11 w-11 shrink-0 place-items-center rounded-md border border-border-strong bg-bg-elevated text-fg-muted transition active:bg-surface"
							>
								<Tags size={16} aria-hidden="true" />
							</button>
						{/if}
						{#if onUpload && !up}
							<button
								type="button"
								onclick={() => onUpload(r)}
								aria-label={i18n.upload_button()}
								title={i18n.upload_button()}
								class="grid h-11 w-11 shrink-0 place-items-center rounded-md border border-border-strong bg-bg-elevated text-fg-muted transition active:bg-surface"
							>
								<Upload size={16} aria-hidden="true" />
							</button>
						{/if}
						<MonitorToggle monitored={r.monitored} onToggle={() => onMonitor(r)} pending={monitorPending} class="rounded-md" />
						{#if up}
							<p class="self-center text-[12.5px] leading-snug text-fg-muted">
								{r.monitored ? i18n.music_upcoming_monitored() : i18n.music_upcoming_unmonitored()}
							</p>
						{/if}
					</div>
					<SearchOutcome search={searchOf(r)} onRetry={() => onSearch(r)} onManual={() => onManualSearch(r)} class="mt-3" />
				{/if}
				<div class="mt-3">
					{#if r.tracks?.length}
						<Tracklist
							tracks={r.tracks}
							release={r}
							{artistId}
							qualityNote={qualityNote(r)}
							compact
							markMissing={(r.status === "wanted" || !!held) && r.tracks_have > 0}
							{unlisted}
							{canEdit}
							onManualSearch={onManualSearchTrack ? () => onManualSearchTrack(r) : undefined}
							onDeleteFile={onDeleteTrack}
							onMonitor={onMonitorTrack}
							monitorPendingId={monitorTrackPending}
							onUpload={onUploadTrack}
						/>
					{:else if r.tracks_pending}
						<p class="rounded-lg border border-dashed border-border-strong px-4 py-6 text-center text-[13px] text-fg-muted">
							{i18n.music_tracks_fetching()}
						</p>
					{:else}
						<p class="rounded-lg border border-dashed border-border-strong px-4 py-6 text-center text-[13px] text-fg-muted">
							{i18n.music_tracklist_unannounced()}
						</p>
					{/if}
				</div>
				<div class="mt-5">
					<ReleaseCredits release={r} idScope="accordion" />
				</div>
			</div>
		{/if}
	</div>
{/snippet}

{#each groups as g (g.key)}
	{const allMonitored = $derived(g.releases.every((r) => r.monitored))}
	<div class="flex items-center justify-between gap-2 pl-4 pr-1 pt-3">
		<p class="min-w-0 truncate eyebrow text-[10.5px] text-fg-subtle">
			{g.label} · {g.releases.length}
		</p>
		{#if canEdit && onMonitorGroup}
			<MonitorToggle
				variant="ghost"
				size="xs"
				monitored={allMonitored}
				pending={monitorPending}
				startLabel={i18n.music_group_monitor({ group: g.label })}
				stopLabel={i18n.music_group_unmonitor({ group: g.label })}
				onToggle={() => onMonitorGroup(g.releases, !allMonitored)}
			/>
		{/if}
	</div>
	{#each g.releases as r (r.id)}
		{@render row(r)}
	{/each}
{/each}
