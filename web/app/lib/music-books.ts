// Music and books: the wire types (api/openapi.yaml) and the small derivations
// their pages share.

import * as v from "valibot";
import { m as i18n } from "./paraglide/messages.js";
import { getLocale } from "./paraglide/runtime.js";
import { formatDate, formatDateShort } from "./dates";
import { formatBytes } from "./format";
import { authorPosterUrl, artistPosterUrl } from "./posters";
import { spellLatin } from "./text";
import type { HoldReason, MusicFollowedEdition } from "./types";

export type MediaState = "available" | "wanted" | "downloading";

// ── Music ────────────────────────────────────────────────────────────────
export type ReleaseType = "album" | "ep" | "single" | "compilation" | "live" | "other";
export type ReleaseStatus = MediaState | "upcoming" | "paused" | "skipped" | "failed";
// What following an artist means. "all" is the default: every release, past
// and future.
export type ArtistMonitor = "all" | "future" | "manual" | "none";

// ── People ───────────────────────────────────────────────────────────────
// Someone credited on a release, a track or a book. `artist_id` is set when
// they are an artist in the music library, `author_id` when they are an author
// row of the book library. `shelf` is derived on the client for a creator role
// (the author name the shelf filters by); either link makes them a link, and
// either id is what their photo is built from.
export type Person = { name: string; mbid?: string; artist_id?: number; author_id?: number; shelf?: string };

// A group's line-up as MusicBrainz dates it. `to` is set for a former member.
export type Member = Person & { instruments: string[]; from?: number; to?: number };
// Who played on a release. `guest` marks a player from outside a group.
export type Performer = Person & { instruments: string[]; guest?: boolean };
// MusicBrainz relationship types, folded to the five liner notes carry.
export type CreditRole =
	| "producer"
	| "recording"
	| "mix"
	| "mastering"
	| "artwork"
	| "conductor"
	| "remixer"
	| "arranger";
export type Credit = Person & { role: CreditRole };
export type MediumFormat = "cd" | "vinyl" | "digital" | "cassette";

export type Track = {
	id: number;
	missing_from_disk?: boolean;
	disc: number;
	number: number;
	title: string;
	// The artist credit before any "feat."; on a split release not the album's.
	artists?: Person[];
	// The artist credit's "feat." part, one entry per guest.
	featuring?: Person[];
	writers?: Person[];
	duration: number;
	bonus?: boolean;
	has_file: boolean;
	// The album is monitored and the track is not cut from it.
	monitored: boolean;
};

export type Release = {
	id: number;
	artist_id: number;
	title: string;
	type: ReleaseType;
	release_date?: string | null;
	label?: string;
	status: ReleaseStatus;
	monitored: boolean;
	track_count: number;
	tracks_have: number;
	// Tracks without a file an import would fill: all of an unmonitored
	// album's, a monitored album's monitored ones.
	tracks_missing: number;
	// True until the album's tracks have been fetched.
	tracks_pending: boolean;
	quality?: MusicTier;
	format?: string;
	size?: number;
	duration?: number;
	progress?: number;
	// Why the import was refused, while status is failed.
	failure_reason?: string;
	// Every library artist a shared release is listed under, owner first;
	// absent when only its owner is credited.
	artists?: Person[];
	// Detail only; the list leaves them out.
	tracks?: Track[];
	mbid?: string;
	catalog_number?: string;
	// ISO 3166-1 alpha-2.
	country?: string;
	media?: MediumFormat[];
	// Absent until the album is fetched from one.
	edition?: MusicFollowedEdition;
	studio?: string;
	credits?: Credit[];
	personnel?: Performer[];
};

export type Artist = {
	id: number;
	mbid?: string;
	name: string;
	type?: "group" | "person";
	// A group's line-up, current and former. Detail only.
	members?: Member[];
	genre?: string;
	origin?: string;
	since?: number;
	overview?: string;
	// Attribution for the overview: the Wikipedia page it came from.
	overview_source?: string;
	monitor: ArtistMonitor;
	// A music or book profile name; empty is the server default.
	quality_profile?: string;
	status: MediaState;
	added_at: string;
	album_count: number;
	tracks_have: number;
	size: number;
	// True while any album is still fetching its tracks or credits; the detail
	// is polled until it clears.
	hydrating: boolean;
	// Newest first, upcoming included.
	albums: Release[];
};

// A search hit for one album (GET /music/albums), named with its artist.
export type AlbumSearchHit = {
	id: number;
	title: string;
	type: ReleaseType;
	artist_id: number;
	artist_name: string;
	release_date?: string;
};

// A search hit for one track (GET /music/tracks), named with its album and artist.
export type TrackSearchHit = {
	id: number;
	title: string;
	album_id: number;
	album_title: string;
	album_type: ReleaseType;
	artist_id: number;
	artist_name: string;
};

export type ArtistList = { items: Artist[]; total: number; page: number; limit: number };
export type ArtistCounts = {
	total: number;
	status_total: number;
	wanted: number;
	downloading: number;
	available: number;
	monitored_total: number;
	monitored: number;
	unmonitored: number;
	albums: number;
	// Artists per sort letter ("A"…"Z", "#") under every filter the list has,
	// so the jump bar knows which letters exist and the offset each starts at.
	letters?: Record<string, number>;
	// Every genre with its artists under the other filters: the Genre facet.
	genres?: { name: string; count: number }[];
};

// ── Books ────────────────────────────────────────────────────────────────
export type BookKind = "novel" | "bd" | "comic" | "manga";
export const BOOK_KINDS: BookKind[] = ["novel", "bd", "comic", "manga"];
export type BookFormat = "ebook" | "audiobook";
export type BookMonitor = "both" | "ebook" | "audiobook" | "none";
export type FormatState = MediaState | "unmonitored";

export type Edition = {
	id: number;
	language: string;
	title: string;
	publisher: string;
	year: number;
	format: BookFormat;
	original?: boolean;
	pages?: number;
	narrator?: string;
	duration?: number;
	translator?: string;
};

// One per format. A book is one entry; its ebook and its audiobook are two
// slots on it, each pointing at the edition it wants.
export type FormatSlot = {
	format: BookFormat;
	state: FormatState;
	edition_id: number | null;
	file?: { container: string; size: number; file_count?: number; missing_from_disk?: boolean };
	progress?: number;
	// Set while the file on disk is another edition's, kept until the new one
	// has downloaded.
	replacing?: { language: string };
};

// Translators and narrators stay on the edition they worked on; this is
// everyone else, and the edition's language when the credit is tied to one.
export type BookRole = "author" | "writer" | "artist" | "colorist" | "cover" | "translator" | "narrator";
export type BookCredit = Person & { role: BookRole; language?: string; author_id: number };

export type Book = {
	id: number;
	hardcover_id?: number;
	// Hardcover's community average, out of 5.
	rating?: number;
	contributors?: BookCredit[];
	title: string;
	original_title?: string;
	author: string;
	kind: BookKind;
	genre?: string;
	first_published: number;
	overview?: string;
	status: MediaState;
	monitor: BookMonitor;
	// A music or book profile name; empty is the server default.
	quality_profile?: string;
	// The reader's language: which edition a new slot picks first.
	preferred_language: string;
	added_at: string;
	formats: FormatSlot[];
	editions: Edition[];
	series?: { id: number; title: string; number: number };
	// Whether the ebook can be emailed to the caller's device, and why not.
	ebook_send?: { ok: boolean; reason?: string };
};
export type SeriesSendPlan = {
	emails: number;
	sent_volumes: number;
	skipped: { book_id: number; title: string; reason: string }[];
};

export type Volume = {
	// The volume's own book id: its cover is that book's poster.
	id: number;
	number: number;
	status: MediaState | "upcoming";
	release_date?: string;
};

export type SeriesMonitor = "all" | "future" | "none";

export type BookSeries = {
	id: number;
	hardcover_id?: number;
	// The hardcover.app/series path segment: Hardcover links a series by slug only.
	hardcover_slug?: string;
	// Book ids of the first hydrated volumes, at most three: the fanned cover.
	cover_ids: number[];
	rating?: number;
	contributors?: BookCredit[];
	title: string;
	original_title?: string;
	author: string;
	kind: BookKind;
	status: MediaState;
	ongoing: boolean;
	since: number;
	overview?: string;
	monitor: SeriesMonitor;
	// A music or book profile name; empty is the server default.
	quality_profile?: string;
	edition: string;
	editions: string[];
	added_at: string;
	// True while any volume is still a stub; the detail is polled until it clears.
	hydrating: boolean;
	volumes: Volume[];
};

// One cover on a shelf: a standalone book, or a whole series folded into one
// stacked card.
export type ShelfItem = {
	type: "book" | "series";
	id: number;
	title: string;
	author: string;
	kind: BookKind;
	status: MediaState;
	// The id of the book whose poster is the cover (a series': its first volume).
	cover_id: number;
	// Series only: book ids of the first volumes, at most three, fanned.
	cover_ids?: number[];
	added_at: string;
	year?: number;
	progress?: number;
	formats?: { format: BookFormat; state: FormatState }[];
	volumes_have?: number;
	volumes_out?: number;
	quality_profile?: string;
};

// A book and a series can share an id.
export const shelfKey = (i: ShelfItem) => `${i.type}-${i.id}`;

// Hardcover links a series by slug only; `/series/{id}` is a 404.
export const hardcoverSeriesHref = (slug?: string) => (slug ? `https://hardcover.app/series/${slug}` : undefined);

export type ShelfList = { items: ShelfItem[]; total: number; page: number; limit: number };
export type BookCounts = {
	total: number;
	status_total: number;
	available: number;
	wanted: number;
	downloading: number;
	author_total: number;
	authors: { name: string; count: number }[];
	format_total: number;
	ebook: number;
	audiobook: number;
};

// ── Music helpers ────────────────────────────────────────────────────────
// Empty for an undated album, so a caller can join it away.
// The Wikipedia overview comes back in the UI's language, English when that
// language has no article.
export const overviewLang = () => (getLocale() === "fr" ? "fr" : "en");

export const releaseYear = (r: Release) => r.release_date?.slice(0, 4) ?? "";

export function releaseTypeLabel(t: ReleaseType): string {
	if (t === "ep") return i18n.music_type_ep();
	if (t === "single") return i18n.music_type_single();
	if (t === "compilation") return i18n.music_type_compilation();
	if (t === "live") return i18n.music_type_live();
	if (t === "other") return i18n.music_type_other();
	return i18n.music_type_album();
}

export const multiDisc = (r: Release) => new Set((r.tracks ?? []).map((t) => t.disc)).size > 1;

// "2019 · Album", or just the type when the album has no date.
export const releaseLine = (r: Release) => [releaseYear(r), releaseTypeLabel(r.type)].filter(Boolean).join(" · ");

export function qualityLabel(q?: MusicTier): string {
	if (q === "hires") return i18n.qp_tier_hires();
	if (q === "low") return i18n.qp_tier_low();
	if (q === "lossless") return i18n.music_quality_lossless();
	if (q === "high") return i18n.music_quality_high();
	if (q === "standard") return i18n.music_quality_standard();
	return "";
}

const n = (v: number) => v.toLocaleString();

export const tracksCount = (count: number) =>
	(count === 1 ? i18n.music_tracks_one : i18n.music_tracks_other)({ count: n(count) });

export const releasesCount = (count: number) =>
	(count === 1 ? i18n.music_releases_one : i18n.music_releases_other)({ count: n(count) });

export const trackTime = (s: number) =>
	`${Math.floor(s / 60)}:${String(Math.round(s % 60)).padStart(2, "0")}`;

// A partial copy counts what is missing rather than saying "Wanted", which
// reads as if nothing were there.
// An unmonitored release nothing is held of carries no state: it is wanted only
// in the sense that it is not there, and nothing will be searched for it.
export const releaseIdle = (r: Release) => r.status === "wanted" && !r.monitored && r.tracks_have === 0;

export function releasePill(r: Release): { token: string; label: string; live?: boolean } | null {
	if (r.status === "upcoming") return { token: "unaired", label: i18n.music_upcoming() };
	if (r.status === "paused") return { token: "downloading", label: i18n.status_paused(), live: true };
	if (r.status === "downloading")
		return {
			token: "downloading",
			label: `${i18n.status_downloading()} · ${Math.round(r.progress ?? 0)}%`,
			live: true,
		};
	if (r.status === "skipped") return { token: "skipped", label: i18n.status_skipped() };
	if (r.status === "failed") return { token: "failed", label: i18n.status_failed() };
	if (releaseIdle(r)) return null;
	if (r.status === "wanted") {
		if (r.tracks_have > 0)
			return {
				token: "wanted",
				label: (r.tracks_missing === 1 ? i18n.music_tracks_missing_one : i18n.music_tracks_missing_other)({
					count: n(r.tracks_missing),
				}),
			};
		return { token: "wanted", label: i18n.status_wanted() };
	}
	return { token: "available", label: i18n.status_available() };
}

// unlisted counts the tracks the followed edition does not list, which a file
// keeps in the album (metadata-changes' unlistedTracks): no part of either
// figure.
export function releaseFacts(r: Release, unlisted = 0): string[] {
	if (r.status === "upcoming")
		return [
			i18n.music_out_on({ date: formatDate(r.release_date) }),
			i18n.music_tracks_announced({ count: n(r.track_count) }),
		];
	const have = Math.max(r.tracks_have - unlisted, 0);
	const total = r.track_count - unlisted;
	const p: string[] = [];
	if (!r.tracks_pending) {
		if (have === 0) p.push(tracksCount(total));
		else if (have === 1) p.push(i18n.music_tracks_have_one({ total: n(total) }));
		else p.push(i18n.music_tracks_have_of({ have: n(have), total: n(total) }));
	}
	if (r.quality && r.tracks_have > 0) p.push(qualityLabel(r.quality));
	if (r.size) p.push(formatBytes(r.size, ""));
	return p.filter(Boolean);
}

// Stated once above the tracklist instead of on every row.
export function qualityNote(r: Release): string {
	if (!r.quality || !r.tracks_have) return "";
	return i18n.music_all_tracks({
		quality: [qualityLabel(r.quality).toLowerCase(), r.format].filter(Boolean).join(" · "),
	});
}

// The progress figures count what the library follows or holds, the scope
// the series rollups use (monitored, or on disk): a release nobody monitors
// is owed nothing, so it only counts once it is on disk.
export function artistTally(a: Artist) {
	const out = a.albums.filter((r) => r.status !== "upcoming");
	const owed = out.filter((r) => r.monitored || r.status === "available");
	return {
		// The discography as released, monitored or not: the hero's meta line.
		out: out.length,
		released: owed.length,
		have: owed.filter((r) => r.status === "available").length,
		// What the missing search would look for: an unmonitored release is
		// never searched, so it is not counted as wanted.
		wanted: owed.filter((r) => r.status === "wanted" && r.monitored).length,
		// Outside that scope, so never in a bar: released, unmonitored and not
		// (all) on disk. The labels name them.
		missing: out.filter((r) => r.status === "wanted" && !r.monitored).length,
		downloading: owed.filter((r) => r.status === "downloading" || r.status === "paused").length,
		upcoming: a.albums.length - out.length,
	};
}

// The same scope by state, as segments in the season bars' order and colours
// (SeasonProgress): on disk, on its way, refused, still wanted. A paused
// download is on its way, drawn blue as releasePill draws it. A release nobody
// monitors and nobody has is outside the scope and never drawn, so the grey
// track only shows where an artist has nothing in scope at all.
export function artistSegments(a: Artist): { token: "available" | "downloading" | "failed" | "wanted"; count: number }[] {
	const owed = a.albums.filter((r) => r.status !== "upcoming" && (r.monitored || r.status === "available"));
	const n = (...states: ReleaseStatus[]) => owed.filter((r) => states.includes(r.status)).length;
	const segs = [
		{ token: "available" as const, count: n("available") },
		{ token: "downloading" as const, count: n("downloading", "paused") },
		{ token: "failed" as const, count: n("failed") },
		{ token: "wanted" as const, count: n("wanted") },
	];
	return segs.filter((s) => s.count > 0);
}

// The pill an artist wears on its photo, in the library and on its page: only
// while something is pending. What is on its way comes first, as the artist's
// status does, then a refused import, then what is missing, then the next
// release's date. What is missing is still in the ring and the Wanted filter.
// Nothing at all when the artist is complete: the ring or bar says so.
export function artistPill(a: Artist): { token: string; label: string; live: boolean } | null {
	const now = artistNow(a);
	const wanted = artistTally(a).wanted;
	if (now.downloading)
		return now.downloading.status === "paused"
			? { token: "downloading", label: i18n.status_paused(), live: false }
			: { token: "downloading", label: i18n.status_downloading(), live: true };
	if (now.failed) return { token: "failed", label: i18n.status_failed(), live: false };
	if (wanted) return { token: "wanted", label: i18n.music_n_wanted({ count: String(wanted) }), live: false };
	if (now.upcoming) return { token: "unaired", label: formatDateShort(now.upcoming.release_date), live: false };
	return null;
}

// The releases a library card names, in the tally's scope: the one in flight,
// a refused import, the monitored ones still missing (newest first) and the
// next one out. Albums come newest first, upcoming included, so the soonest
// upcoming release is the last of those.
export function artistNow(a: Artist) {
	const followed = a.albums.filter((r) => r.monitored);
	return {
		downloading: followed.find((r) => r.status === "downloading" || r.status === "paused"),
		failed: followed.find((r) => r.status === "failed"),
		wanted: followed.filter((r) => r.status === "wanted"),
		upcoming: followed.filter((r) => r.status === "upcoming").at(-1),
	};
}

// The library files an artist under the first letter of its name, accents
// folded and a letter NFD leaves whole under the one it is typed with ("Œuvre"
// under O); a digit or a symbol files under "#", which sorts first, as the A→Z
// order puts it: the jump bar's offsets add the letters up in this order.
export const LETTERS = ["#", ..."ABCDEFGHIJKLMNOPQRSTUVWXYZ"];
export function sortLetter(a: Pick<Artist, "name">): string {
	const first = a.name.normalize("NFD").charAt(0);
	const c = spellLatin(first.toLowerCase()).charAt(0).toUpperCase();
	return c >= "A" && c <= "Z" ? c : "#";
}

// The monitor policy in a list column, where the select's sentences do not fit.
export function monitorShort(m: ArtistMonitor): string {
	if (m === "future") return i18n.music_mon_short_future();
	if (m === "manual") return i18n.music_mon_short_manual();
	if (m === "none") return i18n.music_mon_short_none();
	return i18n.music_mon_short_all();
}

// The discography's sections, the way seasons are, in this order: albums, then
// EPs and singles, live releases, and compilations with whatever else
// MusicBrainz files. Empty sections are left out.
const RELEASE_SECTIONS: { key: string; label: () => string; types: ReleaseType[] }[] = [
	{ key: "albums", label: () => i18n.music_group_albums(), types: ["album"] },
	{ key: "eps", label: () => i18n.music_group_others(), types: ["ep", "single"] },
	{ key: "live", label: () => i18n.music_group_live(), types: ["live"] },
	{ key: "compilations", label: () => i18n.music_group_compilations(), types: ["compilation", "other"] },
];

export type ReleaseGroup = { key: string; label: string; types: ReleaseType[]; releases: Release[] };

export function releaseGroups(releases: Release[]): ReleaseGroup[] {
	return RELEASE_SECTIONS.map((s) => ({
		key: s.key,
		label: s.label(),
		types: s.types,
		releases: releases.filter((r) => s.types.includes(r.type)),
	})).filter((g) => g.releases.length > 0);
}

// The release an artist page opens on, read in the list's own order (albums
// first): the newest monitored one with something missing, else the newest
// held, else the newest that is out. The API's order mixes every type, and
// would open an unmonitored single over the albums the list starts with.
export function defaultRelease(releases: Release[]): Release | undefined {
	const listed = releaseGroups(releases).flatMap((g) => g.releases);
	return (
		listed.find((r) => r.monitored && ["wanted", "downloading", "paused", "failed"].includes(r.status)) ??
		listed.find((r) => r.status === "available") ??
		listed.find((r) => r.status !== "upcoming") ??
		listed[0]
	);
}

// ── People helpers ───────────────────────────────────────────────────────
// The API sends ids, never photo URLs. A person has art only when they are an
// artist in the library, or a book creator with an author row; anyone else
// gets the monogram.
export function personPhoto(p: Person, role?: BookRole): string | undefined {
	if (p.artist_id) return artistPosterUrl(p.artist_id);
	if (p.author_id && (role ? CREATOR_ROLES.has(role) : p.shelf)) return authorPosterUrl(p.author_id);
	return undefined;
}

export function personHref(p: Person): string | undefined {
	if (p.artist_id) return `/music/${p.artist_id}`;
	if (p.shelf) return `/books?author=${encodeURIComponent(p.shelf)}`;
	return undefined;
}

// The other library artists a shared release is listed under, seen from the
// artist whose page it is on.
export function sharedWith(r: Release, artistId: number): Person[] {
	return (r.artists ?? []).filter((p) => p.artist_id !== artistId);
}

// A track's own artists when they are not the page's artist: the other side
// of a split single. Empty when the track is the page artist's.
export function otherTrackArtists(t: Track, artistId?: number): Person[] {
	const artists = t.artists ?? [];
	return artists.some((p) => p.artist_id !== undefined && p.artist_id === artistId) ? [] : artists;
}

export type TrackCredits = Pick<Track, "id" | "artists" | "writers">;

// An artist's payload leaves out each track's artists and writers, which arrive
// on their own: the open release's GET, and every track's in the background.
export function withTrackCredits(r: Release, credits: Map<number, TrackCredits>): Release {
	return {
		...r,
		tracks: r.tracks?.map((t) => ({ ...t, artists: credits.get(t.id)?.artists, writers: credits.get(t.id)?.writers })),
	};
}

export function peopleList(ps: Person[]): string {
	const names = ps.map((p) => p.name);
	try {
		return new Intl.ListFormat(getLocale(), { type: "conjunction" }).format(names);
	} catch {
		return names.join(", ");
	}
}

export const memberYears = (m: Member) =>
	m.to ? (m.from ? `${m.from}–${m.to}` : `–${m.to}`) : m.from ? i18n.music_since({ year: String(m.from) }) : "";

export const CREDIT_ROLES: CreditRole[] = [
	"producer",
	"recording",
	"mix",
	"mastering",
	"conductor",
	"arranger",
	"remixer",
	"artwork",
];
export function creditRoleLabel(r: CreditRole): string {
	if (r === "producer") return i18n.music_role_producer();
	if (r === "recording") return i18n.music_role_recording();
	if (r === "mix") return i18n.music_role_mix();
	if (r === "mastering") return i18n.music_role_mastering();
	if (r === "conductor") return i18n.music_role_conductor();
	if (r === "remixer") return i18n.music_role_remixer();
	if (r === "arranger") return i18n.music_role_arranger();
	return i18n.music_role_artwork();
}

export function mediumLabel(m: MediumFormat): string {
	if (m === "cd") return i18n.music_medium_cd();
	if (m === "vinyl") return i18n.music_medium_vinyl();
	if (m === "cassette") return i18n.music_medium_cassette();
	return i18n.music_medium_digital();
}

export function countryName(code: string): string {
	try {
		return new Intl.DisplayNames([getLocale()], { type: "region" }).of(code.toUpperCase()) ?? code;
	} catch {
		return code.toUpperCase();
	}
}

// One person across a whole discography: how many releases they are on, and
// what they did there.
export type Reach = { person: Person; releases: number; tracks: number; roles: CreditRole[]; instruments: string[] };
export type ArtistPeople = { current: Member[]; former: Member[]; featured: Reach[]; musicians: Reach[]; production: Reach[]; total: number };

// Everyone credited across an artist's releases, folded per person. The band
// itself (and a solo artist) is left out of the outside credits: producing
// your own record is not a collaboration.
export function artistPeople(a: Artist): ArtistPeople {
	const members = a.members ?? [];
	const band = new Set([a.name, ...members.map((m) => m.name)]);
	type Acc = { person: Person; releases: Set<number>; tracks: number; roles: Set<CreditRole>; instruments: Set<string> };
	const featured = new Map<string, Acc>();
	const musicians = new Map<string, Acc>();
	const production = new Map<string, Acc>();
	const at = (map: Map<string, Acc>, p: Person) => {
		let x = map.get(p.name);
		if (!x) {
			x = { person: p, releases: new Set(), tracks: 0, roles: new Set(), instruments: new Set() };
			map.set(p.name, x);
		}
		return x;
	};
	for (const r of a.albums) {
		for (const t of r.tracks ?? [])
			for (const p of t.featuring ?? []) {
				const x = at(featured, p);
				x.tracks++;
				x.releases.add(r.id);
			}
		for (const p of r.personnel ?? [])
			if (!band.has(p.name)) {
				const x = at(musicians, p);
				for (const i of p.instruments) x.instruments.add(i);
				x.releases.add(r.id);
			}
		for (const c of r.credits ?? [])
			if (!band.has(c.name)) {
				const x = at(production, c);
				x.roles.add(c.role);
				x.releases.add(r.id);
			}
	}
	const out = (map: Map<string, Acc>): Reach[] =>
		[...map.values()]
			.map((x) => ({
				person: x.person,
				releases: x.releases.size,
				tracks: x.tracks,
				roles: CREDIT_ROLES.filter((r) => x.roles.has(r)),
				instruments: [...x.instruments],
			}))
			.sort((x, y) => y.releases - x.releases || y.tracks - x.tracks || x.person.name.localeCompare(y.person.name));
	const p = {
		current: members.filter((m) => !m.to),
		former: members.filter((m) => !!m.to),
		featured: out(featured),
		musicians: out(musicians),
		production: out(production),
	};
	const names = new Set([...members.map((m) => m.name), ...[...p.featured, ...p.musicians, ...p.production].map((x) => x.person.name)]);
	return { ...p, total: names.size };
}

export const reachRole = (x: Reach) =>
	[...x.roles.map(creditRoleLabel), ...(x.tracks ? [i18n.music_role_featured()] : []), ...(x.instruments.length ? [x.instruments.join(", ")] : [])].join(" · ");

// The overview's short list: whoever is on the most releases, whatever they
// did there.
export function collaborators(p: ArtistPeople, n: number): Reach[] {
	const by = new Map<string, Reach>();
	for (const x of [...p.production, ...p.featured, ...p.musicians]) {
		const y = by.get(x.person.name);
		if (!y) by.set(x.person.name, { ...x, roles: [...x.roles], instruments: [...x.instruments] });
		else {
			y.releases = Math.max(y.releases, x.releases);
			y.tracks += x.tracks;
			y.roles = CREDIT_ROLES.filter((r) => y.roles.includes(r) || x.roles.includes(r));
			y.instruments = [...new Set([...y.instruments, ...x.instruments])];
		}
	}
	return [...by.values()].sort((x, y) => y.releases - x.releases || y.tracks - x.tracks).slice(0, n);
}

// ── Book helpers ─────────────────────────────────────────────────────────
export const BOOK_ROLES: BookRole[] = ["author", "writer", "artist", "colorist", "cover", "translator", "narrator"];
export function bookRoleLabel(r: BookRole): string {
	if (r === "author") return i18n.books_author();
	if (r === "writer") return i18n.books_role_writer();
	if (r === "artist") return i18n.books_role_artist();
	if (r === "colorist") return i18n.books_role_colorist();
	if (r === "cover") return i18n.books_role_cover();
	if (r === "translator") return i18n.books_role_translator();
	return i18n.books_role_narrator();
}

const CREATOR_ROLES = new Set<BookRole>(["author", "writer", "artist"]);

// The wire credit carries the role and the author row; the shelf filter and the
// photo are for the roles that write the book.
export const creditPerson = (c: BookCredit): Person => ({
	name: c.name,
	author_id: c.author_id,
	shelf: CREATOR_ROLES.has(c.role) ? c.name : undefined,
});

export type BookPerson = { person: Person; role: BookRole; languages: string[] };

// Everyone credited on a book: its makers first, then the translators and
// narrators of the editions in use, then those of the other editions. The
// same person in the same role on two editions is one entry with both
// languages. A narrator who is also the author keeps the author's link.
export function bookPeople(credits: BookCredit[], editions: Edition[] = [], inUse: (number | null)[] = []): BookPerson[] {
	const makers = new Map(credits.map((c) => [c.name, creditPerson(c)]));
	const out = new Map<string, BookPerson>();
	const add = (p: Person, role: BookRole, language?: string) => {
		const k = `${role}:${p.name}`;
		const x = out.get(k) ?? { person: p, role, languages: [] };
		if (language && !x.languages.includes(language)) x.languages.push(language);
		out.set(k, x);
	};
	for (const c of [...credits].sort((a, b) => BOOK_ROLES.indexOf(a.role) - BOOK_ROLES.indexOf(b.role)))
		add(creditPerson(c), c.role, c.language);
	const sorted = [...editions].sort((a, b) => Number(inUse.includes(b.id)) - Number(inUse.includes(a.id)));
	for (const e of sorted) {
		const known = (name: string): Person => makers.get(name) ?? { name };
		if (e.translator) add(known(e.translator), "translator", e.language);
		if (e.narrator) add(known(e.narrator), "narrator", e.language);
	}
	return [...out.values()];
}

export function formatLabel(f: BookFormat): string {
	return f === "ebook" ? i18n.books_format_ebook() : i18n.books_format_audiobook();
}

export function kindLabel(k: BookKind): string {
	if (k === "bd") return i18n.books_kind_bd();
	if (k === "comic") return i18n.books_kind_comic();
	if (k === "manga") return i18n.books_kind_manga();
	return i18n.books_kind_novel();
}

// Language names come from the platform, in the UI's language. Mid-sentence
// they keep the platform's casing ("French", "français"); standalone ones
// — a tooltip, a chip's label — take a capital.
export function languageName(code: string, standalone = false): string {
	try {
		const name = new Intl.DisplayNames([getLocale()], { type: "language" }).of(code);
		if (name) return standalone ? name.charAt(0).toUpperCase() + name.slice(1) : name;
	} catch {
		/* engines without DisplayNames fall through to the code */
	}
	return code.toUpperCase();
}

export function listenTime(s: number): string {
	const minutes = Math.round(s / 60);
	const h = Math.floor(minutes / 60);
	const m = minutes % 60;
	return i18n.books_duration({ h: String(h), m: String(m).padStart(2, "0") });
}

export function editionDetail(e: Edition): string {
	const p: string[] = [];
	if (e.pages) p.push(i18n.books_pages({ count: n(e.pages) }));
	if (e.narrator) p.push(i18n.books_read_by({ name: e.narrator }));
	if (e.duration) p.push(listenTime(e.duration));
	if (e.translator) p.push(i18n.books_translated_by({ name: e.translator }));
	return p.join(" · ");
}

export const hasLocalEdition = (b: Book, f: BookFormat) =>
	b.editions.some((e) => e.format === f && e.language === b.preferred_language);

export const volumeLabel = (num: number) => i18n.books_volume_n({ n: String(num) });

// ── Book releases (manual search) ────────────────────────────────────────
// A book release's format is its container, and its language the word the
// scene name carries; neither is an audio track, so the video chips do not apply.
const AUDIO_CONTAINERS = new Set(["M4B", "MP3", "M4A", "FLAC", "OGG"]);
export function releaseFormat(source?: string): BookFormat {
	return AUDIO_CONTAINERS.has((source ?? "").toUpperCase()) ? "audiobook" : "ebook";
}
const RELEASE_LANGS: [RegExp, string][] = [
	[/\b(FRENCH|FR|VF)\b/i, "fr"],
	[/\b(ENGLISH|EN|ENG)\b/i, "en"],
	[/\b(SPANISH|ES|ESP)\b/i, "es"],
	[/\b(GERMAN|DE)\b/i, "de"],
	[/\b(ITALIAN|IT)\b/i, "it"],
	[/\b(JAPANESE|JP|JA)\b/i, "ja"],
];
export function releaseLanguage(title: string): string | null {
	const t = title.replace(/[._]/g, " ");
	for (const [re, code] of RELEASE_LANGS) if (re.test(t)) return code;
	return null;
}

// ── Quality profiles ─────────────────────────────────────────────────────
// Music and books keep their own profiles, served by /music/quality-profiles
// and /books/quality-profiles: a resolution or a video codec means nothing to a
// FLAC or an EPUB. Names are unique per medium.
export type ProfileMedia = "music" | "books";
export const profilesPath = (media: ProfileMedia) => `/${media}/quality-profiles`;

// Best first. A profile grabs only the tiers it ticks and keeps upgrading until
// it holds `preferred`. Leaving hi-res unticked is how a Lossless profile keeps
// 24-bit files off the disk.
export type MusicTier = "hires" | "lossless" | "high" | "standard" | "low";
export const MUSIC_TIERS: MusicTier[] = ["hires", "lossless", "high", "standard", "low"];

export type MusicProfile = {
	name: string;
	is_default?: boolean;
	tiers: MusicTier[];
	preferred: MusicTier;
	upgrade_allowed: boolean;
};

// Comics and manga are ebooks here too: they arrive as CBZ or CBR.
export type EbookFormat = "EPUB" | "AZW3" | "MOBI" | "PDF" | "CBZ" | "CBR";
export type AudiobookFormat = "M4B" | "MP3" | "M4A" | "FLAC";
export const EBOOK_FORMATS: EbookFormat[] = ["EPUB", "AZW3", "MOBI", "PDF", "CBZ", "CBR"];
export const AUDIOBOOK_FORMATS: AudiobookFormat[] = ["M4B", "MP3", "M4A", "FLAC"];
// kbps. 0 sets no floor.
export const AUDIOBOOK_BITRATES = [0, 64, 96, 128];

// One profile covers both slots of a book, the way one entry holds its ebook
// and its audiobook.
export type BookProfile = {
	name: string;
	// The kinds of book this profile is the default for.
	default_for: BookKind[];
	upgrade_allowed: boolean;
	ebook: { formats: EbookFormat[]; preferred: EbookFormat };
	audiobook: { formats: AudiobookFormat[]; preferred: AudiobookFormat; min_bitrate: number };
};

const TIER_FORMATS: Record<MusicTier, string> = {
	hires: "FLAC · ALAC 24-bit",
	lossless: "FLAC · ALAC 16-bit",
	high: "MP3 320 · V0 · AAC 256",
	standard: "MP3 192–256 · AAC 192–255",
	low: "MP3 · AAC < 192 kbps",
};
// A typical 45-minute album, so the list can say what each step costs on disk.
const TIER_ALBUM_BYTES: Record<MusicTier, number> = {
	hires: 1.3e9,
	lossless: 330e6,
	high: 110e6,
	standard: 75e6,
	low: 45e6,
};

export function tierLabel(t: MusicTier): string {
	if (t === "hires") return i18n.qp_tier_hires();
	if (t === "lossless") return i18n.music_quality_lossless();
	if (t === "high") return i18n.music_quality_high();
	if (t === "standard") return i18n.music_quality_standard();
	return i18n.qp_tier_low();
}
export const tierFormats = (t: MusicTier) => TIER_FORMATS[t];
export const tierAlbumSize = (t: MusicTier) =>
	i18n.qp_tier_album({ size: formatBytes(TIER_ALBUM_BYTES[t], "") });

// A search result's tier, read off the container and bit depth its source names
// ("FLAC 24/96", "MP3 V0"): the buckets a profile ticks, so a result says where
// it falls in the profile it is judged against.
export function releaseTier(source?: string): MusicTier {
	const s = (source ?? "").toUpperCase();
	if (/\b(FLAC|ALAC|WAV)\b/.test(s)) return /\b24\b/.test(s) ? "hires" : "lossless";
	if (/\b(V0|320)\b/.test(s) || /\bAAC 256\b/.test(s)) return "high";
	const kbps = Number(/\b(\d{3})\b/.exec(s)?.[1] ?? 0);
	return kbps >= 192 || /\bV2\b/.test(s) ? "standard" : "low";
}

export const bitrateLabel = (kbps: number) =>
	kbps ? i18n.qp_bitrate_kbps({ count: String(kbps) }) : i18n.qp_bitrate_any();

// Ticked order is not preference order: both lists always read best first.
export const sortTiers = (ts: MusicTier[]) => MUSIC_TIERS.filter((t) => ts.includes(t));
export function sortFormats<T extends string>(all: readonly T[], picked: T[]): T[] {
	return all.filter((f) => picked.includes(f));
}

// The form keeps its values flat — the form layer resolves top-level names
// only — and the settings page maps them to and from the API's nested shape.
export type MusicProfileValues = {
	name: string;
	tiers: MusicTier[];
	preferred: MusicTier;
	upgrade_allowed: boolean;
};
export type BookProfileValues = {
	name: string;
	upgrade_allowed: boolean;
	ebook_formats: EbookFormat[];
	ebook_preferred: EbookFormat;
	audiobook_formats: AudiobookFormat[];
	audiobook_preferred: AudiobookFormat;
	min_bitrate: number;
};

export const MUSIC_PROFILE_DEFAULTS: MusicProfileValues = {
	name: "",
	tiers: ["lossless", "high"],
	preferred: "lossless",
	upgrade_allowed: true,
};
export const BOOK_PROFILE_DEFAULTS: BookProfileValues = {
	name: "",
	upgrade_allowed: true,
	ebook_formats: ["EPUB", "AZW3"],
	ebook_preferred: "EPUB",
	audiobook_formats: ["M4B", "MP3"],
	audiobook_preferred: "M4B",
	min_bitrate: 64,
};

// The forms make the cross-field rules impossible to break (the preferred
// pick only offers what is ticked, the last tick cannot be cleared), so the
// schemas only guard the shape.
export const musicProfileSchema = v.object({
	name: v.pipe(v.string(), v.minLength(1, i18n.validation_required())),
	tiers: v.pipe(v.array(v.picklist(MUSIC_TIERS)), v.minLength(1, i18n.validation_required())),
	preferred: v.picklist(MUSIC_TIERS),
	upgrade_allowed: v.boolean(),
});
export const bookProfileSchema = v.object({
	name: v.pipe(v.string(), v.minLength(1, i18n.validation_required())),
	upgrade_allowed: v.boolean(),
	ebook_formats: v.pipe(v.array(v.picklist(EBOOK_FORMATS)), v.minLength(1, i18n.validation_pick_format())),
	ebook_preferred: v.picklist(EBOOK_FORMATS),
	audiobook_formats: v.pipe(v.array(v.picklist(AUDIOBOOK_FORMATS)), v.minLength(1, i18n.validation_pick_format())),
	audiobook_preferred: v.picklist(AUDIOBOOK_FORMATS),
	min_bitrate: v.pipe(v.number(), v.integer(), v.minValue(0), v.maxValue(1024)),
});

export const musicValues = (p: MusicProfile): MusicProfileValues => ({
	name: p.name,
	tiers: sortTiers(p.tiers),
	preferred: p.preferred,
	upgrade_allowed: p.upgrade_allowed,
});
export const musicRequest = (x: MusicProfileValues) => ({ ...x, tiers: sortTiers(x.tiers) });

export const bookValues = (p: BookProfile): BookProfileValues => ({
	name: p.name,
	upgrade_allowed: p.upgrade_allowed,
	ebook_formats: sortFormats(EBOOK_FORMATS, p.ebook.formats),
	ebook_preferred: p.ebook.preferred,
	audiobook_formats: sortFormats(AUDIOBOOK_FORMATS, p.audiobook.formats),
	audiobook_preferred: p.audiobook.preferred,
	min_bitrate: p.audiobook.min_bitrate,
});
export const bookRequest = (x: BookProfileValues) => ({
	name: x.name,
	upgrade_allowed: x.upgrade_allowed,
	ebook: { formats: sortFormats(EBOOK_FORMATS, x.ebook_formats), preferred: x.ebook_preferred },
	audiobook: {
		formats: sortFormats(AUDIOBOOK_FORMATS, x.audiobook_formats),
		preferred: x.audiobook_preferred,
		min_bitrate: x.min_bitrate,
	},
});

// A release's torrent read against an album before grabbing it
// (POST /music/albums/{id}/release-files). Matched by file name, so a preview.
// suggested_track_id is an upload preview's guess for a file it doubts.
export type ReleaseFile = { path: string; size: number; track_id?: number; suggested_track_id?: number };
export type ReleaseTrack = {
	id: number;
	disc: number;
	number: number;
	title: string;
	has_file: boolean;
	in_release: boolean;
	// False only for a track cut from a monitored album, which the import leaves out.
	monitored: boolean;
};
export type ReleaseFiles = { files: ReleaseFile[]; tracks: ReleaseTrack[]; verdict?: UploadVerdict };
// What the import would decide on files not sent yet, by its own code. An
// upload preview only; a reason's file is the path that was sent.
export type UploadVerdict = { outcome: "import" | "review" | "nothing"; reasons: HoldReason[] };
// A discography pack read against the artist (POST /music/artists/{id}/release-files):
// albums is what the grab links and fills; a folder naming any other album is
// skipped by the import (waiting false).
export type DiscographyFiles = {
	files: { path: string; size: number; album_id?: number; track_id?: number }[];
	folders: { path: string; album_id?: number; waiting: boolean }[];
	albums: { id: number; title: string; year?: number; in_release: boolean; tracks: ReleaseTrack[] }[];
	verdict?: UploadVerdict;
};
