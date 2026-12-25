// What the touch layouts of Queue & History and Torrents share: how the ring
// reads a status, the third line each view puts under a title, and the sort the
// torrent table's column headers own from md.
//
// The ring answers two questions at once — how far along, and in what state.
// Some states make a percentage a lie: importing sits at 100% but isn't done, a
// magnet has no size to be a fraction of, and a failed grab never had progress.
// Those get a glyph instead of the number, and an arc that either spins or
// completes.

import type { StatusKind } from "@components/shared/StatusPill.svelte";
import { formatBytes, formatEta, formatRatio, formatSpeed } from "./format";
import { formatRelative } from "./dates";
import { fold } from "./text";
import { volumeLabel } from "./music-books";
import { NOUN_ALBUM } from "./nouns";
import type { HistoryEntry, HoldReason, QueueEntry, Torrent } from "./types";
import { m as i18n } from "./paraglide/messages.js";

const episodeTokenRe = /S\d{1,2}E\d{1,2}/i;
const pad2 = (n: number) => String(n).padStart(2, "0");
const joinDot = (parts: (string | undefined | null)[]) =>
	parts.filter((p): p is string => Boolean(p?.trim())).join(" · ");
const pct = (v: number | undefined | null) =>
	`${Math.round(Math.min(1, Math.max(0, v ?? 0)) * 100)}%`;

// An episode record carries no movie. Its scope says what to name: the
// episode, the season, or the whole series, whose pack is filed under one
// episode like any other. A record without a scope is read from its release
// name: an SxxExx token is an episode, anything else the season.
export function entryHeading(item: QueueEntry | HistoryEntry): string {
	// A single-track upload names its track; entryRelease puts the album under it.
	if (item.album) return joinDot([item.album.artist_name, item.track?.title ?? item.album.title]);
	if (item.artist) {
		const { name, album_count } = item.artist;
		return joinDot([name, i18n.music_discography(), album_count ? NOUN_ALBUM.count(album_count) : ""]);
	}
	if (item.book) {
		// A volume's own title is often just "Tome 3"; the series and its number
		// are what identify it.
		const { series, author, title } = item.book;
		if (series) return joinDot([series.title, volumeLabel(series.number)]);
		return joinDot([author, title]);
	}
	const ep = item.episode;
	// A movie record names its movie. Anything else the API does not describe
	// still has its release name, which beats a blank heading.
	if (!ep) return item.movie.title || item.title;
	const scope = ep.scope ?? (episodeTokenRe.test(item.title) ? "episode" : "season");
	if (scope === "series") return `${ep.show_title} · ${i18n.series_whole_series()}`;
	if (scope === "episode") {
		return `${ep.show_title} · S${pad2(ep.season)}E${pad2(ep.episode)}`;
	}
	const season = ep.season === 0 ? i18n.series_specials() : i18n.season_number({ number: pad2(ep.season) });
	return `${ep.show_title} · ${season}`;
}

// The line under the heading: the release name. An upload has none — its title
// is the folder it came from, or a placeholder — so a track upload names its
// album there instead, the heading carrying the track, and a discography upload
// the albums it filled.
export function entryRelease(item: QueueEntry | HistoryEntry): string {
	if (item.track && item.album) return item.album.title;
	if (item.uploaded && item.artist?.album_titles?.length) return item.artist.album_titles.join(", ");
	return item.title;
}

// The page of the title a download is for, with the events feed's targets
// (eventSubject): an album opens on its artist with the release selected, an
// episode or season on its show. Undefined when the record names nothing.
export function entryHref(item: QueueEntry | HistoryEntry): string | undefined {
	return mediaHref(item);
}

export function mediaHref(m: {
	movie?: { id: number };
	episode?: { series_id?: number };
	album?: { id: number; artist_id: number };
	artist?: { id: number };
	book?: { id: number };
}): string | undefined {
	if (m.album) return m.album.artist_id ? `/music/${m.album.artist_id}?release=${m.album.id}` : undefined;
	if (m.artist) return `/music/${m.artist.id}`;
	if (m.book) return `/books/${m.book.id}`;
	if (m.episode) return m.episode.series_id ? `/series/${m.episode.series_id}` : undefined;
	// Every other record carries an empty placeholder movie (id 0).
	if (m.movie?.id) return `/movies/${m.movie.id}`;
	return undefined;
}

// The page of the title a tracked torrent is for.
export function torrentHref(t: Torrent): string | undefined {
	const m = t.media;
	if (!m) return undefined;
	switch (m.kind) {
		case "movie":
			return mediaHref({ movie: m });
		case "series":
			return mediaHref({ episode: { series_id: m.id } });
		case "album":
			return mediaHref({ album: { id: m.id, artist_id: m.artist_id ?? 0 } });
		case "artist":
			return mediaHref({ artist: m });
		case "book":
			return mediaHref({ book: m });
	}
}

// Only a finished download that names a release and a title can be blocked.
export function canBlockRelease(
	view: "queue" | "history",
	item: QueueEntry | HistoryEntry,
): boolean {
	return (
		view === "history" &&
		!(item as HistoryEntry).blocked_at &&
		!item.uploaded &&
		entryHref(item) !== undefined
	);
}

// Why a release was given up for receiving nothing, in the page's language: the
// record's own reason is the server's English.
export const stalledReason = (item: HistoryEntry): string =>
	i18n.activity_no_data_for({ time: formatIdle(item.idle_seconds ?? 0) });

export const failureText = (item: QueueEntry | HistoryEntry): string =>
	"blocked_reason" in item && item.blocked_reason === "stalled"
		? stalledReason(item)
		: (item.failure_reason ?? "");

export function blockedReason(item: HistoryEntry): string {
	switch (item.blocked_reason) {
		case "held":
			return i18n.blocked_reason_held();
		case "unusable":
			return i18n.blocked_reason_unusable();
		case "stalled":
			return stalledReason(item);
		default:
			return i18n.blocked_reason_by_hand();
	}
}

export type RingGlyph =
	| "check"
	| "cross"
	| "pause"
	| "up"
	| "down"
	| "dots"
	| "alert"
	| null;
export type RingReading = {
	// arc: the sweep is the progress. spin: indeterminate, rotates. full: a
	// complete circle the item may or may not have earned (failure included).
	mode: "arc" | "spin" | "full";
	glyph: RingGlyph;
};

export function ringReading(status: StatusKind): RingReading {
	switch (status) {
		case "grabbing":
		case "importing":
			return { mode: "spin", glyph: "down" };
		case "fetching":
		case "restoring":
			return { mode: "spin", glyph: "dots" };
		case "paused":
			return { mode: "arc", glyph: "pause" };
		case "failed":
			return { mode: "full", glyph: "cross" };
		case "held":
			// The arc is complete because the download is. The glyph says it went
			// nowhere: the file is on disk and nothing has been imported.
			return { mode: "full", glyph: "alert" };
		case "available":
		case "completed":
			return { mode: "full", glyph: "check" };
		case "seeding":
			return { mode: "full", glyph: "up" };
		default:
			// downloading, stalled — the number is true, so it stays.
			return { mode: "arc", glyph: null };
	}
}

export type MetaLine = { text: string; color?: string };

// Which checks a held download failed, deduplicated across its files. A season
// pack holds whole and itemises per file, so the same check usually appears
// several times and the row has room for the list once.
export function holdChecks(item: QueueEntry): string[] {
	const seen = new Set<string>();
	for (const r of item.hold_reasons ?? []) seen.add(r.check);
	return [...seen];
}

// The row's own words for a hold. Not the findings themselves — those need the
// expected value beside them to mean anything, and that is the dialog's job.
export function holdSummary(item: QueueEntry): string {
	const checks = holdChecks(item);
	if (checks.length === 0) return i18n.hold_failed_verification();
	return checks.join(", ");
}

// How many files are implicated, for the dialog's title.
export function holdFileCount(reasons: HoldReason[] | undefined): number {
	const files = new Set<string>();
	for (const r of reasons ?? []) if (r.file) files.add(r.file);
	return files.size;
}

// How long something has been still, in as few units as say it: "12 min",
// "2 h 05", "11 h". The spaces do not break, or a number ends a line without
// its unit.
export function formatIdle(seconds: number): string {
	const min = Math.max(1, Math.floor(seconds / 60));
	const h = Math.floor(min / 60);
	const say = () => {
		if (h === 0) return `${min} min`;
		if (h >= 6 || min % 60 === 0) return `${h} h`;
		return `${h} h ${String(min % 60).padStart(2, "0")}`;
	};
	return say().replaceAll(" ", "\u00a0");
}

// The builtin engine calls a torrent stalled the moment it has no peer, so the
// time is left out until there is a minute of it.
export function stalledLabel(item: QueueEntry): string {
	return (item.idle_seconds ?? 0) >= 60
		? i18n.queue_stalled_for({ time: formatIdle(item.idle_seconds ?? 0) })
		: i18n.lc_stalled();
}

export function queueMeta(item: QueueEntry): MetaLine {
	if (item.status === "error") {
		return {
			text: item.failure_reason || i18n.queue_download_failed(),
			color: "var(--status-failed)",
		};
	}
	if (item.status === "held") {
		return {
			text: joinDot([i18n.status_held().toLowerCase(), holdSummary(item)]),
			color: "var(--status-held)",
		};
	}
	if (item.status === "importing") {
		return {
			text: joinDot([i18n.lc_importing(), item.uploaded ? i18n.activity_upload() : item.download_client]),
			color: "var(--status-grabbing)",
		};
	}
	// Applied: the client is only pulling the selected bytes, so that — not
	// the release's full size — is the total the downloaded estimate is of.
	const total = item.selection_state === "applied" ? (item.selected_bytes ?? item.size) : item.size;
	if (item.status === "paused") {
		const held = formatBytes(total * (item.progress ?? 0), "");
		return {
			text: joinDot([
				i18n.queue_paused_at({ pct: pct(item.progress) }),
				held ? i18n.queue_of_total({ done: held, total: formatBytes(total) }) : "",
			]),
		};
	}
	// The bytes go in even with a speed beside them: a queue of grabs sitting at
	// 0% with nothing moving otherwise read as the client's name and nothing else.
	const eta = formatEta(item.eta);
	return {
		color: item.status === "stalled" ? "var(--status-stalled)" : undefined,
		text: joinDot([
			item.status === "stalled" ? stalledLabel(item) : formatSpeed(item.download_speed),
			eta ? i18n.queue_time_left({ eta }) : "",
			total > 0
				? i18n.queue_of_total({
						done: formatBytes(total * (item.progress ?? 0), "0 B"),
						total: formatBytes(total),
					})
				: "",
			item.selection_state === "unsupported"
				? i18n.queue_selection_unsupported()
				: item.uploaded
					? i18n.activity_upload()
					: item.download_client,
		]),
	};
}

function stalledOutcome(item: HistoryEntry): string {
	if (item.blocked_reason !== "stalled") return "";
	const time = formatIdle(item.idle_seconds ?? 0);
	return item.replaced_by
		? i18n.activity_no_data_replaced({ time })
		: i18n.activity_no_data_refused({ time });
}

// What will become of a stalled download on its own; empty when nothing is
// planned for it.
export function nextStep(item: QueueEntry, now = Date.now()): string {
	const left = item.next_step_at ? (Date.parse(item.next_step_at) - now) / 1000 : 0;
	// The job runs every minute, so the last one is not worth counting down.
	const soon = left < 60;
	const time = formatIdle(left);
	switch (item.next_step) {
		case "replace":
			return soon ? i18n.queue_next_replace_soon() : i18n.queue_next_replace({ time });
		case "refuse":
			return soon ? i18n.queue_next_refuse_soon() : i18n.queue_next_refuse({ time });
		case "search_again":
			return soon ? i18n.queue_next_search_soon() : i18n.queue_next_search({ time });
		case "stays":
			return i18n.queue_next_stays();
		case "unmarked":
			return i18n.queue_next_unmarked();
		case "old_client":
			return i18n.queue_next_old_client();
		case "other_download":
			return i18n.queue_next_other();
		case "client_hold":
			return i18n.queue_next_hold({ release: item.next_step_release ?? "" });
		case "limit":
			return i18n.queue_next_limit({ count: 3 });
		default:
			return "";
	}
}

export const canReplace = (view: "queue" | "history", item: QueueEntry | HistoryEntry) =>
	view === "queue" && item.status === "stalled" && !!(item as QueueEntry).can_replace;

export function historyMeta(item: HistoryEntry): MetaLine {
	const when = formatRelative(item.updated_at);
	if (item.status === "failed") {
		return {
			text: joinDot([when, stalledOutcome(item) || item.failure_reason || i18n.lc_failed(), item.uploaded ? i18n.activity_upload() : item.indexer]),
			color: "var(--status-failed)",
		};
	}
	return {
		text: joinDot([when, formatBytes(item.size, ""), item.uploaded ? i18n.activity_upload() : item.indexer]),
	};
}

const peers = (count: number) =>
	(count === 1 ? i18n.torrent_peers_count_one : i18n.torrent_peers_count_other)({
		count: count.toLocaleString(),
	});

export function torrentMeta(t: Torrent): MetaLine {
	const swarm = t.peer_count > 0 ? peers(t.peer_count) : "";
	if (t.status === "fetching") {
		return {
			text: joinDot([i18n.torrent_meta_waiting_metadata(), swarm || peers(0)]),
			color: "var(--fg-subtle)",
		};
	}
	if (t.status === "stalled") {
		return {
			text: joinDot([i18n.lc_stalled(), swarm || i18n.torrent_meta_no_peers()]),
			color: "var(--status-stalled)",
		};
	}
	if (t.status === "restoring") {
		return { text: i18n.lc_restoring(), color: "var(--status-restoring)" };
	}
	if (t.status === "checking") {
		return {
			text: joinDot([i18n.lc_checking(), pct(t.progress)]),
			color: "var(--status-checking)",
		};
	}
	if (t.status === "paused") {
		return { text: joinDot([i18n.queue_paused_at({ pct: pct(t.progress) }), formatBytes(t.size, "")]) };
	}
	if (t.status === "seeding") {
		const up = formatSpeed(t.upload_speed);
		return { text: joinDot([up ? `↑ ${up}` : "", formatRatio(t.ratio), swarm]) };
	}
	if (t.status === "completed") {
		return {
			text: joinDot([
				t.seeding_stopped ? i18n.torrent_meta_seeding_stopped() : i18n.common_complete(),
				formatRatio(t.ratio),
				formatBytes(t.size, ""),
			]),
		};
	}
	const down = formatSpeed(t.download_speed);
	const up = formatSpeed(t.upload_speed);
	return {
		text: joinDot([
			down ? `↓ ${down}` : "",
			up ? `↑ ${up}` : "",
			formatRatio(t.ratio),
			t.seeds || t.peer_count ? `${t.seeds}/${t.peer_count}` : "",
		]),
	};
}

// ── Torrent sort ──────────────────────────────────────────────────────────
// One sort for both surfaces: the table's headers set it from md up, the filter
// sheet's chips set it below lg, and the route owns the state so the list and
// the table can never disagree.

export type TorrentSortKey =
	| "status"
	| "name"
	| "progress"
	| "size"
	| "download_speed"
	| "upload_speed"
	| "ratio"
	| "seeds"
	| "added_at";
export type SortOrder = "asc" | "desc";

// Default order: what needs attention first. Live transfers on top, then the
// stuck ones, then anything merely seeding or done.
export const TORRENT_STATUS_RANK: Record<string, number> = {
	downloading: 0,
	checking: 1,
	stalled: 2,
	paused: 3,
	seeding: 4,
	completed: 5,
};

// Every key ends on the hash, so no two distinct torrents ever compare equal.
// Without it the sort is stable over an order that isn't: the list refetches
// every two seconds and the engine returns its torrents from a map, so any two
// rows that tie — every completed one, sharing a status and a progress of 1 —
// swapped places on each poll.
export function compareTorrents(
	a: Torrent,
	b: Torrent,
	sort: TorrentSortKey,
): number {
	if (sort === "status") {
		const d = (TORRENT_STATUS_RANK[a.status] ?? 9) - (TORRENT_STATUS_RANK[b.status] ?? 9);
		if (d !== 0) return d;
		const p = (b.progress ?? 0) - (a.progress ?? 0);
		return p !== 0 ? p : a.hash.localeCompare(b.hash);
	}
	if (sort === "name") {
		const d = a.name.localeCompare(b.name);
		return d !== 0 ? d : a.hash.localeCompare(b.hash);
	}
	if (sort === "added_at") {
		const d = (Date.parse(a.added_at) || 0) - (Date.parse(b.added_at) || 0);
		return d !== 0 ? d : a.hash.localeCompare(b.hash);
	}
	const d = ((a[sort] as number) ?? 0) - ((b[sort] as number) ?? 0);
	return d !== 0 ? d : a.hash.localeCompare(b.hash);
}

// The release a tracked torrent was grabbed as, when it says something the
// torrent's own name does not. The name is the uploader's — a RuTracker Omens
// LP is "Lamb Of God" — while Activity shows the release title for the same
// download, so without it the two pages had no word in common.
export function torrentRelease(t: Torrent): string | undefined {
	const r = t.release_title;
	return r && fold(r) !== fold(t.name) ? r : undefined;
}

// Whether a torrent answers a search: its name, the release it was grabbed
// as, or its infohash. q is already folded.
export function torrentMatches(t: Torrent, q: string): boolean {
	return (
		fold(t.name).includes(q) ||
		fold(t.release_title ?? "").includes(q) ||
		fold(t.hash).includes(q)
	);
}

export function sortTorrents(
	rows: Torrent[],
	sort: TorrentSortKey,
	order: SortOrder,
): Torrent[] {
	const out = [...rows].sort((a, b) => compareTorrents(a, b, sort));
	return order === "desc" ? out.reverse() : out;
}

// The sheet's chips, each pinning both key and the order that reads best for
// it — there are no column headers below md, and so no second tap to flip
// direction.
export const TORRENT_SORT_CHIPS: {
	key: string;
	label: string;
	sort: TorrentSortKey;
	order: SortOrder;
}[] = [
	{ key: "attention", label: i18n.sort_attention_first(), sort: "status", order: "asc" },
	{ key: "name", label: i18n.sort_name_az(), sort: "name", order: "asc" },
	{ key: "size", label: i18n.sort_largest(), sort: "size", order: "desc" },
	{ key: "speed", label: i18n.sort_fastest(), sort: "download_speed", order: "desc" },
	{ key: "ratio", label: i18n.sort_best_ratio(), sort: "ratio", order: "desc" },
	{ key: "added", label: i18n.library_sort_recent(), sort: "added_at", order: "desc" },
];

export function torrentSortChipKey(
	sort: TorrentSortKey,
	order: SortOrder,
): string | null {
	return (
		TORRENT_SORT_CHIPS.find((c) => c.sort === sort && c.order === order)?.key ??
		null
	);
}
