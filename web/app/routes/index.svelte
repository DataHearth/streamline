<script lang="ts">
	import { createQuery } from "@tanstack/svelte-query";
	import { api, PAGE_LIMIT, type Paginated } from "@lib/api";
	import { LIBRARY_SUMMARY_KEY, pollWhileFailed, SILENT } from "@lib/query";
	import { auth } from "@lib/auth.svelte";
	import type {
		DownloadQueue,
		ImportScanList,
		LibraryArrivals,
		LibrarySummary,
		MediaRequest,
		Movie,
		SystemInfo,
		UpcomingList as UpcomingResponse,
	} from "@lib/types";
	import ArrivalsShelf from "@components/dashboard/ArrivalsShelf.svelte";
	import NeedsYou, { type NeedItem } from "@components/dashboard/NeedsYou.svelte";
	import MyRequests from "@components/dashboard/MyRequests.svelte";
	import LibraryLedger from "@components/dashboard/LibraryLedger.svelte";
	import LiveQueuePanel from "@components/dashboard/LiveQueuePanel.svelte";
	import UpcomingList from "@components/shared/UpcomingList.svelte";
	import { next30Range, upcomingEvents } from "@lib/calendar";
	import { freeSpace, ledgerEntries } from "@lib/dashboard";
	import { entryHeading } from "@lib/activity-touch";
	import { KIND_CHIPS, KIND_MEDIA } from "@lib/requests-touch";
	import { changeCountsQuery } from "@lib/metadata-changes";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// Nothing on the dashboard raises the global loading bar (`meta.silent`):
	// it is a glance, every panel has its own skeleton, and the queue below
	// polls on a timer nobody asked for. A ledger list that fails says so on
	// its own line.

	// What landed, across the four media. Polled slowly: an import is not an
	// event anyone waits on from here.
	const arrivalsQuery = createQuery<LibraryArrivals>(() => ({
		queryKey: ["library", "recent"],
		queryFn: () => api<LibraryArrivals>("/library/recent?limit=24"),
		refetchInterval: 60000,
		meta: SILENT,
	}));

	// The ledger's figures, counted server-side in each library's own unit.
	// lib/query.ts refreshes them with every library it invalidates.
	const summaryQuery = createQuery<LibrarySummary>(() => ({
		queryKey: LIBRARY_SUMMARY_KEY,
		queryFn: () => api<LibrarySummary>("/library/summary"),
		refetchInterval: pollWhileFailed,
		meta: SILENT,
	}));

	// The movies whose import gave up, for whoever can act on them: `total` is
	// the count, the page the titles named under it.
	const failedQuery = createQuery<Paginated<Movie>>(() => ({
		queryKey: ["movies", "failed"],
		queryFn: () => api<Paginated<Movie>>(`/movies?status=failed&limit=${PAGE_LIMIT}`),
		enabled: auth.canAddDirectly,
		refetchInterval: pollWhileFailed,
		meta: SILENT,
	}));

	// A reviewer reads the pending ones off it; a request_only member gets
	// only their own, which is what their panel lists.
	const requestsQuery = createQuery<Paginated<MediaRequest>>(() => ({
		queryKey: ["requests", "dashboard"],
		queryFn: () => api<Paginated<MediaRequest>>("/requests?limit=100"),
		enabled: !!auth.user,
		meta: SILENT,
	}));

	// No status filter on the wire: imports have no counts endpoint and the
	// newest hundred always hold every scan still awaiting review (see
	// lib/nav-counts).
	const changeCounts = changeCountsQuery();
	const importsQuery = createQuery<ImportScanList>(() => ({
		queryKey: ["imports", "dashboard"],
		queryFn: () => api<ImportScanList>("/library/imports?limit=100"),
		enabled: auth.isAdmin,
		meta: SILENT,
	}));

	const upcomingQuery = createQuery<UpcomingResponse>(() => ({
		queryKey: ["calendar", "upcoming", 30],
		queryFn: () => {
			const { from, to } = next30Range();
			return api<UpcomingResponse>(
				`/calendar/upcoming?from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`,
			);
		},
		meta: SILENT,
	}));

	const systemQuery = createQuery<SystemInfo>(() => ({
		queryKey: ["system", "info"],
		queryFn: () => api<SystemInfo>("/system/info"),
		enabled: auth.isAdmin,
		meta: SILENT,
	}));

	// The live queue. Activity polls this every 2s because it is the page you
	// watch; the dashboard is a glance, so it settles for 10.
	const queueQuery = createQuery<DownloadQueue>(() => ({
		queryKey: ["activity", "queue"],
		queryFn: () => api<DownloadQueue>("/activity/queue"),
		refetchInterval: 10000,
		meta: SILENT,
	}));

	let queue = $derived(queueQuery.data?.items ?? []);
	let requests = $derived(requestsQuery.data?.items ?? []);
	let arrivals = $derived(arrivalsQuery.data?.items ?? []);
	let upcoming = $derived(upcomingEvents(upcomingQuery.data));

	let askingSummary = $state(false);
	async function askSummary() {
		askingSummary = true;
		await summaryQuery.refetch();
		askingSummary = false;
	}
	let ledger = $derived(ledgerEntries(summaryQuery, askingSummary, askSummary));

	const word = (count: number, one: () => string, other: () => string) => (count === 1 ? one : other)();

	// What waits on the person looking, in the order it blocks something: a
	// held download is stuck until someone decides, then the people waiting on
	// a request, then a scan nobody has reviewed, then grabs that gave up.
	// Held downloads and imports are an admin's to resolve; any reviewer
	// answers requests. Absent when it is zero, so a quiet day shows nothing.
	let needs = $derived.by<NeedItem[]>(() => {
		if (!auth.canAddDirectly) return [];
		const out: NeedItem[] = [];
		if (auth.isAdmin) {
			const held = queue.filter((q) => q.status === "held");
			if (held.length)
				out.push({
					key: "held",
					count: held.length,
					label: word(held.length, i18n.dash_needs_held_one, i18n.dash_needs_held_other),
					detail: held.map(entryHeading).join(" · "),
					href: "/activity",
					token: "held",
				});
		}
		const pending = requests.filter((r) => r.status === "pending");
		if (pending.length)
			out.push({
				key: "requests",
				count: pending.length,
				label: word(pending.length, i18n.dash_needs_requests_one, i18n.dash_needs_requests_other),
				detail: KIND_CHIPS.flatMap(({ key, label }) => {
					if (key === "all") return [];
					const n = pending.filter((r) => KIND_MEDIA[key].includes(r.media_type)).length;
					return n ? [`${label} ${n}`] : [];
				}).join(" · "),
				href: "/requests",
				token: "wanted",
			});
		if (auth.isAdmin) {
			const scans = (importsQuery.data?.items ?? []).filter((s) => s.status === "awaiting_review");
			if (scans.length)
				out.push({
					key: "imports",
					count: scans.length,
					label: word(scans.length, i18n.dash_needs_imports_one, i18n.dash_needs_imports_other),
					detail: scans.map((s) => s.source_path).join(" · "),
					href: scans.length === 1 && scans[0] ? `/imports/${scans[0].id}` : "/imports",
					token: "wanted",
				});
			const ch = changeCounts.data;
			if (ch?.total)
				out.push({
					key: "changes",
					count: ch.total,
					label: word(ch.total, i18n.dash_needs_changes_one, i18n.dash_needs_changes_other),
					detail: (
						[
							[ch.music, i18n.music_label],
							[ch.series, i18n.settings_series],
							[ch.movies, i18n.movies_label],
							[ch.books, i18n.books_label],
						] as const
					)
						.filter(([n]) => n > 0)
						.map(([n, label]) => `${label()} ${n}`)
						.join(" · "),
					href: "/metadata-changes",
					token: "wanted",
				});
		}
		const failed = failedQuery.data;
		if (failed?.total)
			out.push({
				key: "failed",
				count: failed.total,
				label: word(failed.total, i18n.dash_needs_failed_one, i18n.dash_needs_failed_other),
				detail: failed.items.map((m) => m.title).join(" · "),
				href: "/movies?status=failed",
				token: "failed",
			});
		return out;
	});

	let isRequester = $derived(!!auth.user && !auth.canAddDirectly);
	let hasTop = $derived(isRequester ? requests.length > 0 : needs.length > 0);
</script>

{#snippet top()}
	{#if isRequester}
		<MyRequests {requests} />
	{:else}
		<NeedsYou items={needs} />
	{/if}
{/snippet}

<div class="flex flex-col gap-8 pb-8 md:gap-10 md:pb-12">
	<ArrivalsShelf
		{arrivals}
		loading={arrivalsQuery.isLoading}
		error={arrivalsQuery.isError}
		top={hasTop ? top : undefined}
	/>

	<div class="mx-auto w-full max-w-7xl px-4 md:px-8">
		<LibraryLedger
			entries={ledger}
			free={auth.isAdmin ? freeSpace(systemQuery.data) || undefined : undefined}
		/>
	</div>

	<div class="mx-auto w-full max-w-7xl px-4 md:px-8">
		{#if isRequester}
			<UpcomingList
				events={upcoming.slice(0, 5)}
				title={i18n.series_upcoming()}
				seeAllHref="/calendar"
			/>
		{:else}
			<section
				class="grid grid-cols-1 gap-6 lg:grid-cols-[1.4fr_1fr] lg:gap-4"
				aria-label={i18n.nav_operations()}
			>
				<LiveQueuePanel {queue} />
				<UpcomingList
					events={upcoming.slice(0, 4)}
					title={i18n.series_upcoming()}
					seeAllHref="/calendar"
					stretch
				/>
			</section>
		{/if}
	</div>
</div>
