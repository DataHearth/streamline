<script lang="ts">
	import { fromAction } from "svelte/attachments";
	import { createAutoSearch } from "@lib/auto-search.svelte";
	import Modal from "@components/modals/Modal.svelte";
	import PhoneActionBar from "@components/shared/PhoneActionBar.svelte";
	import ReleasesTable from "@components/shared/ReleasesTable.svelte";
	import SearchButtons from "@components/shared/SearchButtons.svelte";
	import SearchOutcome from "@components/shared/SearchOutcome.svelte";
	import { oneOf, param, setParam, syncRouteQuery } from "@lib/url-state.svelte";
	import { createQuery } from "@tanstack/svelte-query";
	import { Search, Send } from "@lucide/svelte";
	import { api, errorText } from "@lib/api";
	import { auth } from "@lib/auth.svelte";
	import { BOOKS, createAction, monitorToast, updateFailed } from "@lib/actions";
	import { twMerge } from "tailwind-merge";
	import { formatDate, formatDateShort, formatRelative } from "@lib/dates";
	import { bookPosterUrl } from "@lib/posters";
	import Dialog from "@components/modals/Dialog.svelte";
	import MediaHero from "@components/shared/MediaHero.svelte";
	import MonitorSelect from "@components/shared/MonitorSelect.svelte";
	import MonitorToggle from "@components/shared/MonitorToggle.svelte";
	import StatusPill from "@components/shared/StatusPill.svelte";
	import LabelPill from "@components/shared/LabelPill.svelte";
	import Skeleton from "@components/shared/Skeleton.svelte";
	import BookCover from "@components/books/BookCover.svelte";
	import SeriesCover from "@components/books/SeriesCover.svelte";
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
		hardcoverSeriesHref,
		kindLabel,
		languageName,
		personHref,
		personPhoto,
		volumeLabel,
		type BookSeries,
		type SeriesSendPlan,
		type SeriesMonitor,
		type Volume,
	} from "@lib/music-books";
	import { toast } from "@lib/toast";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import { documentTitle } from "@lib/page-title.svelte";

	// Where a stacked BD or manga card leads: monitoring and edition are set
	// once for the whole series, and the volumes sit in a grid.
	let id = $state("");
	let tab = $state<string>("overview");
	let historyKind = $state<HistoryKind>("all");

	syncRouteQuery(
		/^\/books\/series\/\d+$/,
		(p, path) => {
			id = path.slice("/books/series/".length);
			tab = oneOf(param(p, "tab"), ["overview", "volumes", "history"], "overview");
			historyKind = oneOf(param(p, "events"), HISTORY_KINDS, "all");
		},
		() => {
			const p = new URLSearchParams();
			setParam(p, "tab", tab, "overview");
			if (tab === "history") setParam(p, "events", historyKind, "all");
			return p;
		},
	);

	const seriesQuery = createQuery<BookSeries>(() => ({
		queryKey: ["books", "series", id],
		queryFn: () => api<BookSeries>(`/books/series/${id}`),
		enabled: !!id,
		refetchInterval: (q) => (q.state.data?.hydrating ? 10_000 : false),
	}));
	let s = $derived(seriesQuery.data);
	$effect(() => documentTitle.claim(`/books/series/${id}`, [s?.title]));
	let canEdit = $derived(auth.canAddDirectly);
	// A series has no art of its own: the hero fans its first volumes, and the
	// backdrop is the front one.
	let covers = $derived((s?.cover_ids ?? []).map(bookPosterUrl));
	let cover = $derived(covers[0]);
	let out = $derived(s ? s.volumes.filter((v) => v.status !== "upcoming") : []);
	let have = $derived(out.filter((v) => v.status === "available").length);
	let wanted = $derived(out.filter((v) => v.status === "wanted").length);
	let wantedLabel = $derived(i18n.nav_count_wanted_other({ count: String(wanted) }));
	let next = $derived(s?.volumes.find((v) => v.status === "upcoming"));
	let tabTrack = $state<HTMLElement | null>(null);
	let tabs = $derived([
		{ key: "overview", label: i18n.common_overview(), n: "" },
		{ key: "volumes", label: i18n.books_volumes(), n: `${have}/${out.length}` },
		{ key: "history", label: i18n.common_history(), n: "" },
	]);

	const MONITOR: { key: SeriesMonitor; label: string }[] = [
		{ key: "all", label: i18n.books_monitor_volumes_all() },
		{ key: "future", label: i18n.books_monitor_volumes_future() },
		{ key: "none", label: i18n.books_monitor_none() },
	];

	const update = createAction<Record<string, string>>(() => ({
		run: (body) => api(`/books/series/${id}`, { method: "PATCH", body }),
		refresh: BOOKS,
		failed: updateFailed,
		succeeded: (body) => (body.monitor ? monitorToast(body.monitor !== "none") : undefined),
	}));
	const patch = (body: Record<string, string>) => update.mutate(body);
	let lastMonitor: SeriesMonitor = "all";
	function toggleMonitor() {
		if (!s) return;
		if (s.monitor === "none") patch({ monitor: lastMonitor });
		else {
			lastMonitor = s.monitor;
			patch({ monitor: "none" });
		}
	}
	// One event for the whole pass, however many volumes it searched. A series
	// has no release list of its own, so its manual search is each volume's.
	const autoSearch = createAutoSearch();
	let searchKey = $derived(`book-series:${id}`);
	let search = $derived(autoSearch.state(searchKey));
	const searchMissing = () =>
		void autoSearch.run(searchKey, {
			path: `/books/series/${id}/search-now`,
			owner: `book_series_id=${id}`,
			match: (e) => e.type === "grabbed" || !!e.book_series,
			expected: 1,
			failed: i18n.search_no_indexer_answered,
			refresh: BOOKS,
		});
	let manual = $state<Volume | null>(null);
	let skipped = $state<SeriesSendPlan["skipped"]>([]);
	let skippedOpen = $state(false);
	const sendSeries = createAction<void, SeriesSendPlan>(() => ({
		run: () => api<SeriesSendPlan>(`/books/series/${id}/send`, { method: "POST" }),
		refresh: [],
		failed: () => i18n.common_update_failed(),
		after: (_, plan) => {
			const list = plan.skipped ?? [];
			const head = i18n.books_send_series_started({ emails: String(plan.emails), volumes: String(plan.sent_volumes) });
			if (list.length === 0) {
				toast.ok(head);
				return;
			}
			skipped = list;
			toast.ok(`${head} — ${i18n.books_send_series_skipped({ n: String(list.length) })}`, {
				action: { label: i18n.books_send_series_details(), onClick: () => (skippedOpen = true) },
			});
		},
	}));
	let noDevice = $derived(!auth.user?.device_email);

	let meta = $derived.by(() => {
		if (!s) return [];
		const p = [s.author, i18n.books_volumes_out({ count: String(out.length) })];
		if (next?.release_date) p.push(i18n.books_next_volume({ n: String(next.number), date: formatDate(next.release_date) }));
		return p;
	});
	const h3 = "eyebrow text-[11px] text-fg-subtle";

	let people = $derived(
		(s ? bookPeople(s.contributors ?? []) : []).map((x) => ({
			key: `${x.role}:${x.person.name}`,
			name: x.person.name,
			photo: personPhoto(x.person, x.role),
			href: personHref(x.person),
			role: bookRoleLabel(x.role),
			note: x.languages.map((l) => languageName(l, true)).join(", "),
		})),
	);
	let detailRows = $derived.by<InfoRow[]>(() => {
		if (!s) return [];
		const rows: InfoRow[] = [
			{ label: i18n.common_type(), value: kindLabel(s.kind), mono: false },
			{ label: i18n.common_status(), value: s.ongoing ? i18n.books_ongoing() : i18n.books_completed(), mono: false },
			{ label: i18n.lookup_first_published(), value: String(s.since) },
			{ label: i18n.books_fact_published(), value: String(out.length) },
		];
		if (next) rows.push({ label: i18n.books_fact_next_volume(), value: [volumeLabel(next.number), formatDateShort(next.release_date)].filter(Boolean).join(" · "), mono: false });
		if (s.original_title) rows.push({ label: i18n.books_fact_original_title(), value: s.original_title, mono: false });
		if (s.rating) rows.push({ label: i18n.books_fact_rating(), value: `★ ${s.rating.toFixed(1)}` });
		if (s.hardcover_id)
			rows.push({
				label: "Hardcover",
				value: [{ text: String(s.hardcover_id), href: hardcoverSeriesHref(s.hardcover_slug), external: true }],
				mono: true,
			});
		return rows;
	});
	let libraryRows = $derived.by<InfoRow[]>(() => {
		if (!s) return [];
		const rows: InfoRow[] = [
			{ label: i18n.quality_profile(), value: s.quality_profile || i18n.quality_server_default() },
			{ label: i18n.action_monitor(), value: MONITOR.find((o) => o.key === s.monitor)?.label ?? "", mono: false },
			{ label: i18n.books_edition(), value: s.edition, mono: false },
			{ label: i18n.books_volumes(), value: `${have} / ${out.length}` },
		];
		if (wanted) rows.push({ label: i18n.status_wanted(), value: String(wanted), tone: "text-status-wanted" });
		rows.push({ label: i18n.common_added(), value: formatRelative(s.added_at) });
		return rows;
	});
</script>

{#if seriesQuery.isLoading || !id}
	<span class="sr-only" role="status">{i18n.common_loading()}</span>
	<div class="px-4 pt-6 md:px-8">
		<Skeleton w="80px" h={28} />
		<div class="mt-8 flex flex-col items-center gap-6 md:flex-row md:items-end">
			<div class="aspect-[2/3] w-40 animate-pulse rounded-lg bg-white/[0.06] md:w-[170px]"></div>
			<div class="flex w-full flex-col gap-3">
				<Skeleton w="60%" h={36} />
				<Skeleton w="40%" h={14} />
			</div>
		</div>
	</div>
{:else if seriesQuery.isError || !s}
	<div class="px-4 pt-6 md:px-8">
		<div class="rounded-lg border border-dashed border-status-failed/40 bg-status-failed/5 py-12 text-center">
			<p class="text-sm font-semibold text-status-failed">{i18n.books_load_series_failed()}</p>
			<p class="mt-1 text-xs text-fg-subtle">{errorText(seriesQuery.error, i18n.common_unknown_error())}</p>
		</div>
	</div>
{:else}
	<div class={twMerge(canEdit && wanted > 0 && "pb-24 md:pb-0")}>
		<MediaHero
			backdrop={cover}
			backHref="/books"
			backLabel={i18n.books_label()}
			cols="md:grid-cols-[170px_1fr] lg:grid-cols-[200px_1fr]"
			artWrap="w-40"
			labelId="series-title"
			title={s.title}
			originalTitle={s.original_title}
			facts={[kindLabel(s.kind), s.ongoing ? i18n.books_ongoing() : i18n.books_completed(), i18n.music_since({ year: String(s.since) })]}
			{meta}
			overview={s.overview}
		>
			{#snippet art()}
				<SeriesCover srcs={covers} alt={i18n.common_poster_alt({ title: s.title })} />
				{#if s.status !== "available"}
					<span class="absolute bottom-0 left-1/2 -translate-x-1/2 translate-y-1/2">
						<StatusPill status={s.status} />
					</span>
				{/if}
			{/snippet}
			{#snippet extra()}
				<div class="mt-5 max-w-[560px]">
					<div class="mb-2 font-mono text-xs text-fg-muted">
						<span class="text-fg">{have}</span> / {out.length}
						<span class="text-fg-subtle">{i18n.books_volumes_word()}</span>
						{#if wanted}
							<span class="mr-[1ch] text-fg-faint">·</span><span class="text-status-wanted">{i18n.nav_count_wanted_other({ count: String(wanted) })}</span>
						{/if}
					</div>
					<div class="flex h-[3px] w-full overflow-hidden rounded-full bg-white/[0.08]" aria-hidden="true">
						<div class="bg-status-available" style:width="{out.length ? (have / out.length) * 100 : 0}%"></div>
					</div>
				</div>
			{/snippet}
			{#snippet actions()}
				{#if auth.user?.send?.configured}
					<button
						type="button"
						onclick={() => sendSeries.mutate()}
						disabled={noDevice || sendSeries.isPending}
						title={noDevice ? i18n.books_send_series_no_device() : undefined}
						class="inline-flex h-11 w-fit items-center gap-2 rounded-lg border border-border-strong bg-white/[0.08] px-4 text-[14px] font-medium text-fg backdrop-blur-sm transition hover:bg-white/[0.14] disabled:cursor-not-allowed disabled:opacity-50"
					>
						<Send size={16} aria-hidden="true" />
						{i18n.books_send_series()}
					</button>
				{/if}
				{#if canEdit}
					<!-- Two lines from md, as on the book page: what the series follows
					     (label, select, bookmark), then the search and the menu. With
					     nothing to search the menu stays on the first line. One flow in
					     DOM order, so a phone keeps label over select + bookmark + menu;
					     the search lives in the pinned bar there. The edition is a
					     setting, not an action, and keeps its own line. -->
					<div class="@container flex flex-col gap-3">
					<div class="flex flex-wrap items-center gap-2 md:gap-x-2.5 md:gap-y-3">
						<span class="basis-full eyebrow text-[10.5px] text-fg-subtle md:basis-auto">{i18n.action_monitor()}</span>
						<MonitorSelect value={s.monitor} options={MONITOR} onChange={(v) => patch({ monitor: v })} label={i18n.action_monitor()} class="flex-1 md:flex-none" />
						<MonitorToggle monitored={s.monitor !== "none"} onToggle={toggleMonitor} pending={update.isPending} />
						{#if wanted > 0}
							<span class="hidden h-0 basis-full md:block" aria-hidden="true"></span>
							<span class="hidden md:contents">
								<SearchButtons onAuto={searchMissing} {search} count={wanted} countLabel={wantedLabel} />
							</span>
						{/if}
						<LibraryActions
							base={`/books/series/${s.id}`}
							title={s.title}
							media="books"
							queryKey="books"
							backHref="/books"
							hasFiles={have > 0}
							profile={s.quality_profile}
							removeBody={i18n.books_series_remove_body()}
							filesLabel={i18n.books_series_delete_files_label()}
						/>
					</div>
					<SearchOutcome {search} onRetry={searchMissing} class="hidden md:flex" />
					</div>
					<div class="flex flex-col gap-2 md:flex-row md:items-center md:gap-2.5">
						<span class="eyebrow text-[10.5px] text-fg-subtle">{i18n.books_edition()}</span>
						<MonitorSelect
							value={s.edition}
							options={s.editions.map((e) => ({ key: e, label: e }))}
							onChange={(v) => patch({ edition: v })}
							label={i18n.books_edition()}
							class="w-full md:w-auto"
						/>
					</div>
				{/if}
			{/snippet}
		</MediaHero>

		<nav class="sticky top-(--top-bar-height) z-10 border-b border-border bg-bg-deep/70 px-4 backdrop-blur-md saturate-150 md:px-8">
			<div bind:this={tabTrack} class="flex w-full gap-0.5 overflow-x-auto overflow-y-hidden [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
				{#each tabs as t (t.key)}
					{const active = $derived(tab === t.key)}
					<button
						type="button"
						onclick={() => (tab = t.key)}
						aria-current={active ? "page" : undefined}
						class={twMerge("relative -mb-px shrink-0 px-3 py-3.5 text-[13px] font-medium transition md:px-4", active ? "text-fg" : "text-fg-subtle hover:text-fg")}
					>
						<span>{t.label}</span>
						{#if t.n}<span class="ml-1.5 font-mono text-[11px] text-fg-subtle">{t.n}</span>{/if}
						{#if active}<span aria-hidden="true" class="absolute inset-x-3 -bottom-px h-0.5 rounded-t-sm bg-accent"></span>{/if}
					</button>
				{/each}
			</div>
		</nav>

		<div {@attach fromAction(swipeTabs, () => ({ keys: tabs.map((t) => t.key), current: tab, onChange: (k) => (tab = k), track: tabTrack }))} class="min-h-[60dvh]">
		{#if tab === "volumes"}
			<ol class="grid grid-cols-4 gap-x-2.5 gap-y-4 px-4 py-5 sm:grid-cols-5 md:grid-cols-6 md:gap-x-3 md:gap-y-5 md:px-8 md:py-6 lg:grid-cols-8">
				{#each s.volumes as v (v.number)}
					{const up = $derived(v.status === "upcoming")}
					{const missing = $derived(v.status === "wanted")}
					<li>
						<div class="relative">
							<BookCover src={bookPosterUrl(v.id)} dim={up || missing} dashed={up} class="rounded-md" />
							{#if up && v.release_date}
								<span class="absolute bottom-1.5 left-1.5"><LabelPill token="unaired" label={formatDateShort(v.release_date)} /></span>
							{:else if missing}
								<span class="absolute bottom-1.5 left-1.5"><LabelPill token="wanted" label={i18n.status_wanted()} /></span>
								{#if canEdit}
									<!-- 44px to a thumb around the 32px disc. -->
									<button
										type="button"
										onclick={() => (manual = v)}
										aria-label={i18n.series_manual_search_for({ code: volumeLabel(v.number) })}
										title={i18n.action_manual_search_ellipsis()}
										class="absolute right-0 top-0 grid h-11 w-11 place-items-center lg:h-10 lg:w-10"
									>
										<span class="grid h-8 w-8 place-items-center rounded-full border border-white/10 bg-bg-deep text-fg transition hover:bg-bg-elevated">
											<Search size={14} aria-hidden="true" />
										</span>
									</button>
								{/if}
							{/if}
						</div>
						<p class={twMerge("mt-1.5 font-mono text-[11px]", missing ? "text-status-wanted" : up ? "text-fg-subtle" : "text-fg-muted")}>
							{volumeLabel(v.number)}
						</p>
					</li>
				{/each}
			</ol>
		{:else if tab === "history"}
			<div class="px-4 py-6 md:px-8">
				<DetailHistory bookSeriesId={s.id} bind:kind={historyKind} />
			</div>
		{:else}
			<div class="grid gap-6 px-4 py-6 md:grid-cols-[1fr_260px] md:gap-7 md:px-8 lg:grid-cols-[1fr_320px] lg:gap-10">
				<section class="min-w-0" aria-labelledby="series-synopsis">
					<h2 id="series-synopsis" class={h3}>{i18n.detail_synopsis()}</h2>
					<p class="mt-3 max-w-[720px] text-sm leading-relaxed text-fg-muted [text-wrap:pretty]">
						{s.overview ?? i18n.music_no_overview()}
					</p>
					{#if people.length > 0}
						<div class="my-5 h-px bg-border"></div>
						<h3 class="mb-3 {h3}">{i18n.books_contributors()}</h3>
						<PeopleGrid {people} dense />
					{/if}
				</section>
				<aside class="flex min-w-0 flex-col gap-4">
					<InfoCard id="series-details" title={i18n.common_details()} rows={detailRows} />
					<InfoCard id="series-library" title={i18n.nav_library()} rows={libraryRows} />
				</aside>
			</div>
		{/if}
		</div>

		{#if canEdit && wanted > 0}
			<PhoneActionBar label={i18n.books_actions()}>
				{#snippet above()}
					<SearchOutcome {search} onRetry={searchMissing} onDismiss={() => autoSearch.dismiss(searchKey)} />
				{/snippet}
				<SearchButtons bar onAuto={searchMissing} {search} count={wanted} countLabel={wantedLabel} />
			</PhoneActionBar>
		{/if}
	</div>

	{#if canEdit}
		<Modal
			open={!!manual}
			title={manual ? i18n.manual_search_scope({ scope: `${s.title} · ${volumeLabel(manual.number)}` }) : ""}
			size="4xl"
			onClose={() => (manual = null)}
		>
			{#if manual}
				<ReleasesTable
					searchPath={`/books/${manual.id}/search`}
					grabPath={`/books/${manual.id}/grab`}
					queryKey={["releases", "book", manual.id, "all"]}
					existingCount={0}
					enabled
					onGrabbed={() => (manual = null)}
					media="books"
				/>
			{/if}
		</Modal>
	{/if}
{/if}

<Dialog
	open={skippedOpen}
	title={i18n.books_send_series_skipped_title()}
	size="lg"
	onClose={() => (skippedOpen = false)}
	actions={[{ label: i18n.common_close(), variant: "ghost", autofocus: true }]}
>
	<ul class="grid gap-1.5 text-sm text-fg-muted">
		{#each skipped as sk (sk.book_id)}
			<li><span class="text-fg">{sk.title}</span> — {sk.reason}</li>
		{/each}
	</ul>
</Dialog>
