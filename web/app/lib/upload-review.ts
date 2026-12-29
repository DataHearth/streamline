import type { ReleaseFile, ReleaseFiles, ReleaseTrack } from "./music-books";
import type { HoldReason, TrackAssignment } from "./types";

// What an album upload asks before it is sent: the files the import would
// doubt, each with the track to put it on, and where every other file goes.
// The answers travel with the upload, so the import has nothing left to ask.

export type Doubt =
	| { kind: "album"; album: string }
	// No title of the album is this one, but one is nearly it.
	| { kind: "near"; onlyEmpty: boolean }
	| { kind: "none" }
	// Another file fills the track this one names.
	| { kind: "crowded"; track: ReleaseTrack; by: string }
	| { kind: "title"; title: string; track: string };

export type DoubtfulFile = {
	path: string;
	size: number;
	doubts: Doubt[];
	// The tracks it can go on, and the one it is on; none leaves the file out.
	options: ReleaseTrack[];
	track?: ReleaseTrack;
};

export type AlbumReview = {
	files: DoubtfulFile[];
	// Files in doubt only for being tagged as another album, as a whole release
	// of another edition is: one answer covers them all.
	tagged: { album: string; count: number }[];
	recognised: { path: string; size: number; track: ReleaseTrack }[];
	// Files whose track keeps the one it holds. They are not sent.
	kept: number;
	empty: ReleaseTrack[];
	alwaysAsk: boolean;
	assignments: TrackAssignment[];
	// Sending settles a doubt, rather than leaving the doubtful files out.
	confirms: boolean;
};

const baseName = (path: string) => path.split("/").pop() || path;

export function trackNumber(t: ReleaseTrack, tracks: ReleaseTrack[]): string {
	const n = String(t.number).padStart(2, "0");
	return tracks.some((o) => o.disc > 1) ? `${t.disc}·${n}` : n;
}

// picked is the track id chosen by hand per path, 0 for a file left out; a
// file absent from it takes its suggestion. A track holds one file: a choice by
// hand wins over a suggestion, and over the recognised file it takes the track
// from.
export function reviewAlbum(preview: ReleaseFiles, replacing: boolean, picked: Record<string, number>): AlbumReview {
	const tracks = new Map(preview.tracks.map((t) => [t.id, t]));
	const reasons = new Map<string, HoldReason[]>();
	for (const r of preview.verdict?.reasons ?? []) if (r.file) reasons.set(r.file, [...(reasons.get(r.file) ?? []), r]);

	// Files come in the import's order: the first on a track is the one it takes.
	const first = new Map<number, string>();
	for (const f of preview.files) if (f.track_id && !first.has(f.track_id)) first.set(f.track_id, f.path);

	const taggedAs = new Map<string, number>();
	const onlyAlbum = (path: string) => {
		const own = reasons.get(path);
		return own?.length === 1 && own[0]?.check === "album" ? (own[0].actual ?? "") : undefined;
	};
	for (const f of preview.files) {
		const album = onlyAlbum(f.path);
		if (album !== undefined) taggedAs.set(album, (taggedAs.get(album) ?? 0) + 1);
	}
	const tagged = [...taggedAs].filter(([, count]) => count > 1).map(([album, count]) => ({ album, count }));
	const groups = new Set(tagged.map((t) => t.album));

	const placed: { file: ReleaseFile; track: ReleaseTrack }[] = [];
	const doubtful: ReleaseFile[] = [];
	let kept = 0;
	for (const f of preview.files) {
		const album = onlyAlbum(f.path);
		if (reasons.has(f.path) && !(album !== undefined && groups.has(album))) {
			doubtful.push(f);
			continue;
		}
		const track = f.track_id ? tracks.get(f.track_id) : undefined;
		if (!track) continue;
		if (track.has_file && !replacing) kept++;
		else placed.push({ file: f, track });
	}
	const filled = new Set(placed.map((p) => p.track.id));
	const free = preview.tracks.filter((t) => !filled.has(t.id) && (replacing || !t.has_file));

	const contested = (f: ReleaseFile) => (f.track_id && first.get(f.track_id) !== f.path ? tracks.get(f.track_id) : undefined);
	const optionsOf = (f: ReleaseFile) => {
		const own = contested(f);
		return own && !free.includes(own) ? preview.tracks.filter((t) => t === own || free.includes(t)) : free;
	};
	const on = new Map<string, ReleaseTrack>();
	const used = new Set<number>();
	const take = (f: ReleaseFile, id: number | undefined) => {
		const track = optionsOf(f).find((t) => t.id === id);
		if (!track || used.has(track.id)) return;
		used.add(track.id);
		on.set(f.path, track);
	};
	for (const f of doubtful) if (f.path in picked) take(f, picked[f.path]);
	for (const f of doubtful) if (!(f.path in picked)) take(f, f.suggested_track_id);

	const explain = (f: ReleaseFile, r: HoldReason): Doubt => {
		const crowd = contested(f);
		if (r.check === "album") return { kind: "album", album: r.actual ?? "" };
		if (crowd) return { kind: "crowded", track: crowd, by: baseName(first.get(crowd.id) ?? "") };
		if (r.expected) return { kind: "title", title: r.actual ?? "", track: r.expected };
		return f.suggested_track_id ? { kind: "near", onlyEmpty: free.length === 1 } : { kind: "none" };
	};
	const files = doubtful.map((f) => ({
		path: f.path,
		size: f.size,
		doubts: (reasons.get(f.path) ?? []).map((r) => explain(f, r)),
		options: optionsOf(f),
		track: on.get(f.path),
	}));

	const recognised = placed
		.filter((p) => !used.has(p.track.id))
		.map((p) => ({ path: p.file.path, size: p.file.size, track: p.track }))
		.sort((a, b) => a.track.disc - b.track.disc || a.track.number - b.track.number);
	const assignments = [
		...recognised.map((r) => ({ file: r.path, track_id: r.track.id })),
		...[...on].map(([file, track]) => ({ file, track_id: track.id })),
	];
	const assigned = new Set(assignments.map((a) => a.track_id));
	return {
		files,
		tagged,
		recognised,
		kept,
		empty: preview.tracks.filter((t) => t.monitored && !t.has_file && !assigned.has(t.id)),
		alwaysAsk: !!preview.verdict?.reasons.some((r) => r.check === "always_ask"),
		assignments,
		confirms: on.size > 0 || tagged.length > 0,
	};
}
