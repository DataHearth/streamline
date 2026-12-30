// What a hold found, in the words of the small window: a sentence that says
// how much is wrong, then one line per thing that differs. An album's own
// findings are read from its track plan instead (HoldReview).

import { baseName } from "./hold-review.svelte";
import { tierLabel, type MusicTier, MUSIC_TIERS } from "./music-books";
import { NOUN_FILE } from "./nouns";
import { m as i18n } from "./paraglide/messages.js";
import { getLocale } from "./paraglide/runtime.js";
import type { HoldReason, QueueEntry } from "./types";

// expected reads before actual, and is empty when there is nothing to compare.
export type Finding = { label: string; expected: string; actual: string };
export type Findings = {
	title: string;
	ok: boolean;
	body?: string;
	// The one file it is all about.
	file?: string;
	rows: Finding[];
	// What was checked and is fine.
	fine?: string;
	note?: string;
};

const list = new Intl.ListFormat(getLocale(), { type: "conjunction" });
const some = (n: number, one: (p: { count: string }) => string, other: (p: { count: string }) => string) =>
	(n === 1 ? one : other)({ count: n.toLocaleString() });

const CHECK: Partial<Record<HoldReason["check"], () => string>> = {
	resolution: () => i18n.hold_resolution(),
	duration: () => i18n.hold_duration(),
	codec: () => i18n.hold_codec(),
	corrupt: () => i18n.hold_unreadable_file(),
	format: () => i18n.hold_format(),
	bitrate: () => i18n.hold_bitrate(),
	metadata: () => i18n.hold_metadata_row(),
	track: () => i18n.hold_track_title(),
	album: () => i18n.hold_album_tag(),
	tier: () => i18n.hold_quality_measured(),
};

// "83m" is the server's own spelling of minutes, and "≥" its minimum.
const minutes = (v: string) => v.replace(/^(\d+)m$/, "$1 min");
const tier = (v: string) => (MUSIC_TIERS.includes(v as MusicTier) ? tierLabel(v as MusicTier) : v);
function expectation(r: HoldReason): string {
	const value = r.expected ?? "";
	// An unreadable file is not compared with anything, whatever it says.
	if (!value || r.check === "corrupt") return "";
	const floor = value.match(/^≥\s*(.+)$/)?.[1];
	if (floor) return i18n.hold_at_least({ value: minutes(floor) });
	if (r.check === "resolution") return i18n.hold_announced({ value });
	return i18n.hold_expected({ value: r.check === "tier" ? value.split("/").map(tier).join(" / ") : value });
}
const measured = (r: HoldReason) =>
	r.check === "tier" ? tier(r.actual ?? "") : minutes(r.actual || "—");

export function holdFindings(item: QueueEntry): Findings {
	const reasons = (item.hold_reasons ?? []).filter((r) => r.check !== "always_ask");
	if (reasons.length === 0) {
		return { title: i18n.hold_nothing(), ok: true, body: i18n.hold_nothing_body(), rows: [] };
	}
	if (reasons.every((r) => r.check === "metadata")) {
		return {
			title: i18n.hold_metadata(),
			ok: false,
			body: i18n.hold_metadata_body(),
			rows: [{ label: i18n.hold_metadata_row(), expected: "", actual: i18n.hold_metadata_missing() }],
		};
	}
	if (item.artist) return packFindings(item, reasons);
	const files = [...new Set(reasons.map((r) => r.file))];
	if (item.episode && (files.length > 1 || (item.episode.episode_count ?? 1) > 1)) {
		return seasonFindings(item, reasons, files);
	}
	const only = files.length === 1 ? files[0] : undefined;
	return {
		title: item.book ? bookTitle(reasons) : some(reasons.length, i18n.hold_gaps_one, i18n.hold_gaps_other),
		ok: false,
		file: only ? baseName(only) : undefined,
		rows: reasons.map((r) => ({
			label: [CHECK[r.check]?.() ?? r.check, only ? "" : baseName(r.file)].filter(Boolean).join(" · "),
			expected: expectation(r),
			actual: measured(r),
		})),
	};
}

function bookTitle(reasons: HoldReason[]): string {
	const format = reasons.some((r) => r.check === "format");
	const bitrate = reasons.some((r) => r.check === "bitrate");
	if (format && bitrate) return i18n.hold_book_both();
	return format ? i18n.hold_book_format() : i18n.hold_book_bitrate();
}

// A season's findings are grouped by what is wrong, with the episodes it is
// wrong with: ten files that all claim 2160p are one line.
function seasonFindings(item: QueueEntry, reasons: HoldReason[], files: string[]): Findings {
	const series = item.episode?.scope === "series";
	const episode = (file: string) => {
		const m = baseName(file).match(/s(\d{1,2})[ ._-]?e(\d{1,3})/i);
		if (!m) return baseName(file);
		return series ? `S${m[1]}E${m[2]}`.toUpperCase() : String(Number(m[2]));
	};
	const groups = new Map<string, { reason: HoldReason; files: Set<string> }>();
	for (const r of reasons) {
		// Each file has its own duration and its own read error; the kind is what
		// they share.
		const alike = r.check === "duration" || r.check === "corrupt";
		const key = alike ? r.check : [r.check, r.expected, r.actual].join("\0");
		const g = groups.get(key) ?? { reason: r, files: new Set() };
		g.files.add(r.file);
		groups.set(key, g);
	}
	const total = item.episode?.episode_count ?? 0;
	const n = files.length;
	const known = total >= n && total > 1;
	return {
		title: known
			? (n === 1 ? i18n.hold_episodes_of_one : i18n.hold_episodes_of_other)({ count: n, total })
			: some(n, i18n.hold_episodes_one, i18n.hold_episodes_other),
		ok: false,
		rows: [...groups.values()].map(({ reason, files }) => {
			const label = CHECK[reason.check]?.() ?? reason.check;
			const alone = files.size === 1;
			return {
				label:
					reason.check === "corrupt" || (reason.check === "duration" && !alone)
						? label
						: i18n.hold_group({ label, expected: expectation(reason), actual: measured(reason) }),
				expected: alone ? i18n.hold_episode_list_one() : i18n.hold_episode_list_other(),
				actual: list.format([...files].map(episode)),
			};
		}),
		fine: known && total > n ? some(total - n, i18n.hold_episodes_ok_one, i18n.hold_episodes_ok_other) : undefined,
		note: i18n.hold_episodes_all(),
	};
}

// A discography is held per folder on an album or a title that clearly
// differs: each folder is a line.
function packFindings(item: QueueEntry, reasons: HoldReason[]): Findings {
	const disc = /^(cd|dis[ck]|disque)[ ._-]*\d+/i;
	const folder = (file: string) => {
		const parts = file.split("/").slice(0, -1);
		if (parts.length > 1 && disc.test(parts.at(-1) ?? "")) parts.pop();
		return parts.at(-1) ?? file;
	};
	const groups = new Map<string, HoldReason[]>();
	for (const r of reasons) {
		const key = folder(r.file);
		groups.set(key, [...(groups.get(key) ?? []), r]);
	}
	const rows = [...groups].flatMap(([name, own]) => {
		const album = own.find((r) => r.check === "album")?.expected ?? name;
		const kinds = new Map<string, HoldReason[]>();
		for (const r of own) {
			const key = r.check === "track" ? "track" : `${r.check}\0${r.actual}`;
			kinds.set(key, [...(kinds.get(key) ?? []), r]);
		}
		return [...kinds.values()].map((k) => {
			const [first] = k;
			const label = `${album} · ${NOUN_FILE.count(k.length)}`;
			if (first?.check === "album") return { label, expected: i18n.hold_pack_tagged(), actual: first.actual ?? "" };
			if (first?.check === "tier") {
				return { label, expected: i18n.hold_pack_off_profile(), actual: tier(first.actual ?? "") };
			}
			return { label, expected: "", actual: i18n.hold_pack_titles() };
		});
	});
	const fine = (item.artist?.album_count ?? 0) - groups.size;
	return {
		title: some(groups.size, i18n.hold_pack_one, i18n.hold_pack_other),
		ok: false,
		rows,
		fine: fine > 0 ? some(fine, i18n.hold_pack_ok_one, i18n.hold_pack_ok_other) : undefined,
		note: i18n.hold_pack_all(),
	};
}
