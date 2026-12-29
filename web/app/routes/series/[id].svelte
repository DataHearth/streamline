<script lang="ts">
	import DownloadLink from "@components/shared/DownloadLink.svelte";
	import ChangeBanners from "@components/changes/ChangeBanners.svelte";
	import Button from "@components/shared/Button.svelte";
	import ClampedText from "@components/shared/ClampedText.svelte";
	import { around } from "@lib/message-parts";
	import {
		NOUN_EPISODE,
		countAvailable,
		countDownloading,
		countImporting,
		countMissing,
		countUnaired,
		countWanted,
		seasonCount,
	} from "@lib/nouns";
	import { auth } from "@lib/auth.svelte";
	import {
		createQuery,
	} from "@tanstack/svelte-query";
	import { params, goto } from "@roxi/routify";
	import { onMount } from "svelte";
	import { fromAction } from "svelte/attachments";
	import { oneOf, param, setParam, syncRouteQuery } from "@lib/url-state.svelte";
	import {
		Tv,
		ArrowLeft,
		Search,
		ExternalLink,
		Trash2,
	} from "@lucide/svelte";
	import { api, errorText } from "@lib/api";
	import { createAction, deleteFailed, monitorToast, refreshFailed, SERIES, updateFailed } from "@lib/actions";
	import MonitorToggle from "@components/shared/MonitorToggle.svelte";
	import MonitorSplitButton from "@components/shared/MonitorSplitButton.svelte";
	import { twMerge } from "tailwind-merge";
	import { missingEpisodes, seasonTallies, seriesStatusLabel, sumTallies } from "@lib/status";
	import { tvPosterUrl } from "@lib/posters";
	import { listHref, SERIES_SEARCH } from "@lib/prefs";
	import { formatDate } from "@lib/dates";
	import Poster from "@components/shared/Poster.svelte";
	import LabelPill from "@components/shared/LabelPill.svelte";
	import SeasonProgress from "@components/series/SeasonProgress.svelte";
	import Checkbox from "@components/forms/Checkbox.svelte";
	import Dialog from "@components/modals/Dialog.svelte";
	import DeleteTitleDialog from "@components/shared/DeleteTitleDialog.svelte";
	import ReidentifyDialog from "@components/shared/ReidentifyDialog.svelte";
	import SeriesRenamePreviewModal from "@components/series/SeriesRenamePreviewModal.svelte";
	import { defaultProfileName } from "@lib/quality-profiles";
	import QualityProfileModal from "@components/shared/QualityProfileModal.svelte";
	import SeriesTypeModal from "@components/series/SeriesTypeModal.svelte";
	import SeasonStrip from "@components/series/SeasonStrip.svelte";
	import SeasonAccordion from "@components/series/SeasonAccordion.svelte";
	import EpisodeTable from "@components/series/EpisodeTable.svelte";
	import EpisodeDetailModal from "@components/series/EpisodeDetailModal.svelte";
	import { createAutoSearch } from "@lib/auto-search.svelte";
	import PhoneActionBar from "@components/shared/PhoneActionBar.svelte";
	import SearchButtons from "@components/shared/SearchButtons.svelte";
	import SearchOutcome from "@components/shared/SearchOutcome.svelte";
	import SeriesManualSearchModal from "@components/series/SeriesManualSearchModal.svelte";
	import SeriesReleaseSearchModal from "@components/series/SeriesReleaseSearchModal.svelte";
	import { existingFromEpisode } from "@lib/release-facts";
	import SeriesKebabMenu from "@components/series/SeriesKebabMenu.svelte";
	import DetailCast from "@components/shared/DetailCast.svelte";
	import DetailHistory, {
		HISTORY_KINDS,
		type HistoryKind,
	} from "@components/shared/DetailHistory.svelte";
	import { swipeTabs } from "@lib/swipe-tabs";
	import DetailAbout from "@components/shared/DetailAbout.svelte";
	import PlayOnMenu from "@components/shared/PlayOnMenu.svelte";
	import type { SeriesAction } from "@components/series/SeriesKebabMenu.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import { documentTitle } from "@lib/page-title.svelte";
	import HeroBackdrop from "@components/shared/HeroBackdrop.svelte";
	import { provideHeroHold } from "@lib/hero-hold.svelte";
	import type {
		Episode,
		MonitoringPreset,
		QualityProfile,
		Season,
		SeriesType,
		TVShow,
	} from "@lib/types";

	type Tab = "overview" | "episodes" | "history" | "cast";
	const TABS: { key: Tab; label: string }[] = [
		{ key: "overview", label: i18n.common_overview() },
		{ key: "episodes", label: i18n.series_episodes() },
		{ key: "history", label: i18n.common_history() },
		{ key: "cast", label: i18n.detail_cast() },
	];
	const TAB_KEYS = TABS.map((t) => t.key);

	let routeParams = $state<Record<string, string>>({});
	let navigate = $state<(path: string) => void>(() => {});
	onMount(() => {
		const u1 = params.subscribe((p) => (routeParams = p));
		const u2 = goto.subscribe((fn) => (navigate = fn));
		return () => {
			u1();
			u2();
		};
	});
	const seriesId = $derived(Number(routeParams.id));

	let tab = $state<Tab>("overview");
	let tabTrack = $state<HTMLElement | null>(null);
	// The episodes tab keeps a season other than the default in ?season=N, and
	// the phone accordion with every season collapsed as ?season=none, so Back
	// from another page shows the seasons as they were left. A search hit
	// for one episode lands here as ?season=N&episode=ID: the season is
	// selected and the episode's sheet opens; `episode` stays in the URL while
	// the sheet is open, so a reload reopens it, and goes with it.
	// Routify reuses this component instance across /series/[id] param changes,
	// so per-series UI state is cleared by hand when the path moves, before the
	// new show's query is read. The first path only records it.
	let shownPath: string | null = null;
	let historyKind = $state<HistoryKind>("all");

	syncRouteQuery(
		/^\/series\/\d+$/,
		(p, path) => {
			if (shownPath !== null && path !== shownPath) resetSeriesState();
			shownPath = path;
			tab = oneOf(param(p, "tab"), TAB_KEYS, "overview");
			historyKind = oneOf(param(p, "events"), HISTORY_KINDS, "all");
			const season = param(p, "season");
			seasonsClosed = season === "none";
			// Number("") is 0: an empty season would open the specials.
			const n = season ? Number(season) : Number.NaN;
			// Unset, the season is picked once the show's seasons load: the one
			// holding a linked episode, else the show's default.
			selectedSeason = Number.isInteger(n) && n >= 0 ? n : null;
			const ep = Number(param(p, "episode"));
			if (!ep) {
				// Back to an entry naming no episode closes the sheet a link opened.
				focusEpisodeId = null;
				return;
			}
			tab = "episodes";
			focusEpisodeId = ep;
		},
		() => {
			const p = new URLSearchParams();
			setParam(p, "tab", tab, "overview");
			if (tab === "episodes" && seasonsClosed && focusEpisodeId === null) {
				p.set("season", "none");
			} else if (
				selectedSeason !== null &&
				(focusEpisodeId !== null ||
					(tab === "episodes" && selectedSeason !== defaultSeason))
			) {
				p.set("season", String(selectedSeason));
			}
			if (focusEpisodeId !== null) p.set("episode", String(focusEpisodeId));
			if (tab === "history") setParam(p, "events", historyKind, "all");
			return p;
		},
	);

	const seriesQuery = createQuery<TVShow>(() => ({
		queryKey: ["series", seriesId],
		queryFn: () => api<TVShow>(`/series/${seriesId}`),
		enabled: Number.isFinite(seriesId) && seriesId > 0,
	}));

	let show = $derived(seriesQuery.data);
	$effect(() => documentTitle.claim(`/series/${seriesId}`, [show?.title]));
	provideHeroHold();
	let seasons = $derived<Season[]>(show?.seasons ?? []);
	// Specials are a season of the show but not of its run: every headline
	// number here counts the numbered seasons only, as the API's rollups do.
	let regularSeasons = $derived(seasons.filter((s) => s.number > 0));

	let selectedSeason = $state<number | null>(null);
	// Every season collapsed in the phone accordion. Kept apart from
	// selectedSeason, which the md+ two-pane always needs.
	let seasonsClosed = $state(false);
	function selectSeason(n: number) {
		selectedSeason = n;
		seasonsClosed = false;
	}
	// The latest non-special season, falling back to whatever the last entry
	// is (e.g. a specials-only show).
	let defaultSeason = $derived.by(() => {
		const pool = regularSeasons.length > 0 ? regularSeasons : seasons;
		return pool[pool.length - 1]?.number ?? null;
	});
	$effect(() => {
		if (seasons.length === 0) return;
		// Re-pick whenever the selection is not a season this show actually has
		// — covers both the initial default and a carry-over from the previously
		// viewed series, which would otherwise render an empty season strip.
		if (seasons.some((s) => s.number === selectedSeason)) return;
		// An episode link naming no season, or one the show does not have, opens
		// on the season holding the episode.
		const held =
			focusEpisodeId === null
				? undefined
				: seasons.find((s) => s.episodes?.some((e) => e.id === focusEpisodeId));
		if (held) {
			selectedSeason = held.number;
			return;
		}
		if (defaultSeason !== null) selectedSeason = defaultSeason;
	});
	let currentSeason = $derived(
		seasons.find((s) => s.number === selectedSeason) ?? null,
	);
	let currentEpisodes = $derived<Episode[]>(currentSeason?.episodes ?? []);

	// The API's season.missing counts only *monitored* fileless episodes — the
	// ones a search will chase — so it reads as "wanted" here. Episodes nobody
	// monitors are the missing ones, and only the client knows that split.
	let showMonitored = $derived(show?.monitored ?? true);
	let seasonMissing = $derived(missingEpisodes(currentEpisodes, showMonitored));
	let seasonTally = $derived(
		currentSeason
			? seasonTallies(currentSeason, showMonitored)
			: { wanted: 0, downloading: 0, importing: 0 },
	);
	let showMissing = $derived(
		regularSeasons.reduce(
			(n, s) => n + missingEpisodes(s.episodes ?? [], showMonitored),
			0,
		),
	);

	// The library list's split, read off the loaded tree: what is in flight is
	// named downloading or importing, across every season as the list counts
	// it, and wanted is what is left over the numbered seasons. The detail
	// response carries no in-flight counts, and its wanted_episodes counts an
	// in-flight episode as wanted until its file exists.
	let inFlight = $derived(sumTallies(seasons.map((s) => seasonTallies(s, showMonitored))));
	// Specials are searched too, though no show-level count takes them in.
	let anyWanted = $derived(
		sumTallies(seasons.map((s) => seasonTallies(s, showMonitored))).wanted > 0,
	);
	let wantedEpisodes = $derived(
		sumTallies(regularSeasons.map((s) => seasonTallies(s, showMonitored))).wanted,
	);
	// The pill sits on the poster, as on an artist's photo, and only while
	// something is in flight or wanted, with the precedence the library cards
	// use: in flight beats the gap it fills. An available show needs no badge,
	// the bar says it.
	let posterPill = $derived.by(() => {
		if (inFlight.downloading > 0)
			return {
				token: "downloading",
				label: countDownloading(inFlight.downloading),
				live: true,
			};
		if (inFlight.importing > 0)
			return {
				token: "importing",
				label: countImporting(inFlight.importing),
				live: true,
			};
		if (wantedEpisodes > 0)
			return { token: "wanted", label: countWanted(wantedEpisodes), live: false };
		return null;
	});
	// Named as First aired where it is labelled, and printed bare in the hero's
	// dotted meta line — the same date either way.
	let airedText = $derived(formatDate(show?.first_aired));
	let unairedTotal = $derived(
		regularSeasons.reduce((n, s) => n + (s.unaired ?? 0), 0),
	);
	// The hero bar is the season bar over the whole run: the numbered seasons'
	// episodes in one season-shaped bag, so it draws the same segments in the
	// same colours (available, downloading, importing, paused, wanted,
	// unaired) as every season below it, where it used to draw available
	// alone against the aired total.
	let runSeason = $derived<Season>({
		id: 0,
		number: 0,
		monitored: show?.monitored ?? true,
		available: regularSeasons.reduce((n, s) => n + (s.available ?? 0), 0),
		missing: regularSeasons.reduce((n, s) => n + (s.missing ?? 0), 0),
		unaired: unairedTotal,
		total: regularSeasons.reduce((n, s) => n + (s.total ?? 0), 0),
		episodes: regularSeasons.flatMap((s) => s.episodes ?? []),
	});

	// The dotted line under the title, the status first.
	let metaParts = $derived.by(() => {
		if (!show) return [] as string[];
		const p: string[] = [seriesStatusLabel(show.series_status)];
		if (show.network) p.push(show.network);
		if (show.creator) p.push(show.creator);
		// The date carries its own year, so the two never both appear.
		p.push(airedText || String(show.year));
		if (show.certification) p.push(show.certification);
		const n = regularSeasons.length;
		if (n > 0) p.push(seasonCount(n));
		if (show.total_episodes) p.push(NOUN_EPISODE.count(show.total_episodes));
		if (show.rating && show.rating > 0) p.push(`★ ${show.rating.toFixed(1)}`);
		if (show.runtime) p.push(`${show.runtime}m`);
		if (show.genres?.length) p.push(show.genres.join(" / "));
		return p;
	});

	// The backend applies a preset as a one-shot bulk toggle; it stores no
	// ongoing "monitoring mode", so these are actions, not a value.
	const presetOptions: { key: MonitoringPreset; label: string }[] = [
		{ key: "all", label: i18n.series_monitor_all() },
		{ key: "future", label: i18n.series_monitor_future() },
		{ key: "missing", label: i18n.series_monitor_missing() },
		{ key: "existing", label: i18n.series_monitor_existing() },
		{ key: "pilot", label: i18n.series_monitor_pilot() },
		{ key: "none", label: i18n.common_none() },
	];

	let deleteOpen = $state(false);
	let reidentifyOpen = $state(false);
	let renameOpen = $state(false);
	let qpOpen = $state(false);
	let typeOpen = $state(false);
	let manualOpen = $state(false);
	let manualEpisode = $state<Episode | null>(null);
	let packSearchOpen = $state(false);
	// Scope the pack-search modal opens on: "series" from the header actions, a
	// season number from the episodes tab's per-season button.
	let packSearchScope = $state("series");
	function openPackSearch(scope: string) {
		packSearchScope = scope;
		packSearchOpen = true;
	}
	// One delete flow drives episode / season / series scope: the target holds
	// a label for the confirm copy plus the episodes whose files get removed.
	let deleteFiles = $state<{ label: string; episodes: Episode[] } | null>(null);
	let removeFilesTorrent = $state(false);

	// Clears everything scoped to the show being navigated away from. The tab
	// is the new URL's, set by syncRouteQuery right after.
	let focusEpisodeId = $state<number | null>(null);
	// One sheet at the route rather than one per list: the phone accordion and
	// the md+ table are both mounted, so each opening its own would show two.
	let focused = $derived.by(() => {
		if (focusEpisodeId === null) return null;
		for (const s of seasons) {
			const ep = s.episodes?.find((e) => e.id === focusEpisodeId);
			if (ep) {
				const code =
					show?.type === "daily" ? `#${ep.number}` : `S${pad2(s.number)}E${pad2(ep.number)}`;
				return { ep, code };
			}
		}
		return null;
	});
	function closeFocus() {
		// Consumed: a reload or a season change should not reopen the sheet.
		focusEpisodeId = null;
	}

	function resetSeriesState() {
		selectedSeason = null;
		seasonsClosed = false;
		focusEpisodeId = null;
		deleteOpen = false;
		qpOpen = false;
		typeOpen = false;
		manualOpen = false;
		manualEpisode = null;
		packSearchOpen = false;
		deleteFiles = null;
		removeFilesTorrent = false;
	}

	function pad2(n: number): string {
		return String(n).padStart(2, "0");
	}
	function openManualSearch(ep: Episode) {
		manualEpisode = ep;
		manualOpen = true;
	}
	// The delete-files confirm highlights the status word inside one sentence.
	const [filesRevertOnePre, filesRevertOnePost] = around((status) =>
		i18n.series_files_delete_body_one({ status }),
	);
	const [filesRevertManyPre, filesRevertManyPost] = around((status) =>
		i18n.series_files_delete_body_other({ status }),
	);
	function openDeleteFiles(label: string, episodes: Episode[]) {
		if (episodes.length === 0) return;
		deleteFiles = { label, episodes };
		removeFilesTorrent = false;
	}
	function episodeCode(ep: Episode): string {
		return currentSeason
			? `S${pad2(currentSeason.number)}E${pad2(ep.number)}`
			: i18n.episode_number({ number: ep.number });
	}
	let manualScope = $derived.by(() => {
		if (!manualEpisode || currentSeason === null) return undefined;
		const code = `S${pad2(currentSeason.number)}E${pad2(manualEpisode.number)}`;
		const scope = manualEpisode.title
			? `${code} — ${manualEpisode.title}`
			: code;
		return show ? `${show.title} · ${scope}` : scope;
	});

	const monitor = createAction<boolean>(() => ({
		run: (next) => api<TVShow>(`/series/${seriesId}`, { method: "PATCH", body: { monitored: next } }),
		refresh: SERIES,
		failed: updateFailed,
		succeeded: (next) => monitorToast(next),
	}));

	const applyPreset = createAction<MonitoringPreset>(() => ({
		run: async (preset) => {
			// The show flag gates every search, so switch it on first. Two
			// requests: in one PATCH the monitor cascade would undo the preset.
			if (preset !== "none" && !(show?.monitored ?? true)) {
				await api<TVShow>(`/series/${seriesId}`, { method: "PATCH", body: { monitored: true } });
			}
			return api<TVShow>(`/series/${seriesId}`, { method: "PATCH", body: { preset } });
		},
		refresh: SERIES,
		failed: updateFailed,
		succeeded: (p) => i18n.monitor_set_to({ mode: (presetOptions.find((o) => o.key === p)?.label ?? p).toLowerCase() }),
	}));

	const saveProfile = createAction<string>(() => ({
		run: (profile) => api<TVShow>(`/series/${seriesId}`, { method: "PATCH", body: { quality_profile: profile } }),
		refresh: SERIES,
		failed: updateFailed,
		succeeded: () => i18n.quality_updated(),
		after: () => (qpOpen = false),
	}));

	const saveType = createAction<SeriesType>(() => ({
		run: (type) => api<TVShow>(`/series/${seriesId}`, { method: "PATCH", body: { type } }),
		refresh: SERIES,
		failed: updateFailed,
		succeeded: () => i18n.series_type_updated(),
		after: () => (typeOpen = false),
	}));

	const refresh = createAction(() => ({
		run: () => api<TVShow>(`/series/${seriesId}/refresh-metadata`, { method: "POST" }),
		refresh: SERIES,
		failed: refreshFailed,
		succeeded: () => i18n.series_refresh_requested(),
	}));

	// One pass over every season's wanted episodes, packs first where a whole
	// season is wanted, so a season has no automatic search of its own.
	const autoSearch = createAutoSearch();
	let searchKey = $derived(`series:${seriesId}`);
	let search = $derived(autoSearch.state(searchKey));
	const searchNow = () =>
		void autoSearch.run(searchKey, {
			path: `/series/${seriesId}/search`,
			owner: `series_id=${seriesId}`,
			// The show's own events: an episode's never says how a pass ended.
			match: (e) => e.type === "grabbed" || !!e.series,
			failed: i18n.search_no_indexer_answered,
			refresh: SERIES,
		});
	const openManual = () => openPackSearch("series");

	// A season's actions are icons until their row holds the counts and every
	// name in French: one width for the search alone, one with "Delete files".
	const SEASON_LABELS = {
		one: {
			button: "w-10 px-0 max-lg:w-11 @min-[480px]:w-auto @min-[480px]:px-4",
			text: "hidden @min-[480px]:inline",
		},
		two: {
			button: "w-10 px-0 max-lg:w-11 @min-[800px]:w-auto @min-[800px]:px-4",
			text: "hidden @min-[800px]:inline",
		},
	} as const;

	const del = createAction<boolean>(() => ({
		run: (withFiles) => api(`/series/${seriesId}?delete_files=${withFiles}`, { method: "DELETE" }),
		refresh: SERIES,
		failed: deleteFailed,
		succeeded: () => i18n.series_deleted(),
		after: () => navigate("/series"),
	}));

	const monitorSeason = createAction<Season>(() => ({
		run: (s) => api(`/series/${seriesId}/seasons/${s.number}`, { method: "PATCH", body: { monitored: !s.monitored } }),
		refresh: SERIES,
		failed: updateFailed,
		succeeded: (s) => (s.monitored ? i18n.monitor_season_unmonitored() : i18n.monitor_season_monitored()),
	}));

	// No toast: episodes are toggled in runs, and the bookmark says it.
	const monitorEpisode = createAction<Episode>(() => ({
		run: (ep) => api(`/series/${seriesId}/episodes/${ep.id}`, { method: "PATCH", body: { monitored: !ep.monitored } }),
		refresh: SERIES,
		failed: updateFailed,
	}));

	const delFiles = createAction<{ episodes: Episode[]; remove: boolean }>(() => ({
		// ponytail: sequential per-episode DELETEs (no bulk endpoint). Fine for a
		// season; add DELETE /series/{id}/files if a whole downloaded series is
		// too slow.
		run: async ({ episodes, remove }) => {
			for (const ep of episodes) {
				await api(`/series/${seriesId}/episodes/${ep.id}/file`, {
					method: "DELETE",
					body: { remove_torrent: remove },
				});
			}
		},
		refresh: SERIES,
		failed: deleteFailed,
		succeeded: ({ episodes }) => (episodes.length > 1 ? i18n.files_deleted() : i18n.file_deleted()),
		after: () => (deleteFiles = null),
	}));

	// A switch with a `never` default, not an if-chain: the menu owns the item
	// list, so a new SeriesAction that nothing here handles renders as a menu
	// entry that silently does nothing. This makes that a compile error.
	function onKebabPick(a: SeriesAction) {
		switch (a) {
			case "search":
				searchNow();
				break;
			case "quality":
				qpOpen = true;
				break;
			case "type":
				typeOpen = true;
				break;
			case "refresh":
				refresh.mutate();
				break;
			case "reidentify":
				reidentifyOpen = true;
				break;
			case "rename":
				renameOpen = true;
				break;
			case "delete":
				deleteOpen = true;
				break;
			default: {
				const unhandled: never = a;
				void unhandled;
			}
		}
	}

	let seasonFileEpisodes = $derived(
		currentEpisodes.filter((e) => (e.size ?? 0) > 0),
	);
	let seriesFileEpisodes = $derived(
		seasons.flatMap((s) => s.episodes ?? []).filter((e) => (e.size ?? 0) > 0),
	);
	// Not have_episodes: that rollup excludes specials by design, so a
	// specials-only show would report 0 and grey out the two actions whose input
	// set — seriesFileEpisodes, which spans every season — is non-empty.
	let hasFiles = $derived(seriesFileEpisodes.length > 0);
	const seasonTitle = (n: number | string) => i18n.series_season_n({ n });
	// Every season holding episodes, monitored or not: any of them can be searched.
	let searchSeasons = $derived(
		seasons
			.filter((s) => (s.episodes?.length ?? 0) > 0 || (s.total ?? 0) > 0)
			.map((s) => ({
				number: s.number,
				label: s.number === 0 ? i18n.series_specials() : seasonTitle(s.number),
			})),
	);
	// Files a pack search would replace, per scope: the whole show, or a season.
	let packFileCounts = $derived.by(() => {
		const counts: Record<string, number> = { series: seriesFileEpisodes.length };
		for (const s of seasons)
			counts[String(s.number)] = (s.episodes ?? []).filter((e) => (e.size ?? 0) > 0).length;
		return counts;
	});
	// Episodes a pack grabbed without replace_existing is for, per scope: the
	// server's wantedAiredEpisodes (still wanted, not dated in the future).
	// Above zero beside files on disk, the grab can fill only these.
	const fillable = (eps: Episode[]) =>
		eps.filter((e) => e.status === "wanted" && !(e.air_date && Date.parse(e.air_date) > Date.now()))
			.length;
	let packMissingCounts = $derived.by(() => {
		const counts: Record<string, number> = {
			series: fillable(seasons.flatMap((s) => s.episodes ?? [])),
		};
		for (const s of seasons) counts[String(s.number)] = fillable(s.episodes ?? []);
		return counts;
	});
	const qpQuery = createQuery<QualityProfile[]>(() => ({
		queryKey: ["quality-profiles"],
		queryFn: () => api<QualityProfile[]>("/quality-profiles"),
	}));
	let qpName = $derived(
		show?.quality_profile ||
			defaultProfileName(qpQuery.data, "series") ||
			i18n.quality_server_default(),
	);
</script>

{#if seriesQuery.isLoading}
	<section class="relative overflow-hidden bg-bg-deep">
		<div class="flex w-full items-stretch gap-10 px-4 py-16 md:px-8">
			<div
				class="aspect-[2/3] w-[200px] animate-pulse rounded-lg bg-bg-card/60 motion-reduce:animate-none"
			></div>
			<div class="flex flex-1 flex-col gap-3">
				<div
					class="h-8 w-2/3 animate-pulse rounded bg-bg-card/60 motion-reduce:animate-none"
				></div>
				<div
					class="h-5 w-1/3 animate-pulse rounded bg-bg-card/60 motion-reduce:animate-none"
				></div>
				<div
					class="mt-auto h-24 w-full animate-pulse rounded bg-bg-card/60 motion-reduce:animate-none"
				></div>
			</div>
		</div>
	</section>
{:else if seriesQuery.isError}
	<div
		class="mx-4 mt-4 rounded-lg border border-dashed border-status-failed/40 bg-status-failed/5 py-12 text-center md:mx-8"
	>
		<p class="text-sm font-semibold text-status-failed">{i18n.series_load_failed()}</p>
		<p class="mt-1 text-xs text-fg-subtle">
			{errorText(seriesQuery.error, i18n.common_unknown_error())}
		</p>
	</div>
{:else if show}
	<section class="hero relative" aria-labelledby="series-title">
		<HeroBackdrop src={tvPosterUrl(show.id)} />

		<div class="relative w-full px-4 pt-6 md:px-8">
			<a
				href={listHref("/series", SERIES_SEARCH)}
				class="touch-hit inline-flex items-center gap-1.5 rounded-full border border-border bg-black/40 px-3 py-1.5 text-[11.5px] font-medium text-fg-muted backdrop-blur-sm transition hover:bg-black/60 hover:text-fg"
			>
				<ArrowLeft size={13} aria-hidden="true" />
				{i18n.settings_series()}
			</a>
		</div>

		<div
			class="relative grid w-full items-end gap-5 px-4 pb-6 pt-4 md:grid-cols-[200px_1fr] md:gap-8 md:px-8 md:pb-14 md:pt-10 lg:grid-cols-[260px_1fr] lg:gap-10 lg:pb-16"
		>
			<div class="relative mx-auto w-60 md:mx-0 md:w-auto">
				<div
					class="relative aspect-[2/3] w-full overflow-hidden rounded-lg shadow-[0_24px_48px_rgb(0_0_0_/0.5)]"
				>
					<div class="absolute inset-0 bg-bg-card"></div>
					<div class="absolute inset-0 grid place-items-center text-fg-faint">
						<Tv class="h-10 w-10" aria-hidden="true" />
					</div>
					<Poster
						src={tvPosterUrl(show.id)}
						alt={i18n.common_poster_alt({ title: show.title })}
						loading="eager"
						class="relative h-full w-full object-cover"
					/>
				</div>
				{#if posterPill}
					<span class="absolute bottom-0 left-1/2 -translate-x-1/2 translate-y-1/2">
						<LabelPill
							token={posterPill.token}
							label={posterPill.label}
							live={posterPill.live}
							size="md"
						/>
					</span>
				{/if}
			</div>

			<div class="min-w-0 text-left">
				<h1
					id="series-title"
					class="text-[23px] font-bold leading-[1.05] tracking-tight text-fg md:text-4xl lg:text-5xl"
					title={show.title}
				>
					{show.title}
				</h1>

				<!-- Each part carries its dot in front, and the row is pulled left by
				     one dot inside a clip: the part that starts a line has its dot
				     clipped, so a wrap never leaves one hanging. The type chip opens
				     the row, pushed back in by that same width. -->
				<div class="mt-3 overflow-hidden font-mono text-xs text-fg-muted">
					<div class="-ml-5 flex flex-wrap items-center gap-y-2">
						{#if show.type !== "standard"}
							<span
								class={twMerge(
									"ml-5 rounded-full px-2 py-0.5 text-[10px] uppercase tracking-wide",
									show.type === "anime"
										? "bg-accent-soft text-accent-text"
										: "bg-status-grabbing/15 text-status-grabbing",
								)}
							>
								{show.type}
							</span>
						{/if}
						{#each metaParts as part, i (i)}
							<span
								class={twMerge(
									"relative pl-5 before:absolute before:left-0 before:w-5 before:text-center before:text-fg-faint before:content-['·']",
									i === 0 && "uppercase tracking-wide",
								)}>{part}</span
							>
						{/each}
					</div>
				</div>

				{#if show.overview}
					<ClampedText class="mt-4" text={show.overview} />
				{/if}

				<!-- The bar keeps the rollups' scope, what the library follows or
				     holds. The line also names the missing episodes, aired ones that
				     nobody monitors and nobody has, which the bar leaves out. -->
				<div class="mt-5 max-w-[680px]">
					<!-- Below lg the count has a line to itself and the states follow on
					     their own, so the break never moves with which states are present.
					     Each state carries its dot in front and the row is pulled left by
					     one dot inside a clip, as the line under the title does: whichever state
					     starts a line has its dot clipped. From lg it is one line. -->
					<div
						class="mb-1.5 flex flex-col gap-y-0.5 font-mono text-xs text-fg-muted lg:flex-row lg:flex-wrap lg:items-center lg:gap-x-1.5"
					>
						<span class="flex items-center gap-x-1.5">
							<span class="text-fg">{show.have_episodes ?? 0}</span>
							<span class="text-fg-faint">/</span>
							<span>{show.total_episodes ?? 0}</span>
							<span class="text-fg-subtle">{i18n.lc_episodes()}</span>
						</span>
						{#if wantedEpisodes || inFlight.downloading || inFlight.importing || showMissing || unairedTotal}
							<span class="max-lg:overflow-hidden"><span
								class="flex flex-wrap items-center gap-x-1.5 max-lg:-ml-[2ch]"
							>
								{#if wantedEpisodes > 0}
									<span class="whitespace-nowrap text-status-wanted"
										><span class="sep">·&nbsp;</span>{countWanted(wantedEpisodes)}</span
									>
								{/if}
								{#if inFlight.downloading > 0}
									<span class="whitespace-nowrap text-status-downloading"
										><span class="sep">·&nbsp;</span>{countDownloading(inFlight.downloading)}</span
									>
								{/if}
								{#if inFlight.importing > 0}
									<span class="whitespace-nowrap text-status-importing"
										><span class="sep">·&nbsp;</span>{countImporting(inFlight.importing)}</span
									>
								{/if}
								{#if showMissing > 0}
									<span class="whitespace-nowrap text-status-missing"
										><span class="sep">·&nbsp;</span>{countMissing(showMissing)}</span
									>
								{/if}
								{#if unairedTotal > 0}
									<span class="whitespace-nowrap text-fg-subtle"
										><span class="sep">·&nbsp;</span>{countUnaired(unairedTotal)}</span
									>
								{/if}
							</span></span>
						{/if}
					</div>
					<SeasonProgress
						season={runSeason}
						{showMonitored}
						label={(summary) => i18n.series_run_progress({ summary })}
					/>
				</div>

				{#if auth.canAddDirectly}
					<!-- Phone: what is monitored and the menu. The searches and Play on
					     are in the pinned bar. -->
					<div class="mt-4 flex items-center gap-2 md:hidden">
						<MonitorSplitButton
							monitored={show.monitored ?? false}
							onToggle={() => monitor.mutate(!(show.monitored ?? false))}
							pending={monitor.isPending || applyPreset.isPending}
							options={presetOptions}
							onPick={(v) => applyPreset.mutate(v)}
							menuLabel={i18n.series_monitor_choose()}
							backdrop
						/>
						<SeriesKebabMenu
							onPick={onKebabPick}
							disabledActions={hasFiles ? [] : ["rename"]}
						/>
					</div>

					<!-- From md, one line: Manual search is an icon below 720px of row, Play
					     on below 560px, and under 480px the gaps tighten. -->
					<div class="@container mt-5 hidden md:block">
						<fieldset
							class="flex min-w-0 items-center gap-1 @min-[480px]:gap-2.5"
							aria-label={i18n.series_actions()}
						>
							<MonitorSplitButton
								monitored={show.monitored ?? false}
								onToggle={() => monitor.mutate(!(show.monitored ?? false))}
								pending={monitor.isPending || applyPreset.isPending}
								options={presetOptions}
								onPick={(v) => applyPreset.mutate(v)}
								menuLabel={i18n.series_monitor_choose()}
								size="md"
								backdrop
							/>

							<PlayOnMenu
								path={`/series/${show.id}/play-on`}
								queryKey={["series", show.id, "play-on"]}
								disabled={!hasFiles}
								disabledTitle={i18n.series_available_after_import()}
							/>

							<SearchButtons
								size="row"
								labelFrom={720}
								onAuto={anyWanted ? searchNow : undefined}
								{search}
								count={wantedEpisodes}
								countLabel={wantedEpisodes > 0 ? countWanted(wantedEpisodes) : undefined}
								onManual={openManual}
							/>

							<SeriesKebabMenu
								onPick={onKebabPick}
								disabledActions={hasFiles ? [] : ["rename"]}
							/>
						</fieldset>
						<SearchOutcome {search} onRetry={searchNow} onManual={openManual} class="mt-3" />
					</div>
				{/if}
			</div>
		</div>
	</section>

	<ChangeBanners type="tv_show" id={show.id} class="px-4 pt-4 md:px-8" />

	<nav
		aria-label={i18n.series_sections()}
		class="sticky top-(--top-bar-height) z-10 border-b border-border bg-bg-deep/70 px-4 backdrop-blur-md saturate-150 md:px-8"
	>
		<div bind:this={tabTrack} class="tabs-track flex w-full gap-0.5">
			{#each TABS as t (t.key)}
				{const active = $derived(tab === t.key)}
				<button
					type="button"
					onclick={() => (tab = t.key)}
					aria-current={active ? "page" : undefined}
					class={twMerge(
						"relative -mb-px shrink-0 px-3 py-3.5 text-[13px] font-medium transition md:px-4",
						active ? "text-fg" : "text-fg-subtle hover:text-fg",
					)}
				>
					<span>{t.label}</span>
					{#if t.key === "episodes"}
						<span class="ml-1.5 font-mono text-[11px] text-fg-subtle">
							{show.have_episodes ?? 0}/{show.total_episodes ?? 0}
						</span>
					{/if}
					{#if active}
						<span
							aria-hidden="true"
							class="absolute inset-x-3 -bottom-px h-0.5 rounded-t-sm bg-accent"
						></span>
					{/if}
				</button>
			{/each}
		</div>
	</nav>

	<div
		{@attach fromAction(swipeTabs<Tab>, () => ({ keys: TABS.map((t) => t.key), current: tab, onChange: (k) => (tab = k), track: tabTrack }))}
		class={twMerge("min-h-[60dvh] w-full px-4 py-6 md:px-8", auth.canAddDirectly && "pb-24 md:pb-6")}
	>
		{#if tab === "overview"}
			<div
				class="grid grid-cols-1 gap-6 md:grid-cols-[1fr_260px] md:gap-7 lg:grid-cols-[1fr_320px] lg:gap-10"
			>
				<DetailAbout
					overview={show.overview}
					cast={show.cast ?? []}
					onViewAllCast={() => (tab = "cast")}
				/>

				<aside class="flex flex-col gap-4">
					<section
						class="rounded-lg border border-border bg-bg-elevated p-5"
						aria-labelledby="series-info-library"
					>
						<h4
							id="series-info-library"
							class="eyebrow text-[11px] text-fg-subtle"
						>
							{i18n.nav_library()}
						</h4>
						<dl
							class="mt-3 grid grid-cols-[auto_1fr] gap-x-6 gap-y-2 text-[12px]"
						>
							<dt class="text-fg-subtle">{i18n.quality_profile()}</dt>
							<dd class="text-right font-mono text-fg">{qpName}</dd>
							<dt class="text-fg-subtle">{i18n.common_status()}</dt>
							<dd class="text-right font-mono text-fg">
								{seriesStatusLabel(show.series_status)}
							</dd>
							<dt class="text-fg-subtle">{i18n.monitor_monitored()}</dt>
							<dd class="text-right font-mono text-fg">
								{show.monitored ? i18n.common_yes() : i18n.common_no()}
							</dd>
							<dt class="text-fg-subtle">{i18n.series_episodes()}</dt>
							<dd class="text-right font-mono text-fg">
								{show.have_episodes ?? 0}/{show.total_episodes ?? 0}
							</dd>
							{#if wantedEpisodes > 0}
								<dt class="text-fg-subtle">{i18n.status_wanted()}</dt>
								<dd class="text-right font-mono text-status-wanted">
									{wantedEpisodes}
								</dd>
							{/if}
							{#if inFlight.downloading > 0}
								<dt class="text-fg-subtle">{i18n.status_downloading()}</dt>
								<dd class="text-right font-mono text-status-downloading">
									{inFlight.downloading}
								</dd>
							{/if}
							{#if inFlight.importing > 0}
								<dt class="text-fg-subtle">{i18n.status_importing()}</dt>
								<dd class="text-right font-mono text-status-importing">
									{inFlight.importing}
								</dd>
							{/if}
							{#if showMissing > 0}
								<dt class="text-fg-subtle">{i18n.status_missing()}</dt>
								<dd class="text-right font-mono text-status-missing">
									{showMissing}
								</dd>
							{/if}
							{#if show.network}
								<dt class="text-fg-subtle">{i18n.builtin_network()}</dt>
								<dd class="text-right font-mono text-fg">{show.network}</dd>
							{/if}
							{#if airedText}
								<dt class="text-fg-subtle">{i18n.detail_first_aired()}</dt>
								<dd class="text-right font-mono text-fg">{airedText}</dd>
							{:else if show.year}
								<dt class="text-fg-subtle">{i18n.common_year()}</dt>
								<dd class="text-right font-mono text-fg">{show.year}</dd>
							{/if}
							{#if show.runtime}
								<dt class="text-fg-subtle">{i18n.detail_runtime()}</dt>
								<dd class="text-right font-mono text-fg">{show.runtime}m</dd>
							{/if}
							<dt class="text-fg-subtle">TVDB</dt>
							<dd class="text-right">
								<a
									href="https://www.thetvdb.com/dereferrer/series/{show.tvdb_id}"
									target="_blank"
									rel="noopener noreferrer"
									class="inline-flex items-center gap-1 font-mono text-accent-text transition hover:text-accent"
								>
									{show.tvdb_id}
									<ExternalLink size={11} aria-hidden="true" />
								</a>
							</dd>
							{#if show.imdb_id}
								<dt class="text-fg-subtle">IMDb</dt>
								<dd class="text-right">
									<a
										href="https://www.imdb.com/title/{show.imdb_id}/"
										target="_blank"
										rel="noopener noreferrer"
										class="inline-flex items-center gap-1 font-mono text-accent-text transition hover:text-accent"
									>
										{show.imdb_id}
										<ExternalLink size={11} aria-hidden="true" />
									</a>
								</dd>
							{/if}
						</dl>
					</section>
				</aside>
			</div>
		{:else if tab === "episodes"}
			{#if seasons.length === 0}
				<p class="py-12 text-center text-sm text-fg-subtle">
					{i18n.series_no_seasons()}
				</p>
			{:else}
				<!-- Phone: every season is a row with its own progress, one open at a
				     time — a five-season show would turn the strip into a second scroll
				     direction, and the table has no room for its columns here. -->
				<div class="md:hidden">
					<SeasonAccordion
						seriesId={show.id}
						{seasons}
						selected={selectedSeason ?? seasons[0]?.number ?? 0}
						bind:closed={seasonsClosed}
						onSelect={selectSeason}
						{showMonitored}
						seriesType={show.type}
						onMonitorSeason={(s) => monitorSeason.mutate(s)}
						onMonitorEpisode={(ep) => monitorEpisode.mutate(ep)}
						pendingSeason={monitorSeason.isPending ? monitorSeason.variables?.number : null}
						pendingEpisode={monitorEpisode.isPending ? monitorEpisode.variables?.id : null}
						onManualSearch={openManualSearch}
						onSearchSeason={(s) => openPackSearch(String(s.number))}
						onDeleteFile={(ep) => openDeleteFiles(episodeCode(ep), [ep])}
						onDeleteSeasonFiles={(s) =>
							openDeleteFiles(
								s.number === 0
									? i18n.series_specials()
									: seasonTitle(String(s.number).padStart(2, "0")),
								(s.episodes ?? []).filter((e) => (e.size ?? 0) > 0),
							)}
					/>
				</div>

				<!-- md and up: seasons down the left, episodes beside them, so choosing a
				     season never pushes the table off screen. -->
				<div class="hidden gap-6 md:grid md:grid-cols-[200px_1fr] lg:grid-cols-[250px_1fr]">
					<SeasonStrip
						vertical
						{seasons}
						selected={selectedSeason ?? seasons[0]?.number ?? 0}
						onSelect={selectSeason}
						{showMonitored}
					/>

					<div class="flex min-w-0 flex-col gap-4">

					{#if currentSeason}
						<!-- One line at every width: the counts wrap in the space the actions
						     leave, and an action says its name only where the row holds it
						     (SEASON_LABELS). -->
						<div class="@container">
						<div data-season-row class="flex items-center justify-between gap-3">
							<div class="flex min-w-0 items-center gap-3">
								{#if auth.canAddDirectly}
									<MonitorToggle
										monitored={currentSeason.monitored}
										onToggle={() => monitorSeason.mutate(currentSeason)}
										pending={monitorSeason.isPending}
										size="sm"
										startLabel={i18n.action_monitor_season()}
										stopLabel={i18n.action_stop_monitoring_season()}
									/>
								{/if}
								<div class="min-w-0">
									<h2 class="text-lg font-semibold text-fg">
										{currentSeason.number === 0
											? i18n.series_specials()
											: seasonTitle(currentSeason.number)}
										{#if currentSeason.name && currentSeason.number !== 0}
											<span class="text-fg-subtle">· {currentSeason.name}</span>
										{/if}
									</h2>
									<!-- The hero's split: counts first, the states on their own
									     line while the row is narrow (a state starting a line loses
									     its dot the same way), one line from 600px of row. -->
									<div
										class="mt-0.5 flex flex-col gap-y-0.5 font-mono text-xs text-fg-muted @min-[600px]:flex-row @min-[600px]:flex-wrap @min-[600px]:gap-x-1.5"
									>
										<span class="whitespace-nowrap">
											{NOUN_EPISODE.count(currentSeason.total ?? 0)}
											<span class="text-fg-faint">·</span>
											{countAvailable(currentSeason.available ?? 0)}
										</span>
										{#if seasonTally.wanted || seasonTally.downloading || seasonTally.importing || seasonMissing || currentSeason.unaired}
											<span class="@max-[600px]:overflow-hidden"><span
												class="flex flex-wrap gap-x-1.5 @max-[600px]:-ml-[2ch]"
											>
												{#if seasonTally.wanted > 0}
													<span class="whitespace-nowrap"
														><span class="sep text-fg-faint">·&nbsp;</span><span
															class="text-status-wanted">{countWanted(seasonTally.wanted)}</span
														></span
													>
												{/if}
												{#if seasonTally.downloading > 0}
													<span class="whitespace-nowrap"
														><span class="sep text-fg-faint">·&nbsp;</span><DownloadLink
															status="downloading"
															match={(q) =>
																q.episode?.series_id === show.id &&
																(q.episode.scope === "series" || q.episode.season === currentSeason.number)}
															><span class="text-status-downloading"
																>{countDownloading(seasonTally.downloading)}</span
															></DownloadLink
														></span
													>
												{/if}
												{#if seasonTally.importing > 0}
													<span class="whitespace-nowrap"
														><span class="sep text-fg-faint">·&nbsp;</span><span
															class="text-status-importing"
															>{countImporting(seasonTally.importing)}</span
														></span
													>
												{/if}
												{#if seasonMissing > 0}
													<span class="whitespace-nowrap"
														><span class="sep text-fg-faint">·&nbsp;</span><span
															class="text-status-missing">{countMissing(seasonMissing)}</span
														></span
													>
												{/if}
												{#if (currentSeason.unaired ?? 0) > 0}
													<span class="whitespace-nowrap text-fg-subtle"
														><span class="sep">·&nbsp;</span>{countUnaired(currentSeason.unaired ?? 0)}</span
													>
												{/if}
											</span></span>
										{/if}
									</div>
								</div>
							</div>
							{#if auth.canAddDirectly}
								{const label = $derived(seasonFileEpisodes.length > 0 ? SEASON_LABELS.two : SEASON_LABELS.one)}
								<div class="flex shrink-0 items-center gap-2">
									<Button
										variant="secondary"
										type="button"
										class={label.button}
										aria-label={i18n.action_manual_search_ellipsis()}
										title={i18n.action_manual_search_ellipsis()}
										onclick={() =>
											currentSeason && openPackSearch(String(currentSeason.number))}
									>
										<Search size={15} aria-hidden="true" />
										<span class={label.text}>{i18n.action_manual_search_ellipsis()}</span>
									</Button>
									{#if seasonFileEpisodes.length > 0}
										<Button
											variant="secondary"
											class={`${label.button} hover:border-status-failed/40 hover:bg-status-failed/10 hover:text-status-failed`}
											type="button"
											aria-label={i18n.action_delete_files()}
											title={i18n.action_delete_files()}
											onclick={() =>
												currentSeason &&
												openDeleteFiles(
													currentSeason.number === 0
														? i18n.series_specials()
														: seasonTitle(currentSeason.number),
													seasonFileEpisodes,
												)}
										>
											<Trash2 size={15} aria-hidden="true" />
											<span class={label.text}>{i18n.action_delete_files()}</span>
										</Button>
									{/if}
								</div>
							{/if}
						</div>
						</div>

						<EpisodeTable
							seriesId={show.id}
							episodes={currentEpisodes}
							seasonNumber={currentSeason.number}
							seriesType={show.type}
							seasonMonitored={currentSeason.monitored}
							onMonitorEpisode={(ep) => monitorEpisode.mutate(ep)}
							pendingEpisode={monitorEpisode.isPending ? monitorEpisode.variables?.id : null}
							onManualSearch={openManualSearch}
							onDeleteFile={(ep) => openDeleteFiles(episodeCode(ep), [ep])}
						/>
					{/if}
					</div>
				</div>
			{/if}
		{:else if tab === "history"}
			<DetailHistory seriesId={show.id} bind:kind={historyKind} />
		{:else if tab === "cast"}
			<DetailCast cast={show.cast ?? []} />
			{#if show.crew?.length}
				<h3 class="mb-3 mt-8 eyebrow text-[11px] text-fg-subtle">{i18n.cast_crew()}</h3>
				<DetailCast cast={show.crew} />
			{/if}
		{/if}
	</div>

	{#if auth.canAddDirectly}
		<!-- Phone: the searches and Play on, as on the movie page. -->
		<PhoneActionBar label={i18n.series_actions()}>
			{#snippet above()}
				<SearchOutcome {search} onRetry={searchNow} onManual={openManual} onDismiss={() => autoSearch.dismiss(searchKey)} />
			{/snippet}
			{#if anyWanted || search.phase === "running"}
				<SearchButtons
					bar
					onAuto={searchNow}
					{search}
					count={wantedEpisodes}
					countLabel={wantedEpisodes > 0 ? countWanted(wantedEpisodes) : undefined}
					onManual={openManual}
				/>
				<PlayOnMenu
					compact
					path={`/series/${show.id}/play-on`}
					queryKey={["series", show.id, "play-on"]}
					disabled={!hasFiles}
					disabledTitle={i18n.series_available_after_import()}
				/>
			{:else}
				<PlayOnMenu
					primary
					path={`/series/${show.id}/play-on`}
					queryKey={["series", show.id, "play-on"]}
					disabled={!hasFiles}
					disabledTitle={i18n.series_available_after_import()}
				/>
				<SearchButtons bar beside onManual={openManual} />
			{/if}
		</PhoneActionBar>
	{/if}

	<ReidentifyDialog
		open={reidentifyOpen}
		kind="series"
		id={show.id}
		currentTitle={show.title}
		onClose={() => (reidentifyOpen = false)}
	/>

	<SeriesRenamePreviewModal
		open={renameOpen}
		seriesId={show.id}
		onClose={() => (renameOpen = false)}
	/>

	<QualityProfileModal
		open={qpOpen}
		current={show.quality_profile}
		profiles={qpQuery.data ?? []}
		saving={saveProfile.isPending}
		onClose={() => (qpOpen = false)}
		onSave={(p) => saveProfile.mutate(p)}
	/>

	<SeriesTypeModal
		open={typeOpen}
		current={show.type}
		saving={saveType.isPending}
		onClose={() => (typeOpen = false)}
		onSave={(t) => saveType.mutate(t)}
	/>

	<DeleteTitleDialog
		open={deleteOpen}
		title={i18n.series_remove_title({ title: show.title })}
		body={i18n.series_remove_body()}
		filesLabel={i18n.series_delete_files_label()}
		filesNote={i18n.common_cannot_undo()}
		canDeleteFiles={hasFiles}
		pending={del.isPending}
		onClose={() => (deleteOpen = false)}
		onConfirm={(withFiles) => del.mutate(withFiles)}
	/>
	<EpisodeDetailModal
		seriesId={show.id}
		episode={focused?.ep ?? null}
		code={focused?.code ?? ""}
		onClose={closeFocus}
		onManualSearch={openManualSearch}
		onDeleteFile={(ep) => openDeleteFiles(episodeCode(ep), [ep])}
		{showMonitored}
	/>
	<SeriesManualSearchModal
		open={manualOpen}
		seriesId={show.id}
		episodeId={manualEpisode?.id ?? 0}
		scopeLabel={manualScope}
		existing={manualEpisode ? existingFromEpisode(manualEpisode) : null}
		onClose={() => (manualOpen = false)}
	/>
	<SeriesReleaseSearchModal
		open={packSearchOpen}
		seriesId={show.id}
		seasons={searchSeasons}
		initialScope={packSearchScope}
		fileCounts={packFileCounts}
		missingCounts={packMissingCounts}
		scopeLabel={show.year ? `${show.title} (${show.year})` : show.title}
		onClose={() => (packSearchOpen = false)}
	/>
	<Dialog
		open={deleteFiles !== null}
		title={deleteFiles && deleteFiles.episodes.length > 1
			? i18n.series_delete_all_files({
					count: deleteFiles.episodes.length,
					label: deleteFiles.label,
				})
			: i18n.series_delete_episode_confirm()}
		onClose={() => (deleteFiles = null)}
		actions={[
			{ label: i18n.common_cancel(), variant: "ghost", autofocus: true },
			{
				label:
					deleteFiles && deleteFiles.episodes.length > 1
						? i18n.action_delete_files()
						: i18n.action_delete_file(),
				variant: "danger",
				dismiss: false,
				pending: delFiles.isPending,
				onClick: () =>
					deleteFiles &&
					delFiles.mutate({
						episodes: deleteFiles.episodes,
						remove: removeFilesTorrent,
					}),
			},
		]}
	>
		<p class="text-sm leading-relaxed text-fg-muted">
			{#if deleteFiles && deleteFiles.episodes.length > 1}
				{filesRevertManyPre}<span class="font-medium text-fg">{i18n.lc_wanted()}</span
				>{filesRevertManyPost}
			{:else}
				{filesRevertOnePre}<span class="font-medium text-fg">{i18n.lc_wanted()}</span
				>{filesRevertOnePost}
			{/if}
		</p>
		<Checkbox
			checked={removeFilesTorrent}
			onChange={(v) => (removeFilesTorrent = v)}
			class="mt-4 text-sm text-fg"
		>
			{deleteFiles && deleteFiles.episodes.length > 1
				? i18n.series_remove_torrents()
				: i18n.file_also_remove_torrent()}
		</Checkbox>
	</Dialog>
{/if}

<style>
	.tabs-track {
		overflow-x: auto;
		overflow-y: hidden;
		scrollbar-width: none;
	}
	.tabs-track::-webkit-scrollbar {
		display: none;
	}
</style>
