<script lang="ts">
	import { Check, CircleAlert, CircleCheck, CircleHelp, CircleX, LoaderCircle, X } from "@lucide/svelte";
	import { errorText } from "@lib/api";
	import { twMerge } from "tailwind-merge";
	import { formatBytes } from "@lib/format";
	import type { DiscographyFiles, ReleaseFiles } from "@lib/music-books";
	import type { HoldReason, PackFiles } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// A list of files read against the scope: an album's tracks, a season's or
	// show's episodes, or an artist's albums. What the files are (a release's
	// torrent, or what is about to be uploaded) is the caller's business: it
	// fetches, this draws. The upload variant words the pack case for albums
	// that are not waiting on anything and drops the torrent from the wording.
	let {
		raw,
		kind,
		pending = false,
		error = null,
		variant = "release",
		namesOnly = false,
	}: {
		raw?: ReleaseFiles | PackFiles | DiscographyFiles;
		kind: "tracks" | "episodes" | "discography";
		pending?: boolean;
		error?: unknown;
		variant?: "release" | "upload";
		// An upload whose tags this browser could not read.
		namesOnly?: boolean;
	} = $props();
	const upload = $derived(variant === "upload");
	// Doubts drawn from the names alone are not the import's: it reads the tags.
	const verdict = $derived.by(() => {
		const v = raw && "verdict" in raw ? raw.verdict : undefined;
		return namesOnly && v?.outcome === "review" ? undefined : v;
	});
	// A name that names no track proves nothing: the import reads the tags. An
	// episode has only its name, for the import too.
	const guess = $derived(kind === "tracks" && (!upload || namesOnly));

	// Every answer, folded to one of two shapes. "missing" is what a grab
	// without replace_existing is for: a monitored track with no file, an episode still
	// wanted and aired (one with no file that has not aired yet is not missing).
	// A pack is two levels: the albums the grab links, each with its missing
	// tracks, and the folders the import will skip.
	type Item = { id: number; label: string; title: string; missing: boolean; in: boolean };
	type PackAlbum = { id: number; title: string; in: boolean; missing: number; covered: number };
	type PanelFile = { path: string; size: number; matched: boolean };
	type Folded =
		| { pack: false; items: Item[]; files: PanelFile[] }
		| { pack: true; albums: PackAlbum[]; skipped: { path: string; known: boolean }[]; files: PanelFile[] };

	const pad = (n: number) => String(n).padStart(2, "0");
	function fold(raw: ReleaseFiles | PackFiles | DiscographyFiles): Folded {
		if ("folders" in raw) {
			return {
				pack: true,
				// What the pack fills first, then by year, oldest first.
				albums: [...raw.albums]
					.sort((a, b) => Number(b.in_release) - Number(a.in_release) || (a.year ?? 0) - (b.year ?? 0))
					.map((a) => {
					const gaps = a.tracks.filter((t) => t.monitored && !t.has_file);
					return {
						id: a.id,
						title: a.year ? `${a.title} · ${a.year}` : a.title,
						in: a.in_release,
						missing: gaps.length,
						covered: gaps.filter((t) => t.in_release).length,
					};
				}),
				skipped: raw.folders.filter((f) => !f.waiting).map((f) => ({ path: f.path, known: !!f.album_id })),
				files: raw.files.map((f) => ({ path: f.path, size: f.size, matched: !!f.album_id })),
			};
		}
		if ("tracks" in raw) {
			const multiDisc = raw.tracks.some((t) => t.disc > 1);
			return {
				pack: false,
				items: raw.tracks.map((t) => ({
					id: t.id,
					label: (multiDisc ? `${t.disc}·` : "") + pad(t.number),
					title: t.title,
					missing: t.monitored && !t.has_file,
					in: t.in_release,
				})),
				files: raw.files.map((f) => ({ path: f.path, size: f.size, matched: !!f.track_id })),
			};
		}
		return {
			pack: false,
			items: raw.episodes.map((e) => ({
				id: e.id,
				label: `S${pad(e.season)}E${pad(e.number)}`,
				title: e.title,
				missing: e.wanted,
				in: e.in_release,
			})),
			files: raw.files.map((f) => ({ path: f.path, size: f.size, matched: !!f.episode_id })),
		};
	}

	const data = $derived(raw ? fold(raw) : undefined);

	const GUESSES = {
		allOne: i18n.release_files_named_all_one,
		allOther: i18n.release_files_named_all_other,
		some: i18n.release_files_named_some,
		noneOne: i18n.release_files_named_none_one,
		noneOther: i18n.release_files_named_none_other,
	};
	const TEXT = {
		tracks: {
			all: i18n.release_files_tracks,
			allOne: i18n.release_files_missing_all_one,
			allOther: i18n.release_files_missing_all_other,
			some: i18n.release_files_missing_some,
			noneOne: i18n.release_files_missing_none_one,
			noneOther: i18n.release_files_missing_none_other,
			heading: i18n.release_files_missing_heading,
			hint: i18n.release_files_hint,
		},
		episodes: {
			all: i18n.release_files_episodes,
			allOne: i18n.release_files_ep_missing_all_one,
			allOther: i18n.release_files_ep_missing_all_other,
			some: i18n.release_files_ep_missing_some,
			noneOne: i18n.release_files_ep_missing_none_one,
			noneOther: i18n.release_files_ep_missing_none_other,
			heading: i18n.release_files_ep_missing_heading,
			hint: i18n.release_files_ep_hint,
		},
	};
	let text = $derived({ ...TEXT[kind === "discography" ? "tracks" : kind], ...(guess ? GUESSES : {}) });

	let items = $derived(data && !data.pack ? data.items : []);
	let missing = $derived(items.filter((t) => t.missing));
	let covered = $derived(missing.filter((t) => t.in).length);
	let inRelease = $derived(items.filter((t) => t.in).length);

	type Tone = "good" | "part" | "none";
	let tone = $derived.by<Tone>(() => {
		if (missing.length === 0) return inRelease === items.length ? "good" : "part";
		if (covered === missing.length) return "good";
		return covered > 0 || guess ? "part" : "none";
	});
	let packAll = $derived(data?.pack ? data.albums : []);
	// An upload is rarely the whole discography: an album it leaves out is no
	// fault, and every other album of the artist marked as one buries what matched.
	let packAlbums = $derived(upload ? packAll.filter((a) => a.in) : packAll);
	let packSkipped = $derived(data?.pack ? data.skipped : []);
	let packCovered = $derived(packAll.filter((a) => a.in).length);
	let packTone = $derived<Tone>(
		upload
			? packCovered === 0
				? "none"
				: packSkipped.length > 0
					? "part"
					: "good"
			: packAll.length === 0 || packCovered === 0
				? "none"
				: packCovered === packAll.length
					? "good"
					: "part",
	);
	let packSummary = $derived.by(() => {
		const count = packAll.length;
		if (upload)
			return packCovered === 0
				? i18n.upload_pack_none()
				: i18n.upload_pack_some({ covered: packCovered, count });
		if (count === 0) return i18n.release_files_pack_none();
		if (packCovered === count)
			return (count === 1 ? i18n.release_files_pack_all_one : i18n.release_files_pack_all_other)({ count });
		if (packCovered > 0) return i18n.release_files_pack_some({ covered: packCovered, count });
		return (count === 1 ? i18n.release_files_pack_zero_one : i18n.release_files_pack_zero_other)({ count });
	});

	let summary = $derived.by(() => {
		const count = missing.length;
		if (count === 0) return text.all({ covered: inRelease, count: items.length });
		if (covered === count) return (count === 1 ? text.allOne : text.allOther)({ count });
		if (covered > 0) return text.some({ covered, count });
		return (count === 1 ? text.noneOne : text.noneOther)({ count });
	});
	const base = (path: string) => path.split("/").pop() || path;
	// Two files on one track read like a title that contradicts it, but for the
	// track the preview puts both on.
	const crowded = $derived.by(() => {
		const seen = new Map<number, number>();
		if (raw && "tracks" in raw) for (const f of raw.files) if (f.track_id) seen.set(f.track_id, (seen.get(f.track_id) ?? 0) + 1);
		return new Set(raw && "tracks" in raw ? raw.files.filter((f) => f.track_id && (seen.get(f.track_id) ?? 0) > 1).map((f) => f.path) : []);
	});
	function explain(r: HoldReason): string {
		const expected = r.expected ?? "";
		const actual = r.actual ?? "";
		switch (r.check) {
			case "album":
				return i18n.upload_reason_album({ album: actual });
			case "folder":
				return i18n.upload_reason_folder({ album: expected });
			case "missing":
				return i18n.upload_reason_missing({ covered: actual, count: expected });
			case "always_ask":
				return i18n.upload_reason_always_ask();
			default:
				if (!expected) return i18n.upload_reason_no_track();
				if (crowded.has(r.file)) return i18n.upload_reason_crowded({ track: expected });
				return i18n.upload_reason_title({ title: actual, track: expected });
		}
	}

	const VERDICT_TONE = { import: "good", review: "part", nothing: "none" } as const;
	const verdictTone = $derived<Tone | undefined>(verdict && VERDICT_TONE[verdict.outcome]);
	const TONE: Record<Tone, string> = {
		good: "text-status-available",
		part: "text-status-wanted",
		none: "text-status-failed",
	};
</script>

<div class="rounded-md border border-border bg-bg-base px-3 py-2.5 text-[12px]">
	{#if pending}
		<p class="flex items-center gap-2 text-fg-subtle">
			<LoaderCircle size={13} class="animate-spin" aria-hidden="true" />
			{i18n.release_files_loading()}
		</p>
	{:else if error}
		<p class="flex items-start gap-2 text-fg-muted">
			<CircleAlert size={13} class="mt-px shrink-0 text-fg-subtle" aria-hidden="true" />
			{errorText(error)}
		</p>
	{:else if !data}
		<!-- nothing read yet -->
	{:else if data.pack}
		{@render headline(verdictTone && verdictTone !== "good" ? verdictTone : packTone, packSummary)}
		{@render decision()}
		{#if packAlbums.length > 0}
			<div class="mt-2.5 eyebrow text-[9.5px] text-fg-subtle">
				{upload ? i18n.upload_pack_heading() : i18n.release_files_pack_heading()}
			</div>
			<ul class="mt-1 flex max-h-56 flex-col gap-0.5 overflow-y-auto overscroll-contain">
				{#each packAlbums as a (a.id)}
					<li class="flex items-center gap-2">
						{#if a.in}
							<Check size={13} class="shrink-0 text-status-available" aria-label={i18n.release_files_track_in()} />
						{:else}
							<X size={13} class="shrink-0 text-status-failed" aria-label={i18n.release_files_track_out()} />
						{/if}
						<span class={twMerge("min-w-0 flex-1 truncate", a.in ? "text-fg" : "text-fg-subtle")}>{a.title}</span>
						<span class="shrink-0 font-mono text-[10.5px] tabular text-fg-subtle">
							{a.in
								? a.missing > 0
									? i18n.release_files_pack_tracks({ covered: a.covered, count: a.missing })
									: ""
								: upload
									? i18n.upload_pack_absent()
									: i18n.release_files_pack_absent()}
						</span>
					</li>
				{/each}
			</ul>
		{/if}
		{#if packSkipped.length > 0}
			<div class="mt-2.5 eyebrow text-[9.5px] text-fg-subtle">
				{upload ? i18n.upload_pack_skipped_heading() : i18n.release_files_pack_skipped_heading()}
			</div>
			<ul class="mt-1 flex max-h-40 flex-col gap-0.5 overflow-y-auto overscroll-contain">
				{#each packSkipped as f (f.path)}
					<li class="min-w-0 text-fg-subtle">
						<span class="break-all font-mono text-[11px]">{f.path}</span>
						<span class="text-[11px] text-fg-subtle">
							· {f.known && !upload ? i18n.release_files_pack_skip_done() : i18n.release_files_pack_skip_unknown()}
						</span>
					</li>
				{/each}
			</ul>
		{/if}
		{@render fileList(data.files)}
		<p class="mt-2 text-[11px] text-fg-subtle">
			{namesOnly ? i18n.upload_hint_names() : upload ? i18n.upload_pack_hint() : i18n.release_files_pack_hint()}
		</p>
	{:else}
		{#if !(upload && items.length === 0)}
			{@render headline(verdictTone ?? tone, summary)}
		{/if}
		{@render decision()}
		{#if missing.length > 0}
			<div class="mt-2.5 eyebrow text-[9.5px] text-fg-subtle">
				{text.heading()}
			</div>
			<ul class="mt-1 flex max-h-56 flex-col gap-0.5 overflow-y-auto overscroll-contain">
				{#each missing as t (t.id)}
					<li class="flex items-center gap-2">
						{#if t.in}
							<Check size={13} class="shrink-0 text-status-available" aria-label={i18n.release_files_track_in()} />
						{:else if guess}
							<CircleHelp size={13} class="shrink-0 text-fg-subtle" aria-label={i18n.release_files_track_unnamed()} />
						{:else}
							<X size={13} class="shrink-0 text-status-failed" aria-label={i18n.release_files_track_out()} />
						{/if}
						<span class="shrink-0 font-mono text-[11px] tabular text-fg-subtle">{t.label}</span>
						<span class={twMerge("min-w-0 truncate", t.in ? "text-fg" : "text-fg-subtle")}>{t.title}</span>
					</li>
				{/each}
			</ul>
		{/if}
		{@render fileList(data.files)}
		<p class="mt-2 text-[11px] text-fg-subtle">{namesOnly ? i18n.upload_hint_names() : upload ? i18n.upload_hint() : text.hint()}</p>
	{/if}
</div>

{#snippet headline(t: Tone, line: string)}
	<p class={twMerge("flex items-center gap-2 font-medium", TONE[t])}>
		{#if t === "good"}
			<CircleCheck size={14} class="shrink-0" aria-hidden="true" />
		{:else if t === "part"}
			<CircleAlert size={14} class="shrink-0" aria-hidden="true" />
		{:else}
			<CircleX size={14} class="shrink-0" aria-hidden="true" />
		{/if}
		{line}
	</p>
{/snippet}

{#snippet decision()}
	{#if verdict?.outcome === "nothing"}
		<p class="mt-1.5 text-status-failed">
			{items.some((t) => t.in) || packCovered > 0 ? i18n.upload_verdict_held() : i18n.upload_verdict_nothing()}
		</p>
	{:else if verdict?.outcome === "review"}
		<p class="mt-1.5 text-fg-muted">{i18n.upload_verdict_review()}</p>
		<ul class="mt-1.5 flex max-h-56 flex-col gap-1 overflow-y-auto overscroll-contain">
			{#each verdict.reasons as r (`${r.check}:${r.file}`)}
				<li class="min-w-0">
					{#if r.file}
						<span class="break-all font-mono text-[11px] text-fg" title={r.file}>{base(r.file)}</span>
						<span class="text-fg-subtle" aria-hidden="true">·</span>
					{/if}
					<span class="text-status-held">{explain(r)}</span>
				</li>
			{/each}
		</ul>
	{/if}
{/snippet}

{#snippet fileList(files: PanelFile[])}
	<details class="mt-2.5">
		<summary class="cursor-pointer select-none text-[11.5px] text-accent-text hover:text-accent-hover">
			{upload ? i18n.upload_files_list({ count: files.length }) : i18n.release_files_list({ count: files.length })}
		</summary>
		<ul class="mt-1.5 flex max-h-56 flex-col gap-0.5 overflow-y-auto overscroll-contain">
			{#each files as f (f.path)}
				<li class="flex items-baseline gap-3">
					<span class={twMerge("min-w-0 flex-1 break-all font-mono text-[11px]", f.matched ? "text-fg" : "text-fg-subtle")}>
						{f.path}
					</span>
					<span class="shrink-0 font-mono text-[10.5px] tabular text-fg-subtle">{formatBytes(f.size)}</span>
				</li>
			{/each}
		</ul>
	</details>
{/snippet}
