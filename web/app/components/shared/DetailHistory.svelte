<script lang="ts" module>
	import type { ActivityType } from "@lib/types";

	export const HISTORY_KINDS = ["all", "downloads", "library", "searches"] as const;
	export type HistoryKind = (typeof HISTORY_KINDS)[number];

	// Exhaustive, so a new event type has to be filed under a chip.
	const KIND_OF: Record<ActivityType, Exclude<HistoryKind, "all">> = {
		grabbed: "downloads",
		grab_widened: "downloads",
		download_completed: "downloads",
		download_failed: "downloads",
		download_cancelled: "downloads",
		download_replaced: "downloads",
		imported: "downloads",
		import_failed: "downloads",
		import_held_for_review: "downloads",
		searched: "searches",
		added: "library",
		file_renamed: "library",
		file_removed: "library",
		reidentified: "library",
		metadata_refreshed: "library",
		monitoring_changed: "library",
		request_approved: "library",
		drift_detected: "library",
		drift_confirmed: "library",
		drift_reverted: "library",
		drift_recovered: "library",
		transcode_completed: "library",
		transcode_failed: "library",
		transcode_rejected: "library",
	};

	const TYPES_OF = (kind: HistoryKind) =>
		(Object.keys(KIND_OF) as ActivityType[]).filter((t) => KIND_OF[t] === kind);
</script>

<script lang="ts">
	import DownloadButton from "@components/shared/DownloadButton.svelte";
	import { createInfiniteQuery } from "@tanstack/svelte-query";
	import { SvelteSet } from "svelte/reactivity";
	import { Activity, ChevronRight } from "@lucide/svelte";
	import { twMerge } from "tailwind-merge";
	import { api, errorText } from "@lib/api";
	import {
		EVENT_MARKS,
		eventSubject,
		monitoringDetail,
		widenDetail,
	} from "@lib/activity-event";
	import { formatRelative, formatDateTime } from "@lib/dates";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import type { ActivityEvent, ActivityList } from "@lib/types";

	// Exactly one owner: the page's own title. A series, an artist and a book
	// series also take in the rows of their episodes, albums and volumes.
	// `kind` is bound by the page, which keeps it in its query string.
	let {
		movieId,
		seriesId,
		artistId,
		bookId,
		bookSeriesId,
		kind = $bindable("all"),
	}: {
		movieId?: number;
		seriesId?: number;
		artistId?: number;
		bookId?: number;
		bookSeriesId?: number;
		kind?: HistoryKind;
	} = $props();

	let filter = $derived(
		movieId !== undefined
			? `movie_id=${movieId}`
			: seriesId !== undefined
				? `series_id=${seriesId}`
				: artistId !== undefined
					? `artist_id=${artistId}`
					: bookId !== undefined
						? `book_id=${bookId}`
						: `book_series_id=${bookSeriesId}`,
	);

	// The filter goes to the server: a wanted title is searched every few
	// hours, and a page of its newest events can be searches alone.
	const KIND_LABEL: Record<HistoryKind, () => string> = {
		all: i18n.lc_all,
		downloads: i18n.detail_history_kind_downloads,
		library: i18n.detail_history_kind_library,
		searches: i18n.detail_history_kind_searches,
	};

	const PAGE = 200;

	const q = createInfiniteQuery<
		ActivityList,
		Error,
		{ pages: ActivityList[]; pageParams: (string | null)[] },
		readonly [string, string, HistoryKind],
		string | null
	>(() => ({
		queryKey: ["detail-history", filter, kind] as const,
		queryFn: ({ pageParam }) => {
			const p = new URLSearchParams(filter);
			p.set("limit", String(PAGE));
			if (kind !== "all") for (const t of TYPES_OF(kind)) p.append("type", t);
			if (pageParam) p.set("cursor", pageParam);
			return api<ActivityList>(`/activity?${p.toString()}`);
		},
		initialPageParam: null,
		getNextPageParam: (last) => last.next_cursor ?? undefined,
		// A refetch replays every loaded page, one request each.
		refetchOnWindowFocus: false,
	}));

	function release(event: ActivityEvent): string {
		const p = event.payload ?? {};
		const v = p.release_title;
		return typeof v === "string" ? v : "";
	}

	function size(event: ActivityEvent): string {
		const p = event.payload ?? {};
		const v = p.size;
		return typeof v === "string" ? v : "";
	}

	// The subject's title is the page we are already on, so only its
	// qualifier carries anything here: which episode, which season, how many,
	// or which album, which volume, which slot.
	const scope = (event: ActivityEvent) => eventSubject(event).detail;
	const detail = (event: ActivityEvent) =>
		widenDetail(event) || release(event) || monitoringDetail(event);

	// Consecutive events that would read the same (type, scope and release)
	// fold into one row: eighteen searches in a row say no more than one.
	type Run = { id: number; first: ActivityEvent; oldest: ActivityEvent; events: ActivityEvent[] };
	const sameRow = (a: ActivityEvent, b: ActivityEvent) =>
		a.type === b.type && scope(a) === scope(b) && detail(a) === detail(b);

	let events = $derived(q.data?.pages.flatMap((p) => p.events) ?? []);
	// `idle` counts the trailing pages that only lengthened the last run, which
	// leave the end of the list where it was.
	let folded = $derived.by(() => {
		const runs: Run[] = [];
		let idle = 0;
		for (const page of q.data?.pages ?? []) {
			const before = runs.length;
			for (const e of page.events) {
				const last = runs.at(-1);
				if (last && sameRow(last.first, e)) {
					last.events.push(e);
					last.oldest = e;
				} else runs.push({ id: e.id, first: e, oldest: e, events: [e] });
			}
			idle = runs.length > before ? 0 : idle + 1;
		}
		return { runs, idle };
	});
	let runs = $derived(folded.runs);
	// Past two such pages the next one waits for a click, or a run of searches
	// as long as the title's life would load it whole on open.
	let stalled = $derived(folded.idle >= 2);

	// A click reads on until an event other than the run's shows up, ten pages
	// at most, rather than one page of the same run per click.
	let loadingOlder = $state(false);
	async function loadOlder() {
		loadingOlder = true;
		const start = runs.length;
		try {
			for (let i = 0; i < 10 && q.hasNextPage && runs.length === start; i++) {
				await q.fetchNextPage();
				if (q.isFetchNextPageError) break;
			}
		} finally {
			loadingOlder = false;
		}
	}

	// Older pages load as the list's end comes into view, as on Activity. The
	// effect also re-runs on every page: folded runs can leave the end on
	// screen, and an observer reports a change of visibility, not a state.
	let sentinel = $state<HTMLDivElement | null>(null);
	$effect(() => {
		const el = sentinel;
		void events.length;
		if (!el) return;
		const io = new IntersectionObserver((entries) => {
			if (entries[0]?.isIntersecting && q.hasNextPage && !q.isFetchingNextPage) {
				q.fetchNextPage();
			}
		});
		io.observe(el);
		return () => io.disconnect();
	});

	// An opened run is remembered by the events it held, so it stays open when
	// a newer event joins it and changes its key.
	const open = new SvelteSet<number>();
	const isOpen = (run: Run) => run.events.some((e) => open.has(e.id));
	function toggle(run: Run) {
		if (isOpen(run)) for (const e of run.events) open.delete(e.id);
		else open.add(run.first.id);
	}

	const markOf = (event: ActivityEvent) =>
		EVENT_MARKS[event.type] ?? {
			icon: Activity,
			bg: "bg-surface-2",
			fg: "text-fg-muted",
			label: event.type.toUpperCase(),
		};
</script>

{#snippet when(iso: string)}
	<time
		datetime={iso}
		title={formatDateTime(iso)}
		class="font-mono text-[11px] text-fg-subtle"
	>
		{formatRelative(iso)}
	</time>
{/snippet}

{#snippet row(event: ActivityEvent, nested: boolean)}
	{const mark = $derived(markOf(event))}
	{const sc = $derived(scope(event))}
	{const rel = $derived(detail(event))}
	<li
		class={twMerge(
			"grid grid-cols-[28px_1fr_auto_auto] items-center gap-4 border-b border-border px-4 py-3 last:border-b-0",
			nested && "bg-bg-card/40 py-2 pl-12",
		)}
	>
		<span
			class={`grid h-6 w-6 place-items-center rounded-sm ${mark.bg} ${mark.fg}`}
		>
			<mark.icon size={13} aria-hidden="true" />
		</span>
		<div class="min-w-0">
			<div class="font-mono text-[10px] tracking-[0.1em] text-fg-subtle">
				{mark.label}
			</div>
			{#if sc && !nested}
				<div class="mt-0.5 truncate font-mono text-[11.5px] text-fg">
					{sc}
				</div>
			{/if}
			{#if rel && !nested}
				<div class="mt-0.5 truncate font-mono text-[11.5px] text-fg-muted">
					{rel}
				</div>
			{/if}
		</div>
		{@render when(event.created_at)}
		<span class="flex items-center gap-2 font-mono text-[11px] text-fg-subtle">
			{size(event)}
			{#if event.download_id}<DownloadButton id={event.download_id} />{/if}
		</span>
	</li>
{/snippet}

{#if q.isLoading || events.length > 0 || kind !== "all"}
	<!-- The Activity toolbar's chip strip, one choice at a time: each chip is a
	     slice of the same feed, and "all" is the way back. -->
	<div
		role="radiogroup"
		aria-label={i18n.detail_history_kind_filter()}
		class="mb-3 inline-flex max-w-full items-center gap-0.5 overflow-x-auto rounded-md border border-border bg-bg-elevated p-[3px] [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
	>
		{#each HISTORY_KINDS as k (k)}
			<label
				class="inline-flex h-11 shrink-0 cursor-pointer items-center whitespace-nowrap rounded-sm px-2.5 font-mono text-[11px] lowercase text-fg-subtle transition hover:text-fg has-[:checked]:bg-accent-soft has-[:checked]:text-accent-text has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-accent lg:h-7"
			>
				<input
					type="radio"
					name="detail-history-kind"
					value={k}
					checked={kind === k}
					onchange={() => (kind = k)}
					class="sr-only"
				/>
				{KIND_LABEL[k]()}
			</label>
		{/each}
	</div>
{/if}

{#if q.isLoading}
	<ul aria-hidden="true" class="flex flex-col gap-2">
		{#each Array(5) as _}
			<li
				class="h-14 animate-pulse rounded-md bg-bg-card/50 motion-reduce:animate-none"
			></li>
		{/each}
	</ul>
{:else if q.isError && !q.data}
	<div
		role="alert"
		class="rounded-lg border border-dashed border-status-failed/40 bg-status-failed/5 py-10 text-center text-sm text-status-failed"
	>
		{errorText(q.error, i18n.detail_history_failed())}
	</div>
{:else if events.length === 0}
	<div
		class="rounded-lg border border-dashed border-border bg-bg-elevated/40 py-12 text-center"
	>
		<Activity
			size={28}
			class="mx-auto mb-3 text-fg-faint"
			aria-hidden="true"
		/>
		<p class="text-sm font-medium text-fg">{i18n.common_no_history()}</p>
		<p class="mt-1 text-xs text-fg-muted">
			{i18n.activity_history_help()}
		</p>
	</div>
{:else}
	<!-- biome-ignore lint/a11y/noRedundantRoles: Safari's VoiceOver drops the list role from a list-style: none list -->
	<ul role="list" class="overflow-hidden rounded-lg border border-border bg-bg-elevated">
		{#each runs as run (run.id)}
			{#if run.events.length === 1}
				{@render row(run.first, false)}
			{:else}
				{const first = $derived(run.first)}
				{const oldest = $derived(run.oldest)}
				{const mark = $derived(markOf(first))}
				{const sc = $derived(scope(first))}
				{const rel = $derived(detail(first))}
				{const expanded = $derived(isOpen(run))}
				{const partial = $derived(q.hasNextPage && run === runs.at(-1))}
				<li class="border-b border-border last:border-b-0">
					<button
						type="button"
						onclick={() => toggle(run)}
						aria-expanded={expanded}
						class="grid w-full cursor-pointer grid-cols-[28px_1fr_auto_auto] items-center gap-4 px-4 py-3 text-left transition hover:bg-bg-card/50"
					>
						<span
							class={`grid h-6 w-6 place-items-center rounded-sm ${mark.bg} ${mark.fg}`}
						>
							<mark.icon size={13} aria-hidden="true" />
						</span>
						<div class="min-w-0">
							<div class="font-mono text-[10px] tracking-[0.1em] text-fg-subtle">
								{mark.label}
							</div>
							{#if sc}
								<div class="mt-0.5 truncate font-mono text-[11.5px] text-fg">
									{sc}
								</div>
							{/if}
							{#if rel}
								<div class="mt-0.5 truncate font-mono text-[11.5px] text-fg-muted">
									{rel}
								</div>
							{/if}
							<div class="mt-0.5 font-mono text-[11.5px] text-fg-muted">
								{partial
									? i18n.detail_history_repeats_partial({ count: run.events.length })
									: i18n.detail_history_repeats({
											count: run.events.length,
											when: formatRelative(oldest.created_at),
										})}
							</div>
						</div>
						{@render when(first.created_at)}
						<ChevronRight
							size={14}
							aria-hidden="true"
							class={twMerge(
								"text-fg-subtle transition-transform motion-reduce:transition-none",
								expanded && "rotate-90",
							)}
						/>
					</button>
					{#if expanded}
						<!-- biome-ignore lint/a11y/noRedundantRoles: Safari's VoiceOver drops the list role from a list-style: none list -->
						<ul role="list" class="border-t border-border">
							{#each run.events as event (event.id)}
								{@render row(event, true)}
							{/each}
						</ul>
					{/if}
				</li>
			{/if}
		{/each}
	</ul>
	{#if q.isFetchNextPageError}
		<div role="alert" class="mt-3 flex items-center justify-center gap-3 text-xs text-status-failed">
			{errorText(q.error, i18n.detail_history_failed())}
			<button
				type="button"
				onclick={() => q.fetchNextPage()}
				class="inline-flex h-11 items-center rounded-md border border-border bg-bg-elevated px-3 text-fg-muted transition hover:text-fg lg:h-8"
			>
				{i18n.common_retry()}
			</button>
		</div>
	{:else if q.hasNextPage && (stalled || loadingOlder)}
		<div class="mt-3 flex justify-center">
			<button
				type="button"
				onclick={loadOlder}
				disabled={loadingOlder}
				class="inline-flex h-11 items-center rounded-md border border-border bg-bg-elevated px-4 text-xs text-fg-muted transition hover:text-fg disabled:opacity-60 lg:h-8"
			>
				{loadingOlder ? i18n.common_loading_more() : i18n.detail_history_show_older()}
			</button>
		</div>
	{:else if q.hasNextPage}
		<div bind:this={sentinel} class="h-10">
			{#if q.isFetchingNextPage}
				<p class="py-3 text-center text-xs text-fg-subtle">
					{i18n.common_loading()}
				</p>
			{/if}
		</div>
	{/if}
{/if}
