// The review of a held music download: which file goes on which track, or, for
// a discography, which folder on which album. The server proposes a placement;
// this class holds what the reviewer changes about it and reads both back as
// rows, groups and counts.

import { formatBytes } from "./format";
import { m as i18n } from "./paraglide/messages.js";
import { getLocale } from "./paraglide/runtime.js";
import type { FolderPlan, HoldAssignments, TrackPlan } from "./types";

// A track, or an album of a discography.
export type Slot = {
	id: number;
	disc: number;
	// "05", or an album's year; empty when an album has none.
	number: string;
	title: string;
	// The library already holds a file for it.
	held: boolean;
	heldQuality?: string;
	// Not asked for: a track cut from the album, an album the download is not
	// for. Left empty, it is not missing.
	cut: boolean;
};

// A file, or a folder of a discography.
export type Piece = {
	id: string;
	name: string;
	size: string;
	quality?: string;
	outOfProfile: boolean;
	otherAlbum?: string;
	match?: "title" | "near" | "number" | "script";
	// The slot it names while another piece fills it.
	twin?: number;
	aside?: "unmonitored" | "version";
	asideSlot?: number;
};

export type SlotRow = {
	slot: Slot;
	piece: Piece | null;
	state: "sure" | "doubt" | "empty" | "kept" | "cut";
	note: string;
	noteDoubt: boolean;
	canReplace: boolean;
	canRemove: boolean;
};

export type AsideFile = { piece: Piece; note: string; twinOf: Slot | null };
export type AsideGroup = {
	key: "twins" | "aside";
	title: string;
	hint: string;
	files: AsideFile[];
};

export type ReviewBanner = { title: string; body: string; order?: boolean };

const plural = (
	n: number,
	one: (p: { count: string }) => string,
	other: (p: { count: string }) => string,
) => (n === 1 ? one : other)({ count: n.toLocaleString() });

const pad2 = (n: number) => String(n).padStart(2, "0");
export const baseName = (path: string) => path.split("/").pop() || path;

export class HoldReview {
	readonly folders: boolean;
	readonly slots: Slot[];
	readonly pieces: Piece[];
	readonly multiDisc: boolean;
	readonly artist: string;
	readonly #profile: TrackPlan["profile"];
	readonly #bySlot = new Map<number, Slot>();
	readonly #byPiece = new Map<string, Piece>();
	readonly #start = new Map<number, string>();
	readonly #startReplace = new Set<number>();

	// Slot id to the piece on it.
	#on = $state.raw<ReadonlyMap<number, string>>(new Map());
	// Slots a person settled, whose doubt is therefore answered.
	#touched = $state.raw<ReadonlySet<number>>(new Set());
	// Held slots whose library file gives way.
	#replace = $state.raw<ReadonlySet<number>>(new Set());
	// The slot a piece names: the plan's twins, and those a person displaced.
	#names = $state.raw<ReadonlyMap<string, number>>(new Map());
	// The piece picked in the aside list, waiting for its slot.
	picked = $state<string | null>(null);
	// The slot tapped in the list, waiting for its piece.
	choosing = $state<number | null>(null);

	constructor(folders: boolean, slots: Slot[], pieces: Piece[], artist: string, profile?: TrackPlan["profile"]) {
		this.folders = folders;
		this.slots = slots;
		this.pieces = pieces;
		this.artist = artist;
		this.#profile = profile;
		this.multiDisc = slots.some((s) => s.disc !== slots[0]?.disc);
		for (const s of slots) this.#bySlot.set(s.id, s);
		for (const p of pieces) this.#byPiece.set(p.id, p);
	}

	static ofTracks(plan: TrackPlan): HoldReview {
		const slots = plan.tracks.map((t) => ({
			id: t.id,
			disc: t.disc,
			number: pad2(t.position),
			title: t.title,
			held: t.has_file,
			heldQuality: t.quality,
			cut: !t.monitored,
		}));
		const pieces = plan.files.map((f) => ({
			id: f.file,
			name: baseName(f.file),
			size: formatBytes(f.size),
			quality: f.quality,
			outOfProfile: f.out_of_profile,
			otherAlbum: f.other_album,
			match: f.match,
			twin: f.aside === "duplicate" ? f.aside_track_id : undefined,
			aside: f.aside === "duplicate" ? undefined : f.aside,
			asideSlot: f.aside_track_id,
		}));
		const r = new HoldReview(false, slots, pieces, "", plan.profile);
		for (const f of plan.files) {
			if (!f.track_id) continue;
			r.#start.set(f.track_id, f.file);
			if (f.replaces) r.#startReplace.add(f.track_id);
		}
		r.#begin();
		return r;
	}

	static ofFolders(plan: FolderPlan, artist: string): HoldReview {
		const slots = plan.albums
			.toSorted((a, b) => Number(b.wanted) - Number(a.wanted) || (a.year ?? 9999) - (b.year ?? 9999))
			.map((a) => ({
				id: a.id,
				disc: a.wanted ? 0 : 1,
				number: a.year ? String(a.year) : "",
				title: a.title,
				held: false,
				cut: !a.wanted,
			}));
		const wanted = new Set(plan.albums.filter((a) => a.wanted).map((a) => a.id));
		const pieces = plan.folders.map((f) => ({
			id: f.folder,
			name: baseName(f.folder),
			size: plural(f.files, i18n.noun_file_one, i18n.noun_file_other),
			outOfProfile: false,
			match: "title" as const,
			twin: f.aside_album_id && wanted.has(f.aside_album_id) ? f.aside_album_id : undefined,
			aside: f.aside_album_id && !wanted.has(f.aside_album_id) ? ("unmonitored" as const) : undefined,
			asideSlot: f.aside_album_id,
		}));
		const r = new HoldReview(true, slots, pieces, artist);
		for (const f of plan.folders) if (f.album_id) r.#start.set(f.album_id, f.folder);
		r.#begin();
		return r;
	}

	#begin() {
		this.#on = new Map(this.#start);
		this.#replace = new Set(this.#startReplace);
		this.#names = new Map(this.pieces.flatMap((p) => (p.twin ? [[p.id, p.twin] as const] : [])));
	}

	// "05 · Dr. Stein", "2-09 · Run Like Hell", "1988 · Keeper…".
	label(s: Slot): string {
		return s.number ? `${this.trackNumber(s)} · ${s.title}` : s.title;
	}
	trackNumber(s: Slot): string {
		return !this.folders && this.multiDisc ? `${s.disc}-${s.number}` : s.number;
	}

	pieceOn(slot: number): Piece | null {
		return this.#byPiece.get(this.#on.get(slot) ?? "") ?? null;
	}
	slotOf(piece: string): Slot | null {
		for (const [slot, p] of this.#on) if (p === piece) return this.#bySlot.get(slot) ?? null;
		return null;
	}

	#aside = $derived.by(() => {
		const placed = new Set(this.#on.values());
		return this.pieces.filter((p) => !placed.has(p.id));
	});
	// The aside pieces naming a slot another piece fills.
	#twins = $derived(
		this.#aside.filter((p) => {
			const slot = this.#names.get(p.id);
			return slot !== undefined && this.#on.has(slot);
		}),
	);
	// The album most files are tagged with, when it is not the one held.
	#tagged = $derived.by(() => {
		const counts = new Map<string, number>();
		for (const p of this.pieces) if (p.otherAlbum) counts.set(p.otherAlbum, (counts.get(p.otherAlbum) ?? 0) + 1);
		const [album, n] = [...counts].sort((a, b) => b[1] - a[1])[0] ?? ["", 0];
		return n * 2 > this.pieces.length ? album : "";
	});
	// How the files placed by their number are told apart from the rest: said
	// once above the list when there are many, on each row otherwise.
	#byNumber = $derived.by(() => {
		const n = this.pieces.filter((p) => p.match === "number" || p.match === "script");
		if (n.length < 3) return null;
		return n.some((p) => p.match === "script") ? ("script" as const) : ("number" as const);
	});
	// Every placed file is out of the profile: the banner says it for all.
	#allOut = $derived.by(() => {
		const placed = [...this.#on.values()].map((id) => this.#byPiece.get(id));
		return placed.length > 0 && placed.every((p) => p?.outOfProfile);
	});

	rows = $derived.by(() => this.slots.map((s) => this.#row(s)));

	#row(slot: Slot): SlotRow {
		const piece = this.pieceOn(slot.id);
		const row = { slot, piece, note: "", noteDoubt: false, canReplace: false, canRemove: false };
		if (slot.held && !(piece && this.#replace.has(slot.id))) {
			return { ...row, state: "kept", canReplace: !!piece, note: piece ? i18n.hold_ignored() : "" };
		}
		if (!piece) return { ...row, state: slot.cut ? "cut" : "empty" };

		const doubt = this.#touched.has(slot.id) ? null : this.#doubt(slot, piece);
		const replaces = slot.held
			? slot.heldQuality
				? i18n.hold_will_replace({ quality: slot.heldQuality })
				: i18n.hold_will_replace_any()
			: "";
		return {
			...row,
			state: doubt === null ? "sure" : "doubt",
			note: doubt || replaces,
			noteDoubt: !!doubt,
			canRemove: true,
		};
	}

	// What to look at on a placed file, null when nothing; "" is a doubt the
	// banner above the list already words.
	#doubt(slot: Slot, piece: Piece): string | null {
		const twins = this.#twins.filter((p) => this.#names.get(p.id) === slot.id).length;
		if (twins > 0) {
			const count = twins + 1;
			return this.folders ? i18n.hold_crowded_folder({ count }) : i18n.hold_crowded_file({ count });
		}
		if (piece.match === "near") return i18n.hold_near();
		if (piece.otherAlbum && piece.otherAlbum !== this.#tagged) {
			return i18n.hold_tagged({ album: piece.otherAlbum });
		}
		if (piece.outOfProfile && !this.#allOut) {
			return i18n.hold_off_profile({ quality: piece.quality ?? "" });
		}
		if (piece.match === "number" || piece.match === "script") {
			return this.#byNumber ? "" : i18n.hold_by_number();
		}
		return null;
	}

	sections = $derived.by(() => {
		const out: { key: number; rows: SlotRow[]; filled: number; sure: boolean }[] = [];
		for (const row of this.rows) {
			let s = out.at(-1);
			if (!s || s.key !== row.slot.disc) {
				s = { key: row.slot.disc, rows: [], filled: 0, sure: true };
				out.push(s);
			}
			s.rows.push(row);
			if (row.state !== "empty" && row.state !== "cut") s.filled++;
			if (row.state !== "sure") s.sure = false;
		}
		return out;
	});

	#count(...states: SlotRow["state"][]) {
		return this.rows.filter((r) => states.includes(r.state)).length;
	}
	// What an import would take.
	importing = $derived(this.#count("sure", "doubt"));
	kept = $derived(this.#count("kept"));
	missing = $derived(this.#count("empty"));
	total = $derived.by(() => this.slots.length - this.#count("cut"));
	filled = $derived(this.importing + this.kept);
	asideCount = $derived(this.#aside.length);

	groups = $derived.by<AsideGroup[]>(() => {
		const twins = new Set(this.#twins);
		const others = this.#aside.filter((p) => !twins.has(p));
		const out: AsideGroup[] = [];
		if (twins.size > 0) {
			out.push({
				key: "twins",
				title: this.folders
					? plural(twins.size, i18n.hold_dup_folders_one, i18n.hold_dup_folders_other)
					: plural(twins.size, i18n.hold_dup_files_one, i18n.hold_dup_files_other),
				hint: this.folders ? i18n.hold_dup_folders_hint() : i18n.hold_dup_files_hint(),
				files: [...twins].map((piece) => {
					const slot = this.#bySlot.get(this.#names.get(piece.id) ?? 0) ?? null;
					return { piece, twinOf: slot, note: slot ? i18n.hold_also_for({ title: this.label(slot) }) : "" };
				}),
			});
		}
		if (others.length > 0) {
			out.push({
				key: "aside",
				title: this.folders
					? plural(others.length, i18n.hold_aside_folders_one, i18n.hold_aside_folders_other)
					: plural(others.length, i18n.hold_aside_files_one, i18n.hold_aside_files_other),
				hint: this.#asideHint(others),
				files: others.map((piece) => ({ piece, twinOf: null, note: this.#asideNote(piece) })),
			});
		}
		return out;
	});

	#asideNote(p: Piece): string {
		const slot = this.#bySlot.get(p.asideSlot ?? 0);
		if (slot && p.aside === "version") return i18n.hold_version_of({ track: this.trackNumber(slot) });
		if (slot && p.aside === "unmonitored") {
			return this.folders
				? i18n.hold_for_not_asked({ title: slot.title })
				: i18n.hold_for_unmonitored({ track: this.trackNumber(slot) });
		}
		return p.otherAlbum && p.otherAlbum !== this.#tagged ? i18n.hold_tagged({ album: p.otherAlbum }) : "";
	}

	#asideHint(others: Piece[]): string {
		if (this.picked) return this.folders ? i18n.hold_pick_album() : i18n.hold_pick_track();
		if (this.#tagged && others.length > 1 && others.every((p) => p.otherAlbum)) {
			return i18n.hold_aside_tagged_hint();
		}
		// Why they are here is only true of files that name nothing: one taken off
		// its track by hand, or known for another version, says so itself.
		if (others.some((p) => p.match !== undefined && this.#wasPlaced(p)) || others.some((p) => p.aside || p.otherAlbum)) {
			return this.folders ? i18n.hold_aside_plain_folder_hint() : i18n.hold_aside_plain_hint();
		}
		if (this.folders) {
			return (others.length === 1 ? i18n.hold_aside_folders_hint_one : i18n.hold_aside_folders_hint_other)({
				artist: this.artist,
			});
		}
		return others.length === 1 ? i18n.hold_aside_files_hint_one() : i18n.hold_aside_files_hint_other();
	}
	#wasPlaced(p: Piece) {
		return [...this.#start.values()].includes(p.id);
	}

	// Files and tracks can be paired in order: nothing was recognised, and there
	// are as many of one as of the other.
	#pairable = $derived.by(
		() =>
			!this.folders &&
			this.#start.size === 0 &&
			!this.#tagged &&
			this.pieces.length > 1 &&
			this.pieces.length === this.slots.length,
	);

	banners = $derived.by<ReviewBanner[]>(() => {
		const out: ReviewBanner[] = [];
		if (this.#tagged) {
			out.push({ title: i18n.hold_banner_tagged({ album: this.#tagged }), body: i18n.hold_banner_tagged_body() });
		}
		if (this.#byNumber === "script") {
			out.push({ title: i18n.hold_banner_script(), body: i18n.hold_banner_script_body() });
		} else if (this.#byNumber === "number") {
			out.push({ title: i18n.hold_banner_number(), body: i18n.hold_banner_number_body() });
		}
		if (this.#pairable && this.#on.size === 0) {
			out.push({
				title: i18n.hold_banner_unknown(),
				body: i18n.hold_banner_unknown_body({ count: this.pieces.length }),
				order: true,
			});
		}
		const met = this.slots.filter((s) => s.held && this.#start.has(s.id) && !this.#startReplace.has(s.id)).length;
		if (met > 0) {
			out.push({
				title: plural(met, i18n.hold_banner_have_one, i18n.hold_banner_have_other),
				body: met === 1 ? i18n.hold_banner_have_body_one() : i18n.hold_banner_have_body_other(),
			});
		}
		const quality = this.qualityBanner;
		if (quality) out.push({ title: quality.title, body: `${quality.body} ${i18n.hold_quality_anyway()}`.trim() });
		return out;
	});

	// The files an import would take although the profile refuses their quality.
	qualityBanner = $derived.by<{ title: string; body: string } | null>(() => {
		const out = this.rows.filter((r) => r.piece?.outOfProfile && r.state !== "kept").map((r) => r.piece as Piece);
		if (out.length === 0) return null;
		const labels = new Set(out.map((p) => p.quality));
		const [quality] = labels;
		const title =
			labels.size === 1 && quality
				? (out.length === 1 ? i18n.hold_banner_quality_one : i18n.hold_banner_quality_other)({
						count: out.length,
						quality,
					})
				: i18n.hold_banner_quality_mixed({ count: out.length });
		return { title, body: this.profileLine };
	});
	get profileLine(): string {
		return this.#profile
			? i18n.hold_quality_body({ profile: this.#profile.name, tiers: tierList(this.#profile.tiers) })
			: "";
	}
	get acceptedTiers(): string {
		return tierList(this.#profile?.tiers ?? []);
	}

	status = $derived.by<{ text: string; missing: boolean }>(() => {
		if (this.filled === 0) return { text: i18n.hold_status_none(), missing: false };
		if (this.missing > 0) {
			const empty = this.folders
				? plural(this.missing, i18n.hold_status_empty_albums_one, i18n.hold_status_empty_albums_other)
				: plural(this.missing, i18n.hold_status_empty_one, i18n.hold_status_empty_other);
			const text = this.kept > 0 ? i18n.hold_status_here({ empty, count: this.kept }) : empty;
			return { text, missing: true };
		}
		return { text: this.folders ? i18n.hold_status_folders() : i18n.hold_status_complete(), missing: false };
	});

	importLabel = $derived.by(() => {
		const n = this.importing;
		if (n === 0) return i18n.hold_import();
		return this.folders
			? plural(n, i18n.hold_import_folders_one, i18n.hold_import_folders_other)
			: plural(n, i18n.hold_import_files_one, i18n.hold_import_files_other);
	});

	// Pieces a person put where they are.
	placedByHand = $derived([...this.#on].filter(([slot, piece]) => this.#start.get(slot) !== piece).length);
	changed = $derived(
		this.placedByHand > 0 ||
			this.#on.size !== this.#start.size ||
			[...this.#replace].some((s) => !this.#startReplace.has(s)),
	);

	place(piece: string, slot: number) {
		const on = new Map(this.#on);
		for (const [s, p] of on) if (p === piece) on.delete(s);
		const displaced = on.get(slot);
		if (displaced) this.#names = new Map(this.#names).set(displaced, slot);
		on.set(slot, piece);
		this.#on = on;
		this.#touched = new Set(this.#touched).add(slot);
		// Placing a file on a track that holds one is asking for it to be replaced.
		this.#replace = new Set(this.#replace).add(slot);
		this.picked = null;
		this.choosing = null;
	}
	remove(slot: number) {
		const on = new Map(this.#on);
		on.delete(slot);
		this.#on = on;
		this.choosing = null;
	}
	replaceHeld(slot: number) {
		this.#replace = new Set(this.#replace).add(slot);
	}
	placeInOrder() {
		this.#on = new Map(this.slots.map((s, i) => [s.id, this.pieces[i]?.id ?? ""]));
		this.picked = null;
	}

	assignments(): HoldAssignments {
		const taken = this.rows.filter((r) => r.piece && r.state !== "kept");
		if (this.folders) {
			return {
				folder_assignments: taken.map((r) => ({ folder: r.piece?.id ?? "", album_id: r.slot.id })),
			};
		}
		return {
			track_assignments: taken.map((r) => ({ file: r.piece?.id ?? "", track_id: r.slot.id })),
			replace_tracks: taken.filter((r) => r.slot.held).map((r) => r.slot.id),
		};
	}
}

const TIER_NAMES: Record<string, () => string> = {
	hires: () => i18n.hold_tier_hires(),
	lossless: () => "FLAC",
	high: () => "MP3 320",
	standard: () => "MP3 192",
	low: () => "MP3 128",
};
const list = new Intl.ListFormat(getLocale(), { type: "conjunction" });

// The formats a profile's tiers stand for, best last: "FLAC and 24-bit FLAC".
export function tierList(tiers: readonly string[]): string {
	return list.format(tiers.toReversed().map((t) => TIER_NAMES[t]?.() ?? t));
}
