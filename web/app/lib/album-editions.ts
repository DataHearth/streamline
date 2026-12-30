// The editions of an album: how one is named, and what following another would
// change to the tracks and files the album has.

import type { Release, Track } from "./music-books";
import { trackTime } from "./music-books";
import { m as i18n } from "./paraglide/messages.js";
import { getLocale } from "./paraglide/runtime.js";
import { fold } from "./text";
import type { HoldReason, MusicAlbumEdition, MusicFollowedEdition, QueueEntry } from "./types";

type Named = { formats?: string[]; date?: string; discs?: number };

function formatLabel(format: string): string {
	if (format === "Digital Media" || format === "digital") return i18n.music_medium_digital();
	if (format.includes("Vinyl") || format === "vinyl") return i18n.music_medium_vinyl();
	if (format === "Cassette" || format === "cassette") return i18n.music_medium_cassette();
	return format === "cd" ? i18n.music_medium_cd() : format;
}

// "CD 2009", "2 CD 2010", "Digital 2018": empty when neither is known.
export function editionName(e: Named): string {
	const formats = [...new Set((e.formats ?? []).filter(Boolean).map(formatLabel))];
	const [only] = formats;
	const format = only && formats.length === 1 && (e.discs ?? 1) > 1 ? `${e.discs} ${only}` : formats.join(" + ");
	return [format, e.date?.slice(0, 4)].filter(Boolean).join(" ");
}

const isDigital = (e: Named) =>
	!!e.formats?.length && e.formats.every((f) => f === "Digital Media" || f === "digital");

// The same for a card's title, where a bare "Digital 2018" would not say what
// it names.
export function followedName(e: Named): string {
	const year = e.date?.slice(0, 4);
	if (isDigital(e)) return year ? i18n.edition_digital({ year }) : i18n.edition_digital_undated();
	if (e.formats?.some(Boolean)) return editionName(e);
	return year ? i18n.hold_edition({ year }) : i18n.hold_edition_undated();
}

const regions = new Intl.DisplayNames([getLocale()], { type: "region", fallback: "code" });

export function editionPlace(code: string): string {
	if (code === "XW") return i18n.music_editions_worldwide();
	if (code === "XE") return i18n.music_editions_europe();
	return /^[A-Z]{2}$/.test(code) ? (regions.of(code) ?? code) : code;
}

// What MusicBrainz tells a release apart by is English free text; the two
// words nearly every album uses are translated.
export function editionNote(disambiguation?: string): string {
	const note = disambiguation?.trim() ?? "";
	if (note.toLowerCase() === "explicit") return i18n.edition_explicit();
	if (/^clean(ed)?$/i.test(note)) return i18n.edition_censored();
	return note.charAt(0).toUpperCase() + note.slice(1);
}

// An album fetched before its edition's formats were stored has its own, which
// name the same family.
export const followed = (r: Release): MusicFollowedEdition | undefined =>
	r.edition && { ...r.edition, formats: r.edition.formats.length ? r.edition.formats : (r.media ?? []) };

export function pickReason(e: MusicFollowedEdition): string {
	switch (e.pick) {
		case "chosen":
			return i18n.edition_pinned();
		case "first_format":
			if (isDigital(e)) return i18n.edition_auto_first_digital();
			if (e.formats.some((f) => f.includes("Vinyl") || f === "vinyl")) return i18n.edition_auto_first_vinyl();
			if (e.formats.some((f) => f.toLowerCase() === "cassette")) return i18n.edition_auto_first_cassette();
			return i18n.edition_auto_first_cd();
		case "format":
			return i18n.edition_auto_format();
		case "country":
			return i18n.edition_auto_country();
		case "earliest":
			return i18n.edition_auto_earliest();
	}
}

export const editionTracks = (n: number) =>
	n === 1 ? i18n.music_edition_tracks_one() : i18n.music_edition_tracks_other({ count: n });

export type EditionRow = {
	label: string;
	title: string;
	time: string;
	held: boolean;
	// The current edition does not list it.
	isNew: boolean;
	// Its number on the current edition, when it has another there.
	was?: string;
};

export type Comparison = {
	rows: EditionRow[];
	added: string[];
	removed: string[];
	// The tracks both editions list come in another order.
	reordered: boolean;
	// The album's tracks this edition does not list.
	out: { title: string; held: boolean }[];
	// The album's files with a track here, of how many.
	kept: number;
	files: number;
	toFind: number;
};

type Listed = { key: string; title: string; disc: number; number: number };

const keyOf = (t: { track_id?: number; title: string }) =>
	t.track_id ? `#${t.track_id}` : fold(t.title) || t.title;

const listed = (e: MusicAlbumEdition): Listed[] =>
	e.tracklist.map((t) => ({ key: keyOf(t), title: t.title, disc: t.disc, number: t.number }));

const stored = (tracks: Track[]): Listed[] =>
	tracks.map((t) => ({ key: `#${t.id}`, title: t.title, disc: t.disc, number: t.number }));

const labeller = (list: { disc: number }[]) => {
	const several = new Set(list.map((t) => t.disc)).size > 1;
	return (t: { disc: number; number: number }) => (several ? `${t.disc}.${t.number}` : String(t.number));
};

// today is the current edition's list, tracks what the album holds.
function compare(e: MusicAlbumEdition, today: Listed[], tracks: Track[]): Comparison {
	const before = new Map(today.map((t) => [t.key, t]));
	const list = listed(e);
	const now = new Set(list.map((t) => t.key));
	const own = new Map(tracks.map((t) => [t.id, t]));
	const label = labeller(list);
	const wasLabel = labeller(today);
	const rows = e.tracklist.map((t, i): EditionRow => {
		const was = before.get(list[i]?.key ?? "");
		return {
			label: label(t),
			title: t.title,
			time: t.duration ? trackTime(t.duration) : "",
			held: !!t.track_id && !!own.get(t.track_id)?.has_file,
			isNew: !was,
			was: was && (was.disc !== t.disc || was.number !== t.number) ? wasLabel(was) : undefined,
		};
	});
	const order = new Map(today.map((t, i) => [t.key, i]));
	const common = list.flatMap((t) => order.get(t.key) ?? []);
	const kept = rows.filter((r) => r.held).length;
	return {
		rows,
		added: list.filter((t) => !before.has(t.key)).map((t) => t.title),
		removed: today.filter((t) => !now.has(t.key)).map((t) => t.title),
		reordered: common.some((at, i) => i > 0 && at < (common[i - 1] ?? 0)),
		out: tracks.filter((t) => !now.has(`#${t.id}`)).map((t) => ({ title: t.title, held: t.has_file })),
		kept,
		files: tracks.filter((t) => t.has_file).length,
		toFind: rows.length - kept,
	};
}

// The album's own list, for the current edition while MusicBrainz is asked or
// when it no longer lists it.
export function storedComparison(tracks: Track[], unlisted: ReadonlySet<number>): Comparison {
	const list = tracks.filter((t) => !unlisted.has(t.id));
	const label = labeller(list);
	const kept = list.filter((t) => t.has_file).length;
	return {
		rows: list.map((t) => ({
			label: label(t),
			title: t.title,
			time: trackTime(t.duration),
			held: t.has_file,
			isNew: false,
		})),
		added: [],
		removed: [],
		reordered: false,
		out: tracks.filter((t) => unlisted.has(t.id)).map((t) => ({ title: t.title, held: t.has_file })),
		kept,
		files: tracks.filter((t) => t.has_file).length,
		toFind: list.length - kept,
	};
}

export type ComparedEdition = { edition: MusicAlbumEdition; current: boolean; comparison: Comparison };
export type EditionGroup = { count: string; text: string; editions: ComparedEdition[] };

const named = (titles: string[]) => (titles.length > 3 ? editionTracks(titles.length) : titles.join(", "));

function groupText(e: ComparedEdition, censoredToday: boolean): string {
	if (e.current) return i18n.edition_diff_current();
	const { added, removed, reordered } = e.comparison;
	const parts: string[] = [];
	if (added.length) parts.push(i18n.edition_diff_with({ tracks: named(added) }));
	if (removed.length) {
		const tracks = named(removed);
		parts.push(parts.length ? i18n.edition_diff_without_too({ tracks }) : i18n.edition_diff_without({ tracks }));
	}
	if (reordered) parts.push(parts.length ? i18n.edition_diff_order_too() : i18n.edition_diff_order());
	if (parts.length === 0) {
		if (e.edition.censored !== censoredToday)
			parts.push(e.edition.censored ? i18n.edition_diff_censored() : i18n.edition_diff_uncensored());
		else parts.push(i18n.edition_diff_same());
	} else if (e.edition.censored) parts.push(i18n.edition_censored());
	return parts.join(" · ");
}

// The editions by identical track list, a censored one apart from the list it
// shares: the current one's first, then those with as many tracks as a
// download holds files, then as MusicBrainz dates them.
export function groupEditions(
	editions: MusicAlbumEdition[],
	current: string,
	tracks: Track[],
	unlisted: ReadonlySet<number>,
	files?: number,
): EditionGroup[] {
	const now = editions.find((e) => e.mbid === current);
	const today = now ? listed(now) : stored(tracks.filter((t) => !unlisted.has(t.id)));
	const groups = new Map<string, ComparedEdition[]>();
	for (const e of editions) {
		const key = JSON.stringify([e.censored, listed(e).map((t) => t.key)]);
		const row = { edition: e, current: e.mbid === current, comparison: compare(e, today, tracks) };
		groups.set(key, [...(groups.get(key) ?? []), row]);
	}
	const rank = (g: ComparedEdition[]) =>
		g.some((e) => e.current) ? 0 : g[0]?.comparison.rows.length === files ? 1 : 2;
	return [...groups.values()]
		.map((g) => g.toSorted((a, b) => Number(b.current) - Number(a.current)))
		.toSorted((a, b) => rank(a) - rank(b))
		.flatMap((g) =>
			g[0]
				? {
						count: editionTracks(g[0].comparison.rows.length),
						text: groupText(g[0], now?.censored ?? false),
						editions: g,
					}
				: [],
		);
}

export function keptLine(c: Comparison): string {
	const left = c.files - c.kept;
	if (c.files === 0) return i18n.edition_no_files();
	if (c.kept === 0) return i18n.edition_kept_none();
	if (left === 0) return c.files === 1 ? i18n.edition_kept_all_one() : i18n.edition_kept_all_other({ count: c.files });
	return (left === 1 ? i18n.edition_kept_but_one : i18n.edition_kept_but_other)({ count: c.kept, total: c.files });
}

export function toFindLine(c: Comparison): string {
	if (c.toFind === 0) return i18n.edition_complete();
	return c.toFind === 1 ? i18n.edition_to_find_one() : i18n.edition_to_find_other({ count: c.toFind });
}

export const extraLine = (c: Comparison) => i18n.edition_extra({ tracks: named(c.added) });

// "08" for "08 Never Enough.flac", the whole name for a file without one.
function fileNumber(path: string): string {
	const name = path.split("/").pop() ?? path;
	return /^\d+(?:[-.]\d+)?/.exec(name)?.[0] ?? name;
}

// Why a finished download of the album waits, in one line about the edition the
// album follows now. The hold was written against the edition of its day: one
// whose expectations the album no longer has only says to check again.
export function importReason(q: QueueEntry, tracks: Track[], unlisted: ReadonlySet<number>, short = false): string {
	const reasons = q.hold_reasons ?? [];
	const list = tracks.filter((t) => !unlisted.has(t.id));
	const has = (title: string) => list.some((t) => fold(t.title) === fold(title));
	const wrong = reasons.filter(
		(r) => r.check === "track" && !!r.actual && (!r.expected || fold(r.expected) !== fold(r.actual)),
	);
	const missing = reasons.find((r) => r.check === "missing");
	if (q.album && list.length > 0) {
		const oneDisc = new Set(list.map((t) => t.disc)).size === 1;
		// The song now at the file's own number.
		const at = (r: HoldReason) => (oneDisc ? list.find((t) => t.number === Number(fileNumber(r.file))) : undefined);
		const outdated = (r: HoldReason) => {
			if (!r.expected) return has(r.actual ?? "");
			return !has(r.expected) || fold(at(r)?.title ?? "") === fold(r.actual ?? "");
		};
		if (wrong.some(outdated) || (missing?.expected && Number(missing.expected) !== list.length)) {
			return i18n.edition_import_stale();
		}
	}
	const [first] = wrong;
	if (wrong.length > 1) return i18n.edition_import_tracks({ count: wrong.length });
	if (first?.actual) {
		if (!first.expected) return i18n.edition_import_unknown({ actual: first.actual });
		const say = short ? i18n.edition_import_track_short : i18n.edition_import_track;
		return say({ number: fileNumber(first.file), actual: first.actual, expected: first.expected });
	}
	if (missing?.actual && missing.expected) {
		return i18n.edition_import_missing({ actual: missing.actual, expected: missing.expected });
	}
	return i18n.edition_import_other();
}
