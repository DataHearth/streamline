// The dashboard's two summaries across the four media: what arrived (the
// shelf) and what each library holds (the ledger). Both speak the same four
// nouns, so the units, the routes and the kind colours are stated here once.

import { additionLabel } from "./additions";
import { formatBytes } from "./format";
import { albumPosterUrl, bookPosterUrl, moviePosterUrl, tvPosterUrl } from "./posters";
import { kindLabel, releaseTypeLabel, volumeLabel } from "./music-books";
import type { DiskUsage, LibraryArrival, LibraryFigures, LibrarySummary, SystemInfo } from "./types";
import { m as i18n } from "./paraglide/messages.js";

type Counted = (inputs: { count: string }) => string;
const n = (v: number) => v.toLocaleString();
const plural = (count: number, one: Counted, other: Counted) =>
	(count === 1 ? one : other)({ count: n(count) });
const word = (count: number, one: () => string, other: () => string) =>
	(count === 1 ? one : other)();

// The calendar's kind colours (--kind-*). A show's arrivals are its episodes.
export type KindToken = "movie" | "episode" | "album" | "book";
export const kindToken = (a: Pick<LibraryArrival, "kind">): KindToken =>
	a.kind === "series" ? "episode" : a.kind;

// ── Arrivals ─────────────────────────────────────────────────────────────

// An album opens on its artist's page with the release selected; a volume on
// its series, which is where a volume lives.
export function arrivalHref(a: LibraryArrival): string {
	if (a.kind === "movie") return `/movies/${a.id}`;
	if (a.kind === "series") return `/series/${a.id}`;
	if (a.kind === "album") return a.artist_id ? `/music/${a.artist_id}?release=${a.id}` : "/music";
	return a.series_id ? `/books/series/${a.series_id}` : `/books/${a.id}`;
}

export function arrivalArt(a: LibraryArrival): string {
	if (a.kind === "movie") return moviePosterUrl({ id: a.id });
	if (a.kind === "series") return tvPosterUrl(a.id);
	if (a.kind === "album") return albumPosterUrl(a.id);
	return bookPosterUrl(a.id);
}

// The two caption lines under a card's title: whose it is or what the import
// added, then — where the art and the line above do not already say it —
// what landed: how many tracks of an album (the track itself when it is one),
// a book's format or volume. A movie and a show
// leave the second line to the time alone.
export function arrivalLines(a: LibraryArrival): { sub: string; kind: string } {
	if (a.kind === "movie") return { sub: [a.year, a.resolution].filter(Boolean).join(" · "), kind: "" };
	if (a.kind === "series")
		return { sub: a.addition ? additionLabel(a.addition) : a.year ? String(a.year) : "", kind: "" };
	if (a.kind === "album") {
		const what =
			a.tracks === 1 && a.track_title
				? a.track_title
				: a.tracks
					? plural(a.tracks, i18n.music_tracks_one, i18n.music_tracks_other)
					: releaseTypeLabel(a.release_type ?? "album");
		return { sub: a.artist_name ?? "", kind: what };
	}
	if (a.volume != null) return { sub: a.author ?? "", kind: volumeLabel(a.volume) };
	// A format is drawn as its icon on the card (as on the books shelf): the
	// word runs long in French and would push the time out.
	if (a.format) return { sub: a.author ?? "", kind: "" };
	const bookKind = a.book_kind && a.book_kind !== "novel" ? kindLabel(a.book_kind) : "";
	return { sub: a.author ?? "", kind: bookKind || i18n.common_book() };
}

// The week's arrivals by kind, in the sidebar's order, zeros left out.
export function arrivalTally(list: LibraryArrival[]): { token: KindToken; label: string }[] {
	const by = { movie: 0, series: 0, album: 0, book: 0 };
	for (const a of list) by[a.kind]++;
	return [
		{ token: "movie" as const, count: by.movie, label: plural(by.movie, i18n.dash_movie_count_one, i18n.dash_movie_count_other) },
		{ token: "episode" as const, count: by.series, label: plural(by.series, i18n.dash_series_count_one, i18n.dash_series_count_other) },
		{ token: "album" as const, count: by.album, label: plural(by.album, i18n.music_releases_one, i18n.music_releases_other) },
		{ token: "book" as const, count: by.book, label: plural(by.book, i18n.dash_book_count_one, i18n.dash_book_count_other) },
	]
		.filter((x) => x.count > 0)
		.map(({ token, label }) => ({ token, label }));
}

// ── Ledger ───────────────────────────────────────────────────────────────

// One medium in the unit people count it in: movies, episodes, releases,
// titles. `have`, `moving` and `wanted` share that unit and draw the bar
// against `total`.
export type LedgerRow = {
	key: "movies" | "series" | "music" | "books";
	token: KindToken;
	label: string;
	href: string;
	count: string;
	detail: string;
	total: number;
	have: number;
	moving: number;
	wanted: number;
	wantedUnit: string;
	movingUnit: string;
};

// The figures every row takes from the summary as they are.
const figures = (f: LibraryFigures) => ({
	total: f.total,
	have: f.available,
	moving: f.downloading,
	wanted: f.wanted,
});

function movieRow(s: LibrarySummary["movies"]): LedgerRow {
	return {
		key: "movies",
		token: "movie",
		label: i18n.movies_label(),
		href: "/movies",
		count: plural(s.total, i18n.dash_movie_count_one, i18n.dash_movie_count_other),
		detail: plural(s.available, i18n.dash_available_one, i18n.dash_available_other),
		...figures(s),
		wantedUnit: word(s.wanted, i18n.dash_unit_movies_one, i18n.dash_unit_movies_other),
		movingUnit: word(s.downloading, i18n.dash_unit_movies_one, i18n.dash_unit_movies_other),
	};
}

// Counted in episodes: a show is one row whether it lacks one episode or forty.
function seriesRow(s: LibrarySummary["series"]): LedgerRow {
	return {
		key: "series",
		token: "episode",
		label: i18n.series_label(),
		href: "/series",
		count: plural(s.shows, i18n.dash_series_count_one, i18n.dash_series_count_other),
		detail: i18n.dash_episodes_of({ have: n(s.available), total: n(s.total) }),
		...figures(s),
		wantedUnit: word(s.wanted, i18n.dash_unit_episodes_one, i18n.dash_unit_episodes_other),
		movingUnit: word(s.downloading, i18n.dash_unit_episodes_one, i18n.dash_unit_episodes_other),
	};
}

// Counted in releases that are out: an announced album is on the calendar,
// not owed to the library.
function musicRow(s: LibrarySummary["music"]): LedgerRow {
	return {
		key: "music",
		token: "album",
		label: i18n.music_label(),
		href: "/music",
		count: plural(s.artists, i18n.music_artists_one, i18n.music_artists_other),
		detail: i18n.dash_releases_of({ have: n(s.available), total: n(s.total) }),
		...figures(s),
		wantedUnit: word(s.wanted, i18n.dash_unit_releases_one, i18n.dash_unit_releases_other),
		movingUnit: word(s.downloading, i18n.dash_unit_releases_one, i18n.dash_unit_releases_other),
	};
}

// Counted in shelf titles, a series being one, as the books page counts them.
function booksRow(s: LibrarySummary["books"]): LedgerRow {
	return {
		key: "books",
		token: "book",
		label: i18n.books_label(),
		href: "/books",
		count: plural(s.total, i18n.dash_title_count_one, i18n.dash_title_count_other),
		detail: `${plural(s.books, i18n.dash_book_count_one, i18n.dash_book_count_other)} · ${plural(s.series, i18n.dash_series_count_one, i18n.dash_series_count_other)}`,
		...figures(s),
		wantedUnit: word(s.wanted, i18n.dash_unit_titles_one, i18n.dash_unit_titles_other),
		movingUnit: word(s.downloading, i18n.dash_unit_titles_one, i18n.dash_unit_titles_other),
	};
}

// A library's place in the ledger, known before the summary answers: the four
// rows stand in this order from the first paint.
const LEDGER_KINDS: { key: LedgerRow["key"]; token: KindToken; label: () => string }[] = [
	{ key: "movies", token: "movie", label: i18n.movies_label },
	{ key: "series", token: "episode", label: i18n.series_label },
	{ key: "music", token: "album", label: i18n.music_label },
	{ key: "books", token: "book", label: i18n.books_label },
];

// One ledger line: the row once the summary is read, a skeleton while it is on
// its way, or the failure with a way to ask again.
export type LedgerEntry = { key: LedgerRow["key"]; token: KindToken; label: string } & (
	| { state: "loading" }
	| { state: "error"; retry: () => void }
	| { state: "ready"; row: LedgerRow }
);

// What the ledger reads of the summary query. Data once read keeps its rows
// through a failed refetch. Without any, a failure is read off its count and
// not `isError`, which every new attempt clears: the error lines stand through
// the automatic ones, and only `asking`, a person's own retry, swaps them for
// the skeletons.
export type LedgerSource = {
	data: LibrarySummary | undefined;
	errorUpdateCount: number;
};

export function ledgerEntries(q: LedgerSource, asking: boolean, retry: () => void): LedgerEntry[] {
	const rows = q.data && {
		movies: movieRow(q.data.movies),
		series: seriesRow(q.data.series),
		music: musicRow(q.data.music),
		books: booksRow(q.data.books),
	};
	return LEDGER_KINDS.map(({ key, token, label }) => {
		const base = { key, token, label: label() };
		if (rows) return { ...base, state: "ready", row: rows[key] };
		if (q.errorUpdateCount > 0 && !asking) return { ...base, state: "error", retry };
		return { ...base, state: "loading" };
	});
}

// Free space across the library volumes system info probes, falling back to
// the data dir on a fresh install. Movie and series paths usually share one
// mount, so two probes reporting the same total and free bytes are one volume;
// a single volume keeps the server's own string.
export function freeSpace(sys: SystemInfo | undefined): string {
	if (!sys) return "";
	const probed = [sys.library_usage, sys.series_usage].filter((u): u is DiskUsage => !!u);
	const list = probed.length ? probed : sys.data_usage ? [sys.data_usage] : [];
	const seen = new Map<string, DiskUsage>();
	for (const u of list) seen.set(`${u.total}|${u.free}`, u);
	const vols = [...seen.values()];
	if (vols.length === 0) return "";
	if (vols.length === 1) return vols[0]?.free ?? "";
	return formatBytes(vols.reduce((s, u) => s + (u.free_bytes ?? 0), 0), "");
}
