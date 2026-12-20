<script lang="ts">
	import ChangeBanners from "@components/changes/ChangeBanners.svelte";
	import Button from "@components/shared/Button.svelte";
	import { oneOf, param, setParam, syncRouteQuery } from "@lib/url-state.svelte";
	import { createQuery, useQueryClient } from "@tanstack/svelte-query";
	import { Radar, Search, Tags, Upload, UserRound } from "@lucide/svelte";
	import { api, errorText } from "@lib/api";
	import { createAction, deleteFailed, monitorToast, MUSIC, searchFailed, updateFailed } from "@lib/actions";
	import { auth } from "@lib/auth.svelte";
	import { runBulk } from "@lib/bulk";
	import { twMerge } from "tailwind-merge";
	import { formatBytes } from "@lib/format";
	import { formatRelative } from "@lib/dates";
	import { artistPosterUrl } from "@lib/posters";
	import MediaHero from "@components/shared/MediaHero.svelte";
	import MonitorSelect from "@components/shared/MonitorSelect.svelte";
	import MonitorToggle from "@components/shared/MonitorToggle.svelte";
	import LabelPill from "@components/shared/LabelPill.svelte";
	import Poster from "@components/shared/Poster.svelte";
	import Skeleton from "@components/shared/Skeleton.svelte";
	import LibraryActions from "@components/shared/LibraryActions.svelte";
	import PeopleGrid, { type PersonTile } from "@components/shared/PeopleGrid.svelte";
	import InfoCard, { type InfoRow } from "@components/shared/InfoCard.svelte";
	import Dialog from "@components/modals/Dialog.svelte";
	import ReleaseList from "@components/music/ReleaseList.svelte";
	import ReleasePanel from "@components/music/ReleasePanel.svelte";
	import ReleaseAccordion from "@components/music/ReleaseAccordion.svelte";
	import ReleaseSearchModal from "@components/music/ReleaseSearchModal.svelte";
	import ReleaseTagsModal from "@components/music/ReleaseTagsModal.svelte";
	import UploadSheet from "@components/shared/UploadSheet.svelte";
	import type { UploadEntry } from "@lib/upload";
	import DetailHistory, {
		HISTORY_KINDS,
		type HistoryKind,
	} from "@components/shared/DetailHistory.svelte";
	import { swipeTabs } from "@lib/swipe-tabs";
	import { countMissing } from "@lib/nouns";
	import {
		artistPeople,
		artistPill,
		artistSegments,
		artistTally,
		collaborators,
		creditRoleLabel,
		defaultRelease,
		listenTime,
		memberYears,
		overviewLang,
		personHref,
		personPhoto,
		reachRole,
		releasesCount,
		tracksCount,
		type Artist,
		type ArtistMonitor,
		type Member,
		type Reach,
		type Release,
		type Track,
		type TrackCredits,
		withTrackCredits,
	} from "@lib/music-books";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import { documentTitle } from "@lib/page-title.svelte";

	let id = $state("");
	let selectedId = $state<number | null>(null);
	// Phone accordion: null follows the selection, -1 is "all closed".
	let openId = $state<number | null>(null);
	let tab = $state<string>("overview");
	let tabTrack = $state<HTMLElement | null>(null);
	// Manual search opens on the whole discography ("artist") or on a release id.
	let manualOpen = $state(false);
	let manualScope = $state("artist");
	function openManual(scope: string) {
		manualScope = scope;
		manualOpen = true;
	}

	// ?tab= names the tab; a release a tile linked to rides in ?release=, which
	// alone opens the discography on it — a tile that named a release came for
	// its tracks, while a bare artist link opens on the overview, as a series
	// does. The release is written only with the discography open, or reading
	// it back would land on the discography.
	const TAB_KEYS = ["overview", "discography", "credits", "history"];
	let historyKind = $state<HistoryKind>("all");

	syncRouteQuery(
		/^\/music\/\d+$/,
		(p, path) => {
			const next = path.slice("/music/".length);
			// The route component is reused from artist to artist.
			if (next !== id) manualOpen = false;
			id = next;
			const rel = Number(param(p, "release")) || null;
			selectedId = rel;
			openId = rel;
			tab = oneOf(param(p, "tab"), TAB_KEYS, rel ? "discography" : "overview");
			historyKind = oneOf(param(p, "events"), HISTORY_KINDS, "all");
		},
		() => {
			const p = new URLSearchParams();
			const rel = tab === "discography" ? selectedId : null;
			setParam(p, "tab", tab, rel ? "discography" : "overview");
			if (rel) p.set("release", String(rel));
			if (tab === "history") setParam(p, "events", historyKind, "all");
			return p;
		},
	);

	const artistQuery = createQuery<Artist>(() => ({
		queryKey: ["music", "artist", id, overviewLang()],
		queryFn: () => api<Artist>(`/music/artists/${id}?lang=${overviewLang()}`),
		enabled: !!id,
		refetchInterval: (q) => (q.state.data?.hydrating ? 10_000 : false),
	}));
	let artist = $derived(artistQuery.data);
	let tally = $derived(artist ? artistTally(artist) : null);
	// The bar under the hero: the tally's scope by state, as the library ring.
	let segments = $derived(artist ? artistSegments(artist) : []);
	let segTotal = $derived(segments.reduce((n, sg) => n + sg.count, 0));
	// On the photo, as on the library card: only while something is pending.
	let heroPill = $derived(artist ? artistPill(artist) : null);
	let facts = $derived(
		artist
			? [artist.genre, artist.origin, artist.since ? i18n.music_since({ year: String(artist.since) }) : ""].filter(
					(f): f is string => !!f,
				)
			: [],
	);
	let selected = $derived(
		artist ? (artist.albums.find((r) => r.id === selectedId) ?? defaultRelease(artist.albums)) : undefined,
	);
	let open = $derived(openId === null ? selected?.id : openId);
	// An album is named only while the URL carries it (?release= on the
	// discography), not for the release the discography opens on by default.
	$effect(() =>
		documentTitle.claim(`/music/${id}`, [
			tab === "discography" && selected?.id === selectedId ? selected?.title : null,
			artist?.name,
		]),
	);
	// Only the Discography tab shows these. Every track's credits load behind the
	// page, and the release being looked at does not wait for them. Megabytes for
	// a large discography and only hydration changes them, so the key stays out of
	// the ["music"] prefix every monitor toggle refreshes.
	const trackCreditsKey = () => ["artist-track-credits", id];
	const allTrackCredits = createQuery<{ tracks: TrackCredits[] }>(() => ({
		queryKey: trackCreditsKey(),
		queryFn: () => api<{ tracks: TrackCredits[] }>(`/music/artists/${id}/track-credits`),
		enabled: !!id && tab === "discography",
		staleTime: Infinity,
		refetchInterval: artist?.hydrating ? 60_000 : false,
	}));
	// The minute poll can stop just before hydration writes its last credits.
	const qc = useQueryClient();
	let wasHydrating = false;
	$effect(() => {
		if (!artist) return;
		if (wasHydrating && !artist.hydrating) qc.invalidateQueries({ queryKey: trackCreditsKey() });
		wasHydrating = !!artist.hydrating;
	});
	const releaseQuery = (rid: () => number | undefined) =>
		createQuery<Release>(() => ({
			queryKey: ["music", "album", rid()],
			queryFn: () => api<Release>(`/music/albums/${rid()}`),
			enabled: tab === "discography" && (rid() ?? 0) > 0 && !allTrackCredits.data,
		}));
	const selectedRelease = releaseQuery(() => selected?.id);
	const openRelease = releaseQuery(() => open);
	let trackCredits = $derived(
		new Map<number, TrackCredits>(
			[...(selectedRelease.data?.tracks ?? []), ...(openRelease.data?.tracks ?? []), ...(allTrackCredits.data?.tracks ?? [])].map((t) => [t.id, t]),
		),
	);
	let canEdit = $derived(auth.canAddDirectly);

	function select(r: Release) {
		selectedId = r.id;
	}

	const MONITOR: { key: ArtistMonitor; label: string }[] = [
		{ key: "all", label: i18n.music_monitor_all() },
		{ key: "future", label: i18n.music_monitor_future() },
		{ key: "manual", label: i18n.music_monitor_manual() },
		{ key: "none", label: i18n.music_monitor_none() },
	];

	const setMonitor = createAction<string>(() => ({
		run: (monitor) => api(`/music/artists/${id}`, { method: "PATCH", body: { monitor } }),
		refresh: MUSIC,
		failed: updateFailed,
		succeeded: (monitor) => monitorToast(monitor !== "none"),
	}));
	let lastMonitor: ArtistMonitor = "all";
	function toggleMonitor() {
		if (!artist) return;
		if (artist.monitor === "none") setMonitor.mutate(lastMonitor);
		else {
			lastMonitor = artist.monitor;
			setMonitor.mutate("none");
		}
	}
	const monitorRelease = createAction<Release>(() => ({
		run: (r) => api(`/music/albums/${r.id}`, { method: "PATCH", body: { monitored: !r.monitored } }),
		refresh: MUSIC,
		failed: updateFailed,
		succeeded: (r) => monitorToast(!r.monitored),
	}));
	const toggleRelease = (r: Release) => monitorRelease.mutate(r);
	const monitorTrack = createAction<Track>(() => ({
		run: (t) => api(`/music/tracks/${t.id}`, { method: "PATCH", body: { monitored: !t.monitored } }),
		refresh: MUSIC,
		failed: updateFailed,
		succeeded: (t) => monitorToast(!t.monitored),
	}));
	const toggleTrack = (t: Track) => monitorTrack.mutate(t);
	let monitorTrackPending = $derived(monitorTrack.isPending ? monitorTrack.variables?.id : null);
	const monitorGroup = createAction<{ releases: Release[]; monitored: boolean }>(() => ({
		run: async ({ releases, monitored }) => {
			const res = await runBulk(
				releases.filter((r) => r.monitored !== monitored),
				(r) => api(`/music/albums/${r.id}`, { method: "PATCH", body: { monitored } }),
			);
			if (res.failed > 0) throw new Error(res.firstError);
		},
		refresh: MUSIC,
		failed: updateFailed,
		succeeded: ({ monitored }) => monitorToast(monitored),
	}));
	const toggleGroup = (releases: Release[], monitored: boolean) => monitorGroup.mutate({ releases, monitored });
	let confirmingTags = $state(false);
	const writeArtistTags = createAction<void, number>(() => ({
		run: async () => {
			let queued = 0;
			const res = await runBulk(artist?.albums.filter((r) => r.tracks_have > 0) ?? [], async (r) => {
				const written = await api<{ queued: number }>(`/music/albums/${r.id}/tags/apply`, { method: "POST" });
				queued += written.queued;
			});
			if (res.failed > 0) throw new Error(res.firstError);
			return queued;
		},
		refresh: [["music", "album-tags"]],
		failed: updateFailed,
		detail: (e) => e.message,
		succeeded: (_, queued) =>
			queued === 1
				? i18n.music_tags_panel_written_one({ count: String(queued) })
				: i18n.music_tags_panel_written_other({ count: String(queued) }),
	}));
	const searchNow = createAction<{ path: string; title: string }>(() => ({
		run: ({ path }) => api(path, { method: "POST" }),
		refresh: [],
		failed: searchFailed,
		succeeded: ({ title }) => i18n.music_search_started({ title }),
	}));
	function searchMissing() {
		if (artist) searchNow.mutate({ path: `/music/artists/${id}/search-now`, title: artist.name });
	}
	const searchRelease = (r: Release) => searchNow.mutate({ path: `/music/albums/${r.id}/search-now`, title: r.title });
	let deletingTrack = $state<Track | null>(null);
	let tagsRelease = $state<Release | null>(null);
	type UploadTarget = { target: "album" | "track" | "artist"; id: number; hasFiles: boolean; initial?: UploadEntry[] };
	let uploading = $state<UploadTarget | null>(null);
	const uploadRelease = (r: Release) => (uploading = { target: "album", id: r.id, hasFiles: r.tracks_have > 0 });
	const uploadTrack = (t: Track, file?: File) =>
		(uploading = { target: "track", id: t.id, hasFiles: t.has_file && !t.missing_from_disk, initial: file ? [{ file, path: file.name }] : [] });
	const delTrack = createAction<Track>(() => ({
		run: (t) => api(`/music/tracks/${t.id}/file`, { method: "DELETE" }),
		refresh: MUSIC,
		failed: deleteFailed,
		succeeded: () => i18n.file_deleted(),
		after: () => (deletingTrack = null),
	}));
	function deleteTrack() {
		if (deletingTrack) delTrack.mutate(deletingTrack);
	}

	let meta = $derived.by(() => {
		if (!artist || !tally) return [];
		const p: string[] = [releasesCount(tally.out)];
		if (tally.upcoming) p.push(i18n.music_n_upcoming({ count: String(tally.upcoming) }));
		p.push(tracksCount(artist.tracks_have));
		const heldSeconds = artist.albums
			.flatMap((r) => r.tracks ?? [])
			.reduce((sum, t) => sum + (t.has_file ? t.duration : 0), 0);
		if (heldSeconds) p.push(listenTime(heldSeconds));
		if (artist.size) p.push(formatBytes(artist.size, ""));
		return p;
	});

	// The cast and crew of a discography. The overview shows the line-up and
	// the few names that recur most; Credits shows everyone, by what they did.
	let people = $derived(artist ? artistPeople(artist) : null);
	let tabs = $derived([
		{ key: "overview", label: i18n.common_overview(), n: null },
		{ key: "discography", label: i18n.music_discography(), n: artist?.albums.length ?? null },
		{ key: "credits", label: i18n.music_credits(), n: people?.total || null },
		{ key: "history", label: i18n.common_history(), n: null },
	]);
	let collabs = $derived(people ? collaborators(people, 6) : []);
	let moreCredits = $derived(!!people && people.total > people.current.length + collabs.length);
	const memberTile = (m: Member): PersonTile => ({
		key: m.name,
		name: m.name,
		photo: personPhoto(m),
		href: personHref(m),
		role: m.instruments.join(", "),
		note: memberYears(m),
		dim: !!m.to,
	});
	const reachTile = (x: Reach, role: string): PersonTile => ({
		key: x.person.name,
		name: x.person.name,
		photo: personPhoto(x.person),
		href: personHref(x.person),
		role,
		note: releasesCount(x.releases),
	});
	let creditSections = $derived(
		people
			? [
					{ key: "members", title: i18n.lookup_members(), people: people.current.map(memberTile) },
					{ key: "former", title: i18n.music_members_former(), people: people.former.map(memberTile) },
					{ key: "featured", title: i18n.music_featured_artists(), people: people.featured.map((x) => reachTile(x, tracksCount(x.tracks))) },
					{ key: "musicians", title: i18n.music_musicians(), people: people.musicians.map((x) => reachTile(x, x.instruments.join(", "))) },
					{ key: "production", title: i18n.music_production(), people: people.production.map((x) => reachTile(x, x.roles.map(creditRoleLabel).join(" · "))) },
				].filter((s) => s.people.length > 0)
			: [],
	);

	let artistRows = $derived.by<InfoRow[]>(() => {
		if (!artist) return [];
		const labels = [...new Set(artist.albums.map((r) => r.label).filter((l): l is string => !!l))];
		const rows: InfoRow[] = [];
		if (artist.type) rows.push({ label: i18n.common_type(), value: artist.type === "group" ? i18n.lookup_group() : i18n.common_person(), mono: false });
		if (artist.genre) rows.push({ label: i18n.music_fact_genre(), value: artist.genre, mono: false });
		if (artist.origin) rows.push({ label: i18n.music_fact_from(), value: artist.origin, mono: false });
		if (artist.since) rows.push({ label: i18n.music_fact_since(), value: String(artist.since) });
		if (labels.length) rows.push({ label: labels.length === 1 ? i18n.music_fact_label() : i18n.music_fact_labels(), value: labels.join(", "), mono: false });
		if (artist.overview_source)
			rows.push({ label: i18n.music_overview_source(), value: [{ text: i18n.music_overview_license(), href: artist.overview_source, external: true }], mono: false });
		if (artist.mbid)
			rows.push({ label: "MusicBrainz", value: [{ text: artist.mbid.slice(0, 8), href: `https://musicbrainz.org/artist/${artist.mbid}`, external: true }], mono: true });
		return rows;
	});
	let libraryRows = $derived.by<InfoRow[]>(() => {
		if (!artist || !tally) return [];
		return [
			{ label: i18n.quality_profile(), value: artist.quality_profile || i18n.quality_server_default() },
			{ label: i18n.action_monitor(), value: MONITOR.find((o) => o.key === artist.monitor)?.label ?? "", mono: false },
			{ label: i18n.music_fact_releases(), value: `${tally.have} / ${tally.released}` },
			{ label: i18n.music_fact_on_disk(), value: formatBytes(artist.size, "") },
			{ label: i18n.music_fact_last_added(), value: formatRelative(artist.added_at) },
		];
	});
	const h3 = "eyebrow text-[11px] text-fg-subtle";
</script>

{#if artistQuery.isLoading || !id}
	<span class="sr-only" role="status">{i18n.common_loading()}</span>
	<div class="px-4 pt-6 md:px-8">
		<Skeleton w="80px" h={28} />
		<div class="mt-8 flex flex-col items-center gap-6 md:flex-row md:items-end">
			<div class="h-44 w-44 animate-pulse rounded-full bg-white/[0.06] md:h-[180px] md:w-[180px]"></div>
			<div class="flex w-full flex-col gap-3">
				<Skeleton w="60%" h={36} />
				<Skeleton w="40%" h={14} />
			</div>
		</div>
	</div>
{:else if artistQuery.isError || !artist || !tally}
	<div class="px-4 pt-6 md:px-8">
		<div class="rounded-lg border border-dashed border-status-failed/40 bg-status-failed/5 py-12 text-center">
			<p class="text-sm font-semibold text-status-failed">{i18n.music_load_artist_failed()}</p>
			<p class="mt-1 text-xs text-fg-subtle">{errorText(artistQuery.error, i18n.common_unknown_error())}</p>
		</div>
	</div>
{:else}
	<div class={twMerge(canEdit && "pb-24 md:pb-0")}>
		<MediaHero
			backdrop={artistPosterUrl(artist.id)}
			backHref="/music"
			backLabel={i18n.music_label()}
			cols="md:grid-cols-[180px_1fr] lg:grid-cols-[220px_1fr]"
			artWrap="w-44"
			labelId="artist-title"
			title={artist.name}
			{facts}
			meta={meta}
			overview={artist.overview}
		>
			{#snippet art()}
				<div class="relative">
					<div class="relative aspect-square w-full overflow-hidden rounded-full bg-bg-card shadow-[0_24px_48px_rgb(0_0_0_/0.5)]">
						<div class="absolute inset-0 grid place-items-center text-fg-faint">
							<UserRound class="h-1/3 w-1/3" aria-hidden="true" />
						</div>
						<Poster src={artistPosterUrl(artist.id)} alt="" loading="eager" class="relative h-full w-full object-cover" />
					</div>
					{#if heroPill}
						<span class="absolute bottom-0 left-1/2 -translate-x-1/2 translate-y-1/2">
							<LabelPill token={heroPill.token} label={heroPill.label} live={heroPill.live} size="md" />
						</span>
					{/if}
				</div>
			{/snippet}
			{#snippet extra()}
				{#if tally.released > 0}
					<div class="mt-5 max-w-[560px]">
						<div class="mb-2 font-mono text-xs text-fg-muted">
							<span class="text-fg">{tally.have}</span> / {tally.released}
							<span class="text-fg-subtle">{i18n.music_releases_complete()}</span>
							{#if tally.downloading}
								<span class="mr-[1ch] text-fg-faint">·</span><span class="text-status-downloading">{i18n.music_n_downloading({ count: String(tally.downloading) })}</span>
							{/if}
							{#if tally.wanted}
								<span class="mr-[1ch] text-fg-faint">·</span><span class="text-status-wanted">{i18n.music_n_wanted({ count: String(tally.wanted) })}</span>
							{/if}
							{#if tally.missing}
								<span class="mr-[1ch] text-fg-faint">·</span><span class="text-status-missing">{countMissing(tally.missing)}</span>
							{/if}
						</div>
						<div class="flex h-[3px] w-full overflow-hidden rounded-full bg-white/[0.08]" aria-hidden="true">
							{#each segments as sg (sg.token)}
								<div style:width="{(sg.count / segTotal) * 100}%" style:background-color="var(--status-{sg.token})"></div>
							{/each}
						</div>
					</div>
				{/if}
			{/snippet}
			{#snippet actions()}
				{#if canEdit}
					<!-- Two lines from md, as on the series page: what the artist follows
					     (label, select, bookmark), then the searches and the menu.
					     The automatic search (Search missing, or Search now with nothing
					     wanted) and Manual search, which lists results to pick from for
					     the discography or one release. One flow in DOM order: a phone
					     keeps label over select + bookmark + menu, with the searches in
					     the pinned bar. The other buttons are icons below 700px of row: in
					     French the labelled row is 695, and the menu would wrap onto a
					     third line. -->
					<div class="@container">
					<div class="flex flex-wrap items-center gap-2 md:gap-x-2.5 md:gap-y-3">
						<span class="basis-full eyebrow text-[10.5px] text-fg-subtle md:basis-auto">{i18n.action_monitor()}</span>
						<MonitorSelect
							value={artist.monitor}
							options={MONITOR}
							onChange={(v) => setMonitor.mutate(v)}
							label={i18n.action_monitor()}
							class="flex-1 md:flex-none"
						/>
						<MonitorToggle monitored={artist.monitor !== "none"} onToggle={toggleMonitor} pending={setMonitor.isPending} />
						<span class="hidden h-0 basis-full md:block" aria-hidden="true"></span>
						<!-- Always offered, as the book page's Search now: with nothing
						     wanted it looks for upgrades to what the profile allows. -->
						<Button
							class="hidden h-11 md:inline-flex"
							type="button"
							onclick={searchMissing}
							disabled={artist.monitor === "none"}
						>
							<Radar size={16} aria-hidden="true" />
							{tally.wanted > 0 ? i18n.music_search_missing() : i18n.music_search_now()}
						</Button>
						<button
							type="button"
							onclick={() => openManual("artist")}
							aria-label={i18n.action_manual_search()}
							title={i18n.action_manual_search()}
							class={twMerge(
								"hidden h-11 min-w-11 items-center justify-center gap-2 rounded-lg border border-border-strong bg-white/[0.08] text-[14px] font-medium text-fg backdrop-blur-sm transition hover:bg-white/[0.14] md:inline-flex",
								"px-3 @min-[700px]:px-4",
							)}
						>
							<Search size={16} aria-hidden="true" />
							<span class="hidden @min-[700px]:inline">{i18n.action_manual_search()}</span>
						</button>
						{#if artist.tracks_have > 0}
							<button
								type="button"
								onclick={() => (confirmingTags = true)}
								aria-label={i18n.music_tags_panel_button()}
								title={i18n.music_tags_panel_button()}
								class={twMerge(
									"inline-flex h-11 min-w-11 items-center justify-center gap-2 rounded-lg border border-border-strong bg-white/[0.08] text-[14px] font-medium text-fg backdrop-blur-sm transition hover:bg-white/[0.14]",
									"px-3 @min-[700px]:px-4",
								)}
							>
								<Tags size={16} aria-hidden="true" />
								<span class="hidden @min-[700px]:inline">{i18n.music_tags_panel_button()}</span>
							</button>
						{/if}
						<button
							type="button"
							onclick={() => (uploading = { target: "artist", id: artist.id, hasFiles: artist.size > 0 })}
							aria-label={i18n.upload_button()}
							title={i18n.upload_button()}
							class={twMerge(
								"inline-flex h-11 min-w-11 items-center justify-center gap-2 rounded-lg border border-border-strong bg-white/[0.08] text-[14px] font-medium text-fg backdrop-blur-sm transition hover:bg-white/[0.14]",
								"px-3 @min-[700px]:px-4",
							)}
						>
							<Upload size={16} aria-hidden="true" />
							<span class="hidden @min-[700px]:inline">{i18n.upload_button()}</span>
						</button>
						<LibraryActions
							base={`/music/artists/${artist.id}`}
							title={artist.name}
							media="music"
							queryKey="music"
							backHref="/music"
							hasFiles={artist.size > 0}
							profile={artist.quality_profile}
							removeBody={i18n.music_remove_body()}
							filesLabel={i18n.music_delete_files_label()}
						/>
					</div>
					</div>
				{/if}
			{/snippet}
		</MediaHero>

		<ChangeBanners type="artist" id={artist.id} class="px-4 pt-4 md:px-8" />

		<nav class="sticky top-(--top-bar-height) z-10 border-b border-border bg-bg-deep/70 px-4 backdrop-blur-md saturate-150 md:px-8">
			<div bind:this={tabTrack} class="flex w-full gap-0.5 overflow-x-auto overflow-y-hidden [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
				{#each tabs as t (t.key)}
					{@const active = tab === t.key}
					<button
						type="button"
						onclick={() => (tab = t.key)}
						aria-current={active ? "page" : undefined}
						class={twMerge("relative -mb-px shrink-0 px-3 py-3.5 text-[13px] font-medium transition md:px-4", active ? "text-fg" : "text-fg-subtle hover:text-fg")}
					>
						<span>{t.label}</span>
						{#if t.n != null}<span class="ml-1.5 font-mono text-[11px] text-fg-subtle">{t.n}</span>{/if}
						{#if active}<span aria-hidden="true" class="absolute inset-x-3 -bottom-px h-0.5 rounded-t-sm bg-accent"></span>{/if}
					</button>
				{/each}
			</div>
		</nav>

		<div use:swipeTabs={{ keys: tabs.map((t) => t.key), current: tab, onChange: (k) => (tab = k), track: tabTrack }} class="min-h-[60dvh]">
		{#if tab === "discography"}
			<div class="md:hidden">
				<ReleaseAccordion
					releases={artist.albums.map((r) => withTrackCredits(r, trackCredits))}
					artistId={artist.id}
					openId={open}
					onToggle={(rid) => (openId = open === rid ? -1 : rid)}
					{canEdit}
					onSearch={searchRelease}
					onManualSearch={(r) => openManual(String(r.id))}
					onMonitor={toggleRelease}
					monitorPending={monitorRelease.isPending || monitorGroup.isPending}
					onMonitorGroup={toggleGroup}
					onManualSearchTrack={(r) => openManual(String(r.id))}
					onDeleteTrack={(t) => (deletingTrack = t)}
					onMonitorTrack={toggleTrack}
					{monitorTrackPending}
					onTags={(r) => (tagsRelease = r)}
					onUpload={uploadRelease}
					onUploadTrack={uploadTrack}
				/>
			</div>
			<!-- 1fr, not minmax(0,1fr): the browser Tailwind build hangs the tab on
			     an arbitrary grid template that ends in `minmax(0,1fr)]`. The panel is
			     min-w-0, which gives the same floor. -->
			<div class="hidden gap-6 px-8 py-6 md:grid md:grid-cols-[200px_1fr] lg:grid-cols-[250px_1fr]">
				<!-- The top bar (4rem), the sticky tab strip and the grid's own padding
				     sit above it, so the list scrolls on its own beside a long panel. -->
				<div class="sticky top-[calc(var(--top-bar-height)+4.5rem)] max-h-[calc(100dvh-var(--top-bar-height)-6rem)] self-start overflow-y-auto overscroll-contain">
					{#key artist.id}
						<ReleaseList
							releases={artist.albums}
							selectedId={selected?.id}
							onSelect={select}
							onMonitorGroup={canEdit ? toggleGroup : undefined}
							monitorPending={monitorRelease.isPending || monitorGroup.isPending}
						/>
					{/key}
				</div>
				{#if selected}
					<ReleasePanel
						release={withTrackCredits(selected, trackCredits)}
						artistId={artist.id}
						{canEdit}
						onSearch={() => searchRelease(selected)}
						onManualSearch={() => openManual(String(selected.id))}
						onMonitor={() => toggleRelease(selected)}
						monitorPending={monitorRelease.isPending}
						onManualSearchTrack={() => openManual(String(selected.id))}
						onDeleteTrack={(t) => (deletingTrack = t)}
						onMonitorTrack={toggleTrack}
						{monitorTrackPending}
						onTags={() => (tagsRelease = selected)}
						onUpload={() => uploadRelease(selected)}
						onUploadTrack={uploadTrack}
					/>
				{/if}
			</div>
		{:else if tab === "credits"}
			<div class="flex flex-col gap-8 px-4 py-6 md:px-8">
				{#each creditSections as s (s.key)}
					<section aria-labelledby="credits-{s.key}">
						<h2 id="credits-{s.key}" class="mb-3 flex items-baseline gap-2 {h3}">
							{s.title}<span class="tracking-normal">{s.people.length}</span>
						</h2>
						<PeopleGrid people={s.people} round />
					</section>
				{:else}
					<div class="rounded-lg border border-dashed border-border bg-bg-elevated/40 py-10 text-center">
						<p class="text-sm font-medium text-fg">{i18n.music_no_credits()}</p>
						<p class="mt-1 text-xs text-fg-muted">{i18n.music_no_credits_help()}</p>
					</div>
				{/each}
			</div>
		{:else if tab === "history"}
			<div class="px-4 py-6 md:px-8">
				<DetailHistory artistId={artist.id} bind:kind={historyKind} />
			</div>
		{:else}
			<!-- The movie and series overview: about and people on the left, the
			     facts beside them. -->
			<div class="grid gap-6 px-4 py-6 md:grid-cols-[1fr_260px] md:gap-7 md:px-8 lg:grid-cols-[1fr_320px] lg:gap-10">
				<section class="min-w-0" aria-labelledby="artist-about">
					<h2 id="artist-about" class={h3}>{i18n.lookup_about()}</h2>
					<p class="mt-3 max-w-[720px] text-sm leading-relaxed text-fg-muted [text-wrap:pretty]">
						{artist.overview ?? i18n.music_no_overview()}
					</p>
					{#if people && people.current.length > 0}
						<div class="my-5 h-px bg-border"></div>
						{@render head(i18n.lookup_members(), moreCredits)}
						<PeopleGrid people={people.current.map(memberTile)} dense round />
					{/if}
					{#if collabs.length > 0}
						<div class="my-5 h-px bg-border"></div>
						{@render head(i18n.music_collaborators(), moreCredits && !people?.current.length)}
						<PeopleGrid people={collabs.map((x) => reachTile(x, reachRole(x)))} layout="list" round />
					{/if}
				</section>
				<aside class="flex min-w-0 flex-col gap-4">
					<InfoCard id="artist-info" title={i18n.music_artist()} rows={artistRows} />
					<InfoCard id="artist-library" title={i18n.nav_library()} rows={libraryRows} />
				</aside>
			</div>
		{/if}
		</div>

		{#if canEdit}
			<!-- Phone: the searches, as on the book page — the automatic one, then
			     the manual one as an icon. -->
			<div
				class="fixed inset-x-0 bottom-[calc(env(safe-area-inset-bottom)+3.5rem)] z-30 flex items-center gap-2 border-t border-border bg-bg-elevated/95 px-3 pb-4 pt-2.5 backdrop-blur-md md:hidden"
			>
					<button
						type="button"
						onclick={searchMissing}
						disabled={artist.monitor === "none"}
						class="inline-flex h-11 min-w-0 flex-1 items-center justify-center gap-2 rounded-lg bg-accent text-[14px] font-semibold text-fg-on-accent disabled:opacity-50"
					>
						<Radar size={16} aria-hidden="true" />
						{tally.wanted > 0 ? i18n.music_search_missing() : i18n.music_search_now()}
					</button>
					<button
						type="button"
						onclick={() => openManual("artist")}
						aria-label={i18n.action_manual_search()}
						title={i18n.action_manual_search()}
						class="grid h-11 w-11 shrink-0 place-items-center rounded-lg border border-border-strong bg-bg-elevated text-fg-muted transition active:bg-surface"
					>
						<Search size={18} aria-hidden="true" />
					</button>
			</div>
		{/if}

		{#if canEdit}
			<ReleaseSearchModal open={manualOpen} {artist} initialScope={manualScope} onClose={() => (manualOpen = false)} />
			<ReleaseTagsModal release={tagsRelease} onClose={() => (tagsRelease = null)} />
			{#if uploading}
				<UploadSheet {...uploading} onDone={() => (uploading = null)} />
			{/if}
		{/if}

		<Dialog
			open={confirmingTags}
			title={i18n.music_tags_artist_title({ name: artist.name })}
			onClose={() => (confirmingTags = false)}
			actions={[
				{ label: i18n.common_cancel(), variant: "ghost", autofocus: true },
				{ label: i18n.music_tags_panel_write(), variant: "primary", onClick: () => writeArtistTags.mutate() },
			]}
		>
			<p class="text-sm leading-relaxed text-fg-muted [text-wrap:pretty]">
				{artist.tracks_have === 1
					? i18n.music_tags_artist_body_one({ count: String(artist.tracks_have) })
					: i18n.music_tags_artist_body_other({ count: String(artist.tracks_have) })}
			</p>
		</Dialog>

		<Dialog
			open={!!deletingTrack}
			title={i18n.music_delete_track_title({ title: deletingTrack?.title ?? "" })}
			onClose={() => (deletingTrack = null)}
			actions={[
				{ label: i18n.common_cancel(), variant: "ghost", autofocus: true },
				{ label: i18n.action_delete_file(), variant: "danger", dismiss: false, pending: delTrack.isPending, onClick: deleteTrack },
			]}
		>
			<p class="text-sm leading-relaxed text-fg-muted [text-wrap:pretty]">{i18n.music_delete_track_body()}</p>
		</Dialog>
	</div>
{/if}

{#snippet head(title: string, more: boolean)}
	<div class="mb-3 flex items-baseline justify-between gap-3">
		<h3 class={h3}>{title}</h3>
		{#if more}
			<button type="button" onclick={() => (tab = "credits")} class="touch-hit font-mono text-[11px] text-accent-text transition hover:text-accent">
				{i18n.common_view_all()}
			</button>
		{/if}
	</div>
{/snippet}
