<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import { untrack } from "svelte";
	import { createQuery, useQueryClient } from "@tanstack/svelte-query";
	import { Files, Folder, FolderUp, LoaderCircle, Upload } from "@lucide/svelte";
	import Modal from "@components/modals/Modal.svelte";
	import AlbumUploadReview from "@components/music/AlbumUploadReview.svelte";
	import ReleaseFilesView from "@components/shared/ReleaseFilesView.svelte";
	import { api, errorText } from "@lib/api";
	import { AUDIO, readTags } from "@lib/audio-tags";
	import { twMerge } from "tailwind-merge";
	import { formatBytes } from "@lib/format";
	import type { BookFormat, DiscographyFiles, ReleaseFiles } from "@lib/music-books";
	import { toast } from "@lib/toast";
	import {
		entriesFromDrop,
		entriesFromInput,
		folderName,
		uploadFiles,
		withoutFolders,
		type UploadEntry,
	} from "@lib/upload";
	import { reviewAlbum, trackNumber } from "@lib/upload-review";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// Files onto a library item: an album, one of its tracks, an artist's
	// discography or a book. Picked or dropped files are read against the
	// target first (the server matches their tags and names, no file is sent yet), then
	// streamed in one multipart request that the importer picks up as a
	// finished download. Mounted only while open; onDone closes it, sent or not.
	let {
		target,
		id,
		subject,
		slot,
		hasFiles,
		slotsHolding,
		onDone,
		initial = [],
	}: {
		target: "album" | "track" | "artist" | "book";
		id: number;
		// What the files go onto, named under the title.
		subject: string;
		// A book's slot, when the caller already knows it; otherwise chosen here.
		slot?: BookFormat;
		hasFiles: boolean;
		// A book replaces per slot, so whether it holds a file depends on the slot.
		slotsHolding?: BookFormat[];
		onDone: () => void;
		// Files already in hand, a file dropped onto a track row.
		initial?: UploadEntry[];
	} = $props();

	const MAX_FILES = 5000;
	const qc = useQueryClient();

	type BookPreview = { files: { path: string; size: number; outcome: "kept" | "ignored" | "refused" }[] };
	type AlbumPreview = ReleaseFiles & { tracks_pending?: boolean };

	let entries = $state.raw<UploadEntry[]>(untrack(() => initial));
	let title = $state<string | undefined>();
	let replace = $state(false);
	let chosenSlot = $state<BookFormat>(untrack(() => slot ?? "ebook"));
	// The track chosen by hand for a file in doubt, 0 to leave it out.
	let picked = $state<Record<string, number>>({});
	let over = $state(false);
	let sending = $state(false);
	let sent = $state({ done: 0, total: 0 });
	let failure = $state<unknown>(null);
	let controller: AbortController | null = null;
	let folderInput = $state<HTMLInputElement | null>(null);
	let filesInput = $state<HTMLInputElement | null>(null);

	const heading = $derived(
		{
			album: i18n.upload_title_album,
			track: i18n.upload_title_track,
			artist: i18n.upload_title_artist,
			book: i18n.upload_title_book,
		}[target](),
	);
	const base = $derived(
		{ album: `/music/albums/${id}`, track: `/music/tracks/${id}`, artist: `/music/artists/${id}`, book: `/books/${id}` }[
			target
		],
	);
	const holdsFiles = $derived(slotsHolding ? slotsHolding.includes(chosenSlot) : hasFiles);
	// The source line counts the files that can be imported, and names their
	// format when they share one.
	const source = $derived.by(() => {
		const audio = target === "book" ? [] : entries.filter((e) => AUDIO.test(e.path));
		const counted = audio.length > 0 ? audio : entries;
		const formats = new Set(audio.map((e) => e.path.split(".").pop()?.toUpperCase()));
		const format = formats.size === 1 ? [...formats][0] : undefined;
		const count = counted.length;
		return {
			label: format
				? (count === 1 ? i18n.upload_files_format_one : i18n.upload_files_format_other)({ count, format })
				: (count === 1 ? i18n.upload_files_one : i18n.upload_files_other)({ count }),
			size: counted.reduce((n, e) => n + e.file.size, 0),
		};
	});
	const tooMany = $derived(entries.length > MAX_FILES);
	const wrongCount = $derived(target === "track" && entries.length > 1);
	const previewable = $derived(target !== "track" && entries.length > 0 && !tooMany);

	// The key names the selection by its paths and sizes; the list itself can be
	// thousands long.
	const selectionKey = $derived.by(() => {
		let h = 5381;
		for (const e of entries) {
			const s = `${e.path}:${e.file.size}`;
			for (let i = 0; i < s.length; i++) h = ((h << 5) + h + s.charCodeAt(i)) | 0;
		}
		return `${entries.length}:${h}`;
	});

	const readsTags = $derived(target === "album" || target === "artist");
	const tags = createQuery(() => ({
		queryKey: ["upload-tags", selectionKey],
		queryFn: ({ signal }) => readTags(entries, signal),
		enabled: previewable && readsTags,
		retry: false,
		refetchOnWindowFocus: false,
		staleTime: Number.POSITIVE_INFINITY,
	}));
	const namesOnly = $derived(readsTags && tags.data === null);

	const replacing = $derived(readsTags && replace && holdsFiles);
	const preview = createQuery(() => ({
		queryKey: ["upload-preview", target, id, target === "book" ? chosenSlot : "", selectionKey, replacing],
		queryFn: () =>
			api<AlbumPreview | DiscographyFiles | BookPreview>(
				`${base}/upload/preview?${target === "book" ? `slot=${chosenSlot}` : `replace_existing=${replacing}`}`,
				{
					method: "POST",
					body: {
						files: entries.map((e) => ({ path: e.path, size: e.file.size, tags: tags.data?.get(e.path) })),
					},
				},
			),
		enabled: previewable && (!readsTags || tags.isSuccess),
		// Ticking "replace" asks again about the same files: the list stays up.
		placeholderData: (last, query) => (query?.queryKey[4] === selectionKey ? last : undefined),
		retry: false,
		refetchOnWindowFocus: false,
		staleTime: 60_000,
	}));

	const album = $derived(target === "album" ? (preview.data as AlbumPreview | undefined) : undefined);
	const artist = $derived(target === "artist" ? (preview.data as DiscographyFiles | undefined) : undefined);
	const book = $derived(target === "book" ? (preview.data as BookPreview | undefined) : undefined);
	// Names alone are no ground to ask on: the import reads the tags, and is left
	// to match the files itself.
	const review = $derived(album?.verdict && !namesOnly ? reviewAlbum(album, replacing, picked) : undefined);
	const skippedFolders = $derived(artist?.folders.filter((f) => !f.album_id).map((f) => f.path) ?? []);

	// Send waits for the preview and is off only where the import would do
	// nothing.
	const wouldImport = $derived.by(() => {
		if (entries.length === 0 || tooMany || wrongCount) return false;
		if ((target === "track" || target === "book") && holdsFiles && !replace) return false;
		if (target === "track") return true;
		if (preview.isPending || preview.isPlaceholderData || preview.isError || !preview.data) return false;
		if (review) return review.assignments.length > 0;
		if (album) return !!album.tracks_pending || album.verdict?.outcome !== "nothing";
		if (artist) return artist.verdict?.outcome !== "nothing";
		// The server refuses a whole upload over one refused file, after reading it.
		return !!book && book.files.some((f) => f.outcome === "kept") && !book.files.some((f) => f.outcome === "refused");
	});

	function select(next: UploadEntry[], name?: string) {
		entries = next;
		title = name;
		picked = {};
		failure = null;
	}
	async function onDrop(e: DragEvent) {
		e.preventDefault();
		over = false;
		if (sending || !e.dataTransfer) return;
		// The name and the entries are both read before the first await.
		const name = folderName(e.dataTransfer);
		select(await entriesFromDrop(e.dataTransfer, target === "artist"), name);
	}
	function onPick(e: Event & { currentTarget: HTMLInputElement }) {
		const files = e.currentTarget.files;
		if (files && files.length > 0) select(entriesFromInput(files, target === "artist"), folderName(files));
		e.currentTarget.value = "";
	}

	async function send() {
		sending = true;
		failure = null;
		sent = { done: 0, total: 0 };
		controller = new AbortController();
		const q = new URLSearchParams();
		if (replace && holdsFiles) q.set("replace_existing", "true");
		if (title) q.set("title", title);
		if (target === "book") q.set("slot", chosenSlot);
		const tracks = review?.assignments;
		const sends = new Set(tracks?.map((t) => t.file));
		const body = tracks
			? entries.filter((e) => sends.has(e.path))
			: target === "artist"
				? withoutFolders(entries, skippedFolders)
				: entries;
		try {
			const res = await uploadFiles(
				`${base}/upload?${q}`,
				body,
				(done, total) => (sent = { done, total }),
				controller.signal,
				tracks,
			);
			const left = res.skipped_folders?.length ?? 0;
			toast.ok(left > 0 ? i18n.upload_done_skipped({ count: left }) : i18n.upload_done());
			for (const queryKey of [[target === "book" ? "books" : "music"], ["activity", "queue"]])
				qc.invalidateQueries({ queryKey });
			onDone();
		} catch (e) {
			if (!(e instanceof DOMException && e.name === "AbortError")) failure = e;
		} finally {
			sending = false;
			controller = null;
		}
	}

	function close() {
		controller?.abort();
		onDone();
	}

	const sendLabel = $derived.by(() => {
		if (sending) return i18n.upload_sending();
		const count = review?.assignments.length ?? 0;
		if (!review || count === 0) return i18n.upload_send();
		if (review.confirms) return (count === 1 ? i18n.upload_send_confirm_one : i18n.upload_send_confirm_other)({ count });
		return (count === 1 ? i18n.upload_send_one : i18n.upload_send_other)({ count });
	});
	// What the album holds once these files are in.
	const outlook = $derived.by(() => {
		if (!review || !album || review.assignments.length === 0) return undefined;
		const [gap] = review.empty;
		if (!gap) return { full: true, label: i18n.upload_album_complete() };
		return {
			full: false,
			label:
				review.empty.length === 1
					? i18n.upload_track_empty({ track: trackNumber(gap, album.tracks) })
					: i18n.upload_tracks_empty({ count: review.empty.length }),
		};
	});

	const OUTCOME: Record<string, { label: () => string; tone: string }> = {
		kept: { label: i18n.upload_book_kept, tone: "text-status-available" },
		ignored: { label: i18n.upload_book_ignored, tone: "text-fg-subtle" },
		refused: { label: i18n.upload_book_refused, tone: "text-status-failed" },
	};
</script>

<Modal open title={heading} subtitle={subject} size="lg" onClose={close} fullOnPhone>
	<!-- The whole sheet takes a drop, the files already chosen included. -->
	<fieldset
		aria-label={heading}
		ondragover={(e) => {
			e.preventDefault();
			over = true;
		}}
		ondragleave={(e) => {
			if (!(e.relatedTarget instanceof Node && e.currentTarget.contains(e.relatedTarget))) over = false;
		}}
		ondrop={onDrop}
		class={twMerge("flex min-w-0 flex-col gap-5 rounded-lg", over && entries.length > 0 && "outline-2 outline-offset-4 outline-accent")}
	>
		{#if target === "book" && !slot}
			<div role="radiogroup" aria-label={i18n.upload_slot()} class="flex items-center gap-2">
				<span class="eyebrow text-[10.5px] text-fg-subtle">{i18n.upload_slot()}</span>
				{#each ["ebook", "audiobook"] as const as s (s)}
					<label
						class={twMerge(
							"relative inline-flex h-9 cursor-pointer items-center rounded-lg border px-3 text-[13px] font-medium transition has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-accent-ring",
							chosenSlot === s ? "border-accent bg-accent/15 text-fg" : "border-border text-fg-muted hover:text-fg",
						)}
					>
						<input type="radio" class="sr-only" name="upload-slot" value={s} bind:group={chosenSlot} disabled={sending} />
						{s === "ebook" ? i18n.upload_slot_ebook() : i18n.upload_slot_audiobook()}
					</label>
				{/each}
			</div>
		{/if}

		<input bind:this={folderInput} type="file" multiple hidden onchange={onPick} {...{ webkitdirectory: true }} />
		<input bind:this={filesInput} type="file" multiple={target !== "track"} hidden onchange={onPick} />

		{#if entries.length === 0}
			<div
				class={twMerge(
					"flex min-w-0 flex-col items-center gap-3 rounded-lg border border-dashed px-4 py-8 text-center transition",
					over ? "border-accent bg-accent/10" : "border-border-strong",
				)}
			>
				<Upload size={22} class="text-fg-subtle" aria-hidden="true" />
				<p class="text-sm text-fg-muted">{target === "track" ? i18n.upload_drop_track() : i18n.upload_drop()}</p>
				<div class="flex flex-wrap items-center justify-center gap-2">
					{#if target !== "track"}
						<Button type="button" variant="secondary" onclick={() => folderInput?.click()}>
							<FolderUp size={15} aria-hidden="true" />
							{i18n.upload_pick_folder()}
						</Button>
					{/if}
					<Button type="button" variant="secondary" onclick={() => filesInput?.click()}>
						<Files size={15} aria-hidden="true" />
						{target === "track" ? i18n.upload_pick_file() : i18n.upload_pick_files()}
					</Button>
				</div>
			</div>
		{:else}
			<div class="flex items-center gap-3 text-sm text-fg-muted">
				<Folder size={18} class="shrink-0 text-fg-subtle" aria-hidden="true" />
				<p class="min-w-0 flex-1 [overflow-wrap:anywhere]">
					{target === "track" && entries.length === 1 ? entries[0]?.path : source.label}
					<span class="whitespace-nowrap text-fg-subtle">· {formatBytes(source.size)}</span>
				</p>
				<button
					type="button"
					disabled={sending}
					onclick={() => select([])}
					class="-my-2.5 -mr-2 min-h-11 shrink-0 rounded-md px-2 font-medium text-accent-text transition hover:text-accent-hover focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50"
				>
					{i18n.upload_change()}
				</button>
			</div>

			{#if tooMany}
				<p class="text-[12.5px] text-status-failed">{i18n.upload_too_many()}</p>
			{:else if wrongCount}
				<p class="text-[12.5px] text-status-failed">{i18n.upload_track_one()}</p>
			{:else if album?.tracks_pending}
				<p class="rounded-md border border-border bg-bg-base px-3 py-2.5 text-[12px] text-fg-muted">{i18n.upload_tracks_pending()}</p>
			{:else if target === "album"}
				{#if preview.isPending}
					<p class="flex items-center gap-2 text-[13px] text-fg-subtle">
						<LoaderCircle size={15} class="animate-spin" aria-hidden="true" />
						{i18n.release_files_loading()}
					</p>
				{:else if preview.isError}
					<p role="alert" class="text-[13px] text-status-failed">{errorText(preview.error)}</p>
				{:else if namesOnly}
					<p class="text-[13px] text-fg-muted">{i18n.upload_hint_names()}</p>
				{:else if album && review}
					{#if album.verdict?.outcome === "nothing"}
						<p class="text-[13px] text-status-failed">
							{review.kept > 0 ? i18n.upload_verdict_held() : i18n.upload_verdict_nothing()}
						</p>
					{:else}
						<AlbumUploadReview
							{review}
							tracks={album.tracks}
							disabled={sending}
							onPick={(path, track) => {
								// The file that held the track is left out, not moved elsewhere.
								for (const f of review.files) if (track && f.path !== path && f.track?.id === track) picked[f.path] = 0;
								picked[path] = track;
							}}
						/>
					{/if}
				{/if}
			{:else if target === "artist"}
				<ReleaseFilesView
					raw={artist}
					kind="discography"
					variant="upload"
					{namesOnly}
					pending={preview.isPending}
					error={preview.error}
				/>
			{:else if target === "book"}
				<div class="rounded-md border border-border bg-bg-base px-3 py-2.5 text-[12px]">
					{#if preview.isPending}
						<p class="text-fg-subtle">{i18n.release_files_loading()}</p>
					{:else if preview.isError}
						<p class="text-fg-muted">{errorText(preview.error)}</p>
					{:else if book}
						{#if !book.files.some((f) => f.outcome === "kept")}
							<p class="font-medium text-status-failed">{i18n.upload_book_none()}</p>
						{/if}
						<ul class="mt-1 flex max-h-56 flex-col gap-0.5 overflow-y-auto overscroll-contain">
							{#each book.files as f (f.path)}
								<li class="flex items-baseline gap-3">
									<span class="min-w-0 flex-1 break-all font-mono text-[11px] text-fg">{f.path}</span>
									<span class={twMerge("shrink-0 text-[11px]", OUTCOME[f.outcome]?.tone)}>{OUTCOME[f.outcome]?.label()}</span>
									<span class="shrink-0 font-mono text-[10.5px] tabular text-fg-subtle">{formatBytes(f.size)}</span>
								</li>
							{/each}
						</ul>
						<p class="mt-2 text-[11px] text-fg-subtle">{i18n.upload_book_hint()}</p>
					{/if}
				</div>
			{/if}
		{/if}

		{#if holdsFiles}
			<label class="flex cursor-pointer items-center gap-2.5 text-[13px] text-fg">
				<input type="checkbox" bind:checked={replace} disabled={sending} class="h-4 w-4 cursor-pointer rounded accent-[var(--accent)]" />
				{target === "track" ? i18n.upload_replace_track() : i18n.upload_replace()}
			</label>
		{/if}

		{#if sending}
			<div>
				<div class="h-1.5 overflow-hidden rounded-full bg-surface" role="progressbar" aria-valuemin={0} aria-valuemax={sent.total} aria-valuenow={sent.done}>
					<div class="h-full bg-accent transition-[width]" style:width={sent.total > 0 ? `${(100 * sent.done) / sent.total}%` : "0%"}></div>
				</div>
				{#if sent.total > 0}
					<p class="mt-1 font-mono text-[11px] text-fg-subtle">
						{i18n.upload_progress({ sent: formatBytes(sent.done), total: formatBytes(sent.total) })}
					</p>
				{/if}
			</div>
		{/if}

		{#if failure}
			<p role="alert" class="text-[13px] text-status-failed">{errorText(failure)}</p>
		{/if}
	</fieldset>

	{#snippet footer()}
		{#if outlook && !sending}
			<p
				aria-live="polite"
				class={twMerge("mr-auto text-[13px] max-sm:w-full max-sm:pb-1", outlook.full ? "text-fg-muted" : "text-status-wanted")}
			>
				{outlook.label}
			</p>
		{/if}
		<Button type="button" variant="ghost" onclick={close} class="max-sm:flex-none!">{i18n.common_cancel()}</Button>
		<Button
			type="button"
			onclick={send}
			disabled={!wouldImport || sending}
		>
			{sendLabel}
		</Button>
	{/snippet}
</Modal>
