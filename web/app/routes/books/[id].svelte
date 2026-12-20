<script lang="ts">
	import ChangeBanners from "@components/changes/ChangeBanners.svelte";
	import Button from "@components/shared/Button.svelte";
	import { tick } from "svelte";
	import { oneOf, param, setParam, syncRouteQuery } from "@lib/url-state.svelte";
	import { createQuery } from "@tanstack/svelte-query";
	import { LoaderCircle, Radar, Search, Send, Upload } from "@lucide/svelte";
	import { api, errorText } from "@lib/api";
	import { BOOKS, createAction, monitorToast, searchFailed, updateFailed } from "@lib/actions";
	import { auth } from "@lib/auth.svelte";
	import { twMerge } from "tailwind-merge";
	import { formatBytes } from "@lib/format";
	import { formatRelative } from "@lib/dates";
	import { bookPosterUrl } from "@lib/posters";
	import Dialog from "@components/modals/Dialog.svelte";
	import Modal from "@components/modals/Modal.svelte";
	import UploadSheet from "@components/shared/UploadSheet.svelte";
	import ReleasesTable from "@components/shared/ReleasesTable.svelte";
	import MediaHero from "@components/shared/MediaHero.svelte";
	import MonitorSelect from "@components/shared/MonitorSelect.svelte";
	import MonitorToggle from "@components/shared/MonitorToggle.svelte";
	import StatusPill from "@components/shared/StatusPill.svelte";
	import Skeleton from "@components/shared/Skeleton.svelte";
	import BookCover from "@components/books/BookCover.svelte";
	import FormatCard from "@components/books/FormatCard.svelte";
	import EditionsTable from "@components/books/EditionsTable.svelte";
	import LangChip from "@components/books/LangChip.svelte";
	import LibraryActions from "@components/shared/LibraryActions.svelte";
	import PeopleGrid from "@components/shared/PeopleGrid.svelte";
	import InfoCard, { type InfoRow } from "@components/shared/InfoCard.svelte";
	import DetailHistory, {
		HISTORY_KINDS,
		type HistoryKind,
	} from "@components/shared/DetailHistory.svelte";
	import { swipeTabs } from "@lib/swipe-tabs";
	import {
		bookPeople,
		bookRoleLabel,
		editionDetail,
		formatLabel,
		hasLocalEdition,
		kindLabel,
		languageName,
		personHref,
		personPhoto,
		type Book,
		type BookFormat,
		type BookMonitor,
		type Edition,
	} from "@lib/music-books";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import { documentTitle } from "@lib/page-title.svelte";

	let id = $state("");
	const TABS = ["overview", "history"] as const;
	let tab = $state<(typeof TABS)[number]>("overview");
	let tabTrack = $state<HTMLElement | null>(null);
	// The route component is reused from book to book; a volume link followed
	// from one book's history opens the next on the tab its URL names.
	let historyKind = $state<HistoryKind>("all");

	syncRouteQuery(
		/^\/books\/\d+$/,
		(p, path) => {
			id = path.slice("/books/".length);
			tab = oneOf(param(p, "tab"), TABS, "overview");
			historyKind = oneOf(param(p, "events"), HISTORY_KINDS, "all");
		},
		() => {
			const p = new URLSearchParams();
			setParam(p, "tab", tab, "overview");
			if (tab === "history") setParam(p, "events", historyKind, "all");
			return p;
		},
	);

	const bookQuery = createQuery<Book>(() => ({
		queryKey: ["books", "book", id],
		queryFn: () => api<Book>(`/books/${id}`),
		enabled: !!id,
	}));
	let book = $derived(bookQuery.data);
	$effect(() => documentTitle.claim(`/books/${id}`, [book?.title]));
	let canEdit = $derived(auth.canAddDirectly);
	let filter = $state<"all" | BookFormat>("all");
	let editionsEl = $state<HTMLElement | null>(null);
	let pending = $state<Edition | null>(null);
	let manualOpen = $state(false);
	// The format the manual search is for: one when a format card opened it,
	// none when the page's own button did, which searches both.
	let manualKind = $state<BookFormat | undefined>(undefined);
	function openManual(f?: BookFormat) {
		manualKind = f;
		manualOpen = true;
	}
	let uploadOpen = $state(false);
	let downloading = $derived(!!book?.formats.some((f) => f.state === "downloading"));

	const editionOf = (eid: number | null | undefined) => book?.editions.find((e) => e.id === eid);
	let slots = $derived(book ? (["ebook", "audiobook"] as BookFormat[]).map((f) => book.formats.find((s) => s.format === f)).filter((s) => !!s) : []);
	let inUse = $derived<Record<BookFormat, number | null>>({
		ebook: book?.formats.find((s) => s.format === "ebook" && s.state !== "unmonitored")?.edition_id ?? null,
		audiobook: book?.formats.find((s) => s.format === "audiobook" && s.state !== "unmonitored")?.edition_id ?? null,
	});
	let pendingSlot = $derived(pending ? book?.formats.find((s) => s.format === pending?.format) : undefined);
	let pendingCurrent = $derived(editionOf(pendingSlot?.edition_id));

	const MONITOR: { key: BookMonitor; label: string }[] = [
		{ key: "both", label: i18n.books_monitor_both() },
		{ key: "ebook", label: i18n.books_monitor_ebook() },
		{ key: "audiobook", label: i18n.books_monitor_audiobook() },
		{ key: "none", label: i18n.books_monitor_none() },
	];

	const setMonitor = createAction<string>(() => ({
		run: (monitor) => api(`/books/${id}`, { method: "PATCH", body: { monitor } }),
		refresh: BOOKS,
		failed: updateFailed,
		succeeded: (monitor) => monitorToast(monitor !== "none"),
	}));
	let lastMonitor: BookMonitor = "both";
	function toggleMonitor() {
		if (!book) return;
		if (book.monitor === "none") setMonitor.mutate(lastMonitor);
		else {
			lastMonitor = book.monitor;
			setMonitor.mutate("none");
		}
	}
	function monitorFormat(f: BookFormat) {
		if (!book) return;
		const other = book.formats.find((s) => s.format !== f);
		const otherOn = !!other && other.state !== "unmonitored";
		setMonitor.mutate(otherOn ? "both" : f);
	}
	// One format, or every monitored one at once: the book's counterpart to a
	// movie's automatic search.
	const searchNow = createAction<BookFormat | undefined>(() => ({
		run: (f) => api(`/books/${id}/search-now${f ? `?kind=${f}` : ""}`, { method: "POST" }),
		refresh: [],
		failed: searchFailed,
		succeeded: (f) =>
			!book
				? undefined
				: f
					? i18n.books_search_started({ title: book.title, format: formatLabel(f).toLowerCase() })
					: i18n.books_search_all_started({ title: book.title }),
	}));
	const send = createAction(() => ({
		run: () => api(`/books/${id}/send`, { method: "POST" }),
		refresh: [],
		failed: () => i18n.common_update_failed(),
		succeeded: () => i18n.books_send_sent({ email: auth.user?.device_email ?? "" }),
	}));
	const search = (f: BookFormat) => searchNow.mutate(f);
	const searchAll = () => searchNow.mutate(undefined);
	async function changeEdition(f: BookFormat) {
		filter = f;
		await tick();
		const main = document.getElementById("main");
		const el = editionsEl;
		if (!main || !el) return;
		// Land a gap below what stays pinned: the top bar and the tab strip
		// under it. Both are measured, since the tab strip has no fixed height
		// to subtract.
		const bar = main.querySelector<HTMLElement>(":scope > header")?.offsetHeight ?? 0;
		const tabs = tabTrack?.parentElement?.offsetHeight ?? 0;
		const top = el.getBoundingClientRect().top - main.getBoundingClientRect().top + main.scrollTop - bar - tabs - 16;
		main.scrollTo({ top, behavior: "smooth" });
	}
	function use(e: Edition) {
		const slot = book?.formats.find((s) => s.format === e.format);
		if (slot?.file && slot.edition_id !== e.id) pending = e;
		else applyEdition(e);
	}
	const edition = createAction<Edition>(() => ({
		run: (e) => api(`/books/${id}`, { method: "PATCH", body: { format: e.format, edition_id: e.id } }),
		refresh: BOOKS,
		failed: updateFailed,
		succeeded: (e) => i18n.books_edition_changed({ format: formatLabel(e.format) }),
	}));
	const applyEdition = (e: Edition) => edition.mutate(e);

	let meta = $derived(
		book
			? [book.author, i18n.books_first_published({ year: String(book.first_published) }), (book.editions.length === 1 ? i18n.books_editions_n_one : i18n.books_editions_n_other)({ count: String(book.editions.length) })]
			: [],
	);
	const h3 = "eyebrow text-[11px] text-fg-subtle";

	// The movie overview's two columns, under the format cards: what the book
	// is and who made it, beside its facts and our copy of it. Translators and
	// narrators come off the editions, the ones in use first.
	let people = $derived(
		book
			? bookPeople(book.contributors ?? [], book.editions, [inUse.ebook, inUse.audiobook]).map((x) => ({
					key: `${x.role}:${x.person.name}`,
					name: x.person.name,
					photo: personPhoto(x.person, x.role),
					href: personHref(x.person),
					role: bookRoleLabel(x.role),
					note: x.languages.map((l) => languageName(l, true)).join(", "),
				}))
			: [],
	);
	let detailRows = $derived.by<InfoRow[]>(() => {
		if (!book) return [];
		const original = book.editions.find((e) => e.original);
		const pages = (editionOf(inUse.ebook) ?? original)?.pages;
		const rows: InfoRow[] = [{ label: i18n.common_type(), value: kindLabel(book.kind), mono: false }];
		if (book.series)
			rows.push({
				label: i18n.books_series(),
				value: [{ text: i18n.books_volume_of({ n: String(book.series.number), title: book.series.title }), href: `/books/series/${book.series.id}` }],
				mono: false,
			});
		if (book.genre) rows.push({ label: i18n.music_fact_genre(), value: book.genre, mono: false });
		rows.push({ label: i18n.lookup_first_published(), value: String(book.first_published) });
		if (book.original_title) rows.push({ label: i18n.books_fact_original_title(), value: book.original_title, mono: false });
		if (original) rows.push({ label: i18n.books_fact_original_language(), value: languageName(original.language, true), mono: false });
		if (pages) rows.push({ label: i18n.lookup_pages(), value: pages.toLocaleString() });
		if (book.rating) rows.push({ label: i18n.books_fact_rating(), value: `★ ${book.rating.toFixed(1)}` });
		if (book.hardcover_id)
			rows.push({ label: "Hardcover", value: [{ text: String(book.hardcover_id), href: `https://hardcover.app/book/${book.hardcover_id}`, external: true }], mono: true });
		return rows;
	});
	let libraryRows = $derived.by<InfoRow[]>(() => {
		if (!book) return [];
		const size = book.formats.reduce((s, f) => s + (f.file?.size ?? 0), 0);
		const rows: InfoRow[] = [
			{ label: i18n.quality_profile(), value: book.quality_profile || i18n.quality_server_default() },
			{ label: i18n.action_monitor(), value: MONITOR.find((o) => o.key === book.monitor)?.label ?? "", mono: false },
			{ label: i18n.common_language(), value: languageName(book.preferred_language, true), mono: false },
		];
		if (size > 0) rows.push({ label: i18n.music_fact_on_disk(), value: formatBytes(size, "") });
		rows.push({ label: i18n.common_added(), value: formatRelative(book.added_at) });
		return rows;
	});
</script>

{#if bookQuery.isLoading || !id}
	<span class="sr-only" role="status">{i18n.common_loading()}</span>
	<div class="px-4 pt-6 md:px-8">
		<Skeleton w="80px" h={28} />
		<div class="mt-8 flex flex-col items-center gap-6 md:flex-row md:items-end">
			<div class="aspect-[2/3] w-44 animate-pulse rounded-lg bg-white/[0.06] md:w-[190px]"></div>
			<div class="flex w-full flex-col gap-3">
				<Skeleton w="60%" h={36} />
				<Skeleton w="40%" h={14} />
			</div>
		</div>
	</div>
{:else if bookQuery.isError || !book}
	<div class="px-4 pt-6 md:px-8">
		<div class="rounded-lg border border-dashed border-status-failed/40 bg-status-failed/5 py-12 text-center">
			<p class="text-sm font-semibold text-status-failed">{i18n.books_load_book_failed()}</p>
			<p class="mt-1 text-xs text-fg-subtle">{errorText(bookQuery.error, i18n.common_unknown_error())}</p>
		</div>
	</div>
{:else}
	<MediaHero
		backdrop={bookPosterUrl(book.id)}
		backHref="/books"
		backLabel={i18n.books_label()}
		cols="md:grid-cols-[190px_1fr] lg:grid-cols-[240px_1fr]"
		artWrap="w-44"
		labelId="book-title"
		title={book.title}
		originalTitle={book.original_title}
		facts={[kindLabel(book.kind), book.genre].filter((f): f is string => !!f)}
		{meta}
		overview={book.overview}
	>
		{#snippet art()}
			<div class="shadow-[0_24px_48px_rgb(0_0_0_/0.5)]">
				<BookCover src={bookPosterUrl(book.id)} alt={i18n.common_poster_alt({ title: book.title })} />
			</div>
			{#if book.status !== "available"}
				<span class="absolute bottom-0 left-1/2 -translate-x-1/2 translate-y-1/2">
					<StatusPill status={book.status} live={book.status === "downloading"} />
				</span>
			{/if}
		{/snippet}
		{#snippet actions()}
			{#if canEdit}
				<!-- Trial: from md, two lines — what the book follows (label, select,
				     bookmark), then the actions (both searches and the menu). One
				     wrapping flow in DOM order, broken by a full-width spacer from md,
				     so a phone keeps one shape: label over select + bookmark +
				     menu, with the searches in the pinned bar. Manual search and
				     Upload are icons below 640px of row, which the labelled line
				     needs in French. No "Downloading…" chip: the status pill on the
				     cover already says it. -->
				<div class="@container">
					<div class="flex flex-wrap items-center gap-2 md:gap-x-2.5 md:gap-y-3">
						<span class="basis-full eyebrow text-[10.5px] text-fg-subtle md:basis-auto">{i18n.action_monitor()}</span>
						<MonitorSelect value={book.monitor} options={MONITOR} onChange={(v) => setMonitor.mutate(v)} label={i18n.action_monitor()} class="flex-1 md:flex-none" />
						<MonitorToggle monitored={book.monitor !== "none"} onToggle={toggleMonitor} pending={setMonitor.isPending} />
						<span class="hidden h-0 basis-full md:block" aria-hidden="true"></span>
						<Button
							class="hidden h-11 md:inline-flex"
							type="button"
							onclick={searchAll}
							disabled={book.monitor === "none"}
						>
							<Radar size={16} aria-hidden="true" />
							{i18n.books_search_now()}
						</Button>
						<button
							type="button"
							onclick={() => openManual()}
							aria-label={i18n.action_manual_search()}
							title={i18n.action_manual_search()}
							class="hidden h-11 min-w-11 items-center justify-center gap-2 rounded-lg border border-border-strong bg-white/[0.08] px-3 text-[14px] font-medium text-fg backdrop-blur-sm transition hover:bg-white/[0.14] md:inline-flex @min-[640px]:px-4"
						>
							<Search size={16} aria-hidden="true" />
							<span class="hidden @min-[640px]:inline">{i18n.action_manual_search()}</span>
						</button>
						<button
							type="button"
							onclick={() => (uploadOpen = true)}
							aria-label={i18n.upload_button()}
							title={i18n.upload_button()}
							class="inline-flex h-11 min-w-11 items-center justify-center gap-2 rounded-lg border border-border-strong bg-white/[0.08] px-3 text-[14px] font-medium text-fg backdrop-blur-sm transition hover:bg-white/[0.14] @min-[640px]:px-4"
						>
							<Upload size={16} aria-hidden="true" />
							<span class="hidden @min-[640px]:inline">{i18n.upload_button()}</span>
						</button>
						<LibraryActions
							base={`/books/${book.id}`}
							title={book.title}
							media="books"
							queryKey="books"
							backHref="/books"
							hasFiles={book.formats.some((f) => !!f.file)}
							profile={book.quality_profile}
							removeBody={i18n.books_remove_body()}
							filesLabel={i18n.books_delete_files_label()}
							canRemove={!book.series}
						/>
					</div>
				</div>
			{/if}
		{/snippet}
	</MediaHero>

	<ChangeBanners
		type="book"
		id={book.id}
		class="px-4 pt-4 md:px-8"
		onPickEdition={() => {
			tab = "overview";
			requestAnimationFrame(() =>
				document.getElementById("book-formats")?.scrollIntoView({ behavior: "smooth", block: "center" }),
			);
		}}
	/>

	<nav class="sticky top-(--top-bar-height) z-10 border-b border-border bg-bg-deep/70 px-4 backdrop-blur-md saturate-150 md:px-8">
		<div bind:this={tabTrack} class="flex w-full gap-0.5 overflow-x-auto overflow-y-hidden [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
			{#each [{ key: "overview", label: i18n.common_overview() }, { key: "history", label: i18n.common_history() }] as const as t (t.key)}
				{@const active = tab === t.key}
				<button
					type="button"
					onclick={() => (tab = t.key)}
					aria-current={active ? "page" : undefined}
					class={twMerge("relative -mb-px shrink-0 px-3 py-3.5 text-[13px] font-medium transition md:px-4", active ? "text-fg" : "text-fg-subtle hover:text-fg")}
				>
					<span>{t.label}</span>
					{#if active}<span aria-hidden="true" class="absolute inset-x-3 -bottom-px h-0.5 rounded-t-sm bg-accent"></span>{/if}
				</button>
			{/each}
		</div>
	</nav>

	<div use:swipeTabs={{ keys: TABS, current: tab, onChange: (k) => (tab = k), track: tabTrack }} class="min-h-[60dvh]">
	{#if tab === "history"}
		<div class={twMerge("w-full px-4 py-6 md:px-8", canEdit && "pb-24 md:pb-6")}>
			<DetailHistory bookId={book.id} bind:kind={historyKind} />
		</div>
	{:else}
	<div class={twMerge("w-full px-4 pt-6 md:px-8 md:pb-8", canEdit ? "pb-24" : "pb-8")}>
		<div id="book-formats" class="grid gap-3 md:grid-cols-2 md:gap-4">
			{#each slots as slot (slot.format)}
				{@const edition = editionOf(slot.edition_id)}
				<FormatCard
					{slot}
					{edition}
					editionCount={book.editions.filter((e) => e.format === slot.format).length}
					preferred={book.preferred_language}
					noLocal={!!edition && edition.language !== book.preferred_language && !hasLocalEdition(book, slot.format)}
					{canEdit}
					onSearchNow={() => search(slot.format)}
					onManualSearch={() => openManual(slot.format)}
					onChangeEdition={() => changeEdition(slot.format)}
					onMonitor={() => monitorFormat(slot.format)}
				/>
			{/each}
		</div>
		{#if book.ebook_send}
			<button
				type="button"
				onclick={() => send.mutate()}
				disabled={!book.ebook_send.ok || send.isPending}
				title={book.ebook_send.ok ? undefined : book.ebook_send.reason}
				class="mt-3 inline-flex min-h-11 items-center gap-2 rounded-lg border border-border-strong bg-bg-elevated px-4 text-[14px] font-medium text-fg transition hover:bg-surface disabled:cursor-not-allowed disabled:opacity-50 lg:h-9 lg:min-h-0"
			>
				<Send size={16} aria-hidden="true" />
				{i18n.books_send_to_device()}
			</button>
		{/if}

		<div class="mt-8 grid gap-6 md:grid-cols-[1fr_260px] md:gap-7 lg:grid-cols-[1fr_320px] lg:gap-10">
			<section class="min-w-0" aria-labelledby="book-synopsis">
				<h2 id="book-synopsis" class={h3}>{i18n.detail_synopsis()}</h2>
				<p class="mt-3 max-w-[720px] text-sm leading-relaxed text-fg-muted [text-wrap:pretty]">
					{book.overview ?? i18n.detail_no_overview()}
				</p>
				{#if people.length > 0}
					<div class="my-5 h-px bg-border"></div>
					<h3 class="mb-3 {h3}">{i18n.books_contributors()}</h3>
					<PeopleGrid {people} dense />
				{/if}
			</section>
			<aside class="flex min-w-0 flex-col gap-4">
				<InfoCard id="book-details" title={i18n.common_details()} rows={detailRows} />
				<InfoCard id="book-library" title={i18n.nav_library()} rows={libraryRows} />
			</aside>
		</div>

		<div bind:this={editionsEl} class="mt-8">
			<EditionsTable editions={book.editions} {inUse} {filter} onFilterChange={(f) => (filter = f)} {canEdit} onUse={use} />
		</div>
	</div>
	{/if}
	</div>

	{#if canEdit}
		<fieldset
			class="min-w-0 fixed inset-x-0 bottom-[calc(env(safe-area-inset-bottom)+3.5rem)] z-30 flex items-center gap-2 border-t border-border bg-bg-elevated/95 px-3 pb-4 pt-2.5 backdrop-blur-md md:hidden"
			aria-label={i18n.books_actions()}
		>
			<button
				type="button"
				onclick={searchAll}
				disabled={book.monitor === "none"}
				class="inline-flex h-11 min-w-0 flex-1 items-center justify-center gap-2 rounded-lg bg-accent text-[14px] font-semibold text-fg-on-accent disabled:opacity-50"
			>
				<Radar size={16} aria-hidden="true" />
				{i18n.books_search_now()}
			</button>
			<button
				type="button"
				onclick={() => openManual()}
				aria-label={i18n.action_manual_search()}
				title={i18n.action_manual_search()}
				class="grid h-11 w-11 shrink-0 place-items-center rounded-lg border border-border-strong bg-bg-elevated text-fg-muted transition active:bg-surface"
			>
				{#if downloading}
					<LoaderCircle size={18} class="animate-spin" aria-hidden="true" />
				{:else}
					<Search size={18} aria-hidden="true" />
				{/if}
			</button>
		</fieldset>
	{/if}

	{#if canEdit && uploadOpen}
		<UploadSheet
			target="book"
			id={book.id}
			hasFiles={book.formats.some((f) => !!f.file)}
			slotsHolding={book.formats.filter((f) => f.file && !f.file.missing_from_disk).map((f) => f.format)}
			onDone={() => (uploadOpen = false)}
		/>
	{/if}

	<Modal
		open={manualOpen}
		title={i18n.manual_search_scope({ scope: manualKind ? `${book.title} · ${formatLabel(manualKind)}` : book.title })}
		size="4xl"
		onClose={() => (manualOpen = false)}
	>
		<ReleasesTable
			searchPath={`/books/${book.id}/search${manualKind ? `?kind=${manualKind}` : ""}`}
			grabPath={`/books/${book.id}/grab`}
			queryKey={["releases", "book", book.id, manualKind ?? "all"]}
			existingCount={book.formats.filter((f) => !!f.file && (!manualKind || f.format === manualKind)).length}
			enabled={manualOpen}
			onGrabbed={() => (manualOpen = false)}
			media="books"
		/>
	</Modal>

	<Dialog
		open={!!pending}
		title={i18n.books_switch_title()}
		size="lg"
		onClose={() => (pending = null)}
		actions={[
			{ label: i18n.common_cancel(), variant: "ghost" },
			{ label: i18n.books_use_edition(), variant: "primary", onClick: () => pending && applyEdition(pending), autofocus: true },
		]}
	>
		{#if pending && pendingSlot && pendingCurrent}
			<p class="text-sm leading-relaxed text-fg-muted [text-wrap:pretty]">
				{i18n.books_switch_body({ format: formatLabel(pending.format).toLowerCase() })}
			</p>
			<div class="mt-5 grid gap-3 sm:grid-cols-2">
				{#each [{ label: i18n.replace_current_file(), e: pendingCurrent, detail: [pendingCurrent.publisher, String(pendingCurrent.year), pendingSlot.file?.container, pendingSlot.file ? formatBytes(pendingSlot.file.size, "") : ""] }, { label: i18n.replace_replaced_by(), e: pending, detail: [pending.publisher, String(pending.year), editionDetail(pending)] }] as box (box.label)}
					<div class="rounded-lg border border-border bg-bg-deep/60 p-3.5">
						<p class="eyebrow text-[10px] text-fg-subtle">{box.label}</p>
						<div class="mt-2 flex items-center gap-1.5">
							<LangChip code={box.e.language} active />
							{#if box.e.original}
								<span class="eyebrow text-[10px] text-fg-subtle">{i18n.books_original()}</span>
							{/if}
						</div>
						<p class="mt-1.5 text-[13.5px] text-fg">{box.e.title}</p>
						<p class="mt-0.5 font-mono text-[11px] text-fg-subtle">{box.detail.filter(Boolean).join(" · ")}</p>
					</div>
				{/each}
			</div>
		{/if}
	</Dialog>
{/if}
