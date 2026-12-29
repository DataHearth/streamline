<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import { roleLabel } from "@lib/roles";
	import { onMount } from "svelte";
	import {
		LayoutDashboard,
		Film,
		Tv,
		Music,
		BookMarked,
		FolderInput,
		CalendarDays,
		Inbox,
		Settings,
		LogOut,
		ListVideo,
		Magnet,
		Replace,
		ChartColumn,
		RefreshCw,
	} from "@lucide/svelte";
	import { isActive as routifyIsActive } from "@roxi/routify";
	import { createQuery } from "@tanstack/svelte-query";
	import { api } from "@lib/api";
	import { NAV_POLL_MS, SILENT } from "@lib/query";
	import { auth } from "@lib/auth.svelte";
	import { twMerge } from "tailwind-merge";
	import {
		activityFeatures,
		torrentCountsQuery,
		transcodeCountsQuery,
		activityCurrent,
		type IsActiveFn,
	} from "@lib/activity-nav";
	import { changeCountsQuery } from "@lib/metadata-changes";
	import { navCountsQuery, type NavDot } from "@lib/nav-counts";
	import type {
		MovieCounts,
		TVShowCounts,
		RequestCounts,
		PendingList,
		SystemInfo,
	} from "@lib/types";
	import Avatar from "./Avatar.svelte";
	import type { ArtistCounts, BookCounts } from "@lib/music-books";
	import { m as i18n } from "@lib/paraglide/messages.js";

	const systemQuery = createQuery<SystemInfo>(() => ({
		queryKey: ["system", "info"],
		queryFn: () => api<SystemInfo>("/system/info"),
		enabled: auth.isAdmin,
		meta: SILENT,
		retry: false,
	}));
	let version = $derived(systemQuery.data?.version ?? null);

	let isActiveFn = $state<IsActiveFn>(() => false);
	onMount(() => routifyIsActive.subscribe((fn) => (isActiveFn = fn)));

	const countsQuery = createQuery<MovieCounts>(() => ({
		queryKey: ["movies", "counts"],
		queryFn: () => api<MovieCounts>("/movies/counts"),
		meta: SILENT,
		retry: false,
	}));
	let moviesCount = $derived(countsQuery.data?.total ?? null);

	const seriesCountsQuery = createQuery<TVShowCounts>(() => ({
		queryKey: ["series", "counts"],
		queryFn: () => api<TVShowCounts>("/series/counts"),
		meta: SILENT,
		retry: false,
	}));
	let seriesCount = $derived(seriesCountsQuery.data?.total ?? null);

	const musicCountsQuery = createQuery<ArtistCounts>(() => ({
		queryKey: ["music", "artists", "counts"],
		queryFn: () => api<ArtistCounts>("/music/artists/counts"),
		meta: SILENT,
		retry: false,
	}));
	let musicCount = $derived(musicCountsQuery.data?.total ?? null);

	const booksCountsQuery = createQuery<BookCounts>(() => ({
		queryKey: ["books", "counts"],
		queryFn: () => api<BookCounts>("/books/counts"),
		meta: SILENT,
		retry: false,
	}));
	let booksCount = $derived(booksCountsQuery.data?.total ?? null);

	const requestCountsQuery = createQuery<RequestCounts>(() => ({
		queryKey: ["requests", "counts"],
		queryFn: () => api<RequestCounts>("/requests/counts"),
		meta: SILENT,
		retry: false,
	}));
	let pendingRequests = $derived(requestCountsQuery.data?.pending ?? 0);

	// Adopted-torrent proposals awaiting an admin decision.
	const pendingQuery = createQuery<PendingList>(() => ({
		// One row is enough: the badge reads `total`. Its own key under the
		// activity page's prefix, so invalidating ["activity", "pending"] still
		// refreshes it while the two shapes never share a cache entry.
		queryKey: ["activity", "pending", "count"],
		queryFn: () => api<PendingList>("/activity/pending?limit=1"),
		meta: SILENT,
		enabled: auth.isAdmin,
		retry: false,
		refetchInterval: NAV_POLL_MS,
	}));
	let pendingAdoptions = $derived(pendingQuery.data?.total ?? 0);

	const libraryItems = [
		{ label: i18n.nav_dashboard(), href: "/", icon: LayoutDashboard },
		{ label: i18n.movies_label(), href: "/movies", icon: Film },
		{ label: i18n.settings_series(), href: "/series", icon: Tv },
		{ label: i18n.music_label(), href: "/music", icon: Music },
		{ label: i18n.books_label(), href: "/books", icon: BookMarked },
	];
	let opsItems = $derived([
		...(auth.isAdmin
			? [{ label: i18n.imports_label(), href: "/imports", icon: FolderInput }]
			: []),
		{ label: i18n.common_calendar(), href: "/calendar", icon: CalendarDays },
		{ label: i18n.requests_label(), href: "/requests", icon: Inbox },
		...(auth.isAdmin
			? [{ label: i18n.stats_label(), href: "/stats", icon: ChartColumn }]
			: []),
	]);

	// Activity's three routes each sit as their own top-level row — no parent to
	// fold, so the destination is always one click away. Torrents and
	// transcoding are admin-only and each shown only while its feature is on,
	// which is why this list is derived rather than constant.
	const features = activityFeatures();
	let activityLinks = $derived([
		{ label: i18n.activity_queue_history(), href: "/activity", icon: ListVideo },
		...(features.torrents
			? [{ label: i18n.torrent_label(), href: "/torrents", icon: Magnet }]
			: []),
		...(features.transcoding
			? [
					{
						label: i18n.transcode_label(),
						href: "/transcoding",
						icon: Replace,
					},
				]
			: []),
		...(auth.isAdmin
			? [{ label: i18n.nav_metadata_changes(), href: "/metadata-changes", icon: RefreshCw }]
			: []),
	]);
	const changeCounts = changeCountsQuery();
	let pendingChanges = $derived(changeCounts.data?.total ?? 0);
	const torrentCounts = torrentCountsQuery();
	const transcodeCounts = transcodeCountsQuery();
	// Shares the page keys the other nav surfaces already ride, so the pills
	// cost no poll of their own.
	const navCounts = navCountsQuery();

	// One pill per row, not one per status: four queue dots and three torrent
	// dots leave no room for the label they annotate. The per-status
	// breakdown lives on the page itself.
	let queuePills = $derived<NavDot[]>(
		[
			{
				key: "queue",
				label: i18n.activity_queue_history(),
				count: navCounts.queueDots.reduce((sum, d) => sum + d.count, 0),
				dot: "downloading",
			},
		].filter((p) => p.count > 0),
	);

	let torrentPills = $derived<NavDot[]>(
		[
			{
				key: "torrents",
				label: i18n.status_downloading(),
				// Only what is moving. Seeding and stalled are on the page's own
				// filter row; a nav row that counted them would say 5 when one torrent
				// is actually fetching.
				count: torrentCounts.counts.downloading ?? 0,
				dot: "downloading",
			},
		].filter((p) => p.count > 0),
	);

	// Running first — it is the only transcode state that is actually consuming
	// the box. Failed comes second because it is the one waiting on a person;
	// queued says nothing a running count doesn't imply.
	let transcodePills = $derived<NavDot[]>(
		[
			{
				key: "running",
				label: i18n.lc_running(),
				count: transcodeCounts.counts.running,
				dot: "running",
			},
			{
				key: "failed",
				label: i18n.lc_failed(),
				count: transcodeCounts.counts.failed,
				dot: "failed",
			},
		].filter((p) => p.count > 0),
	);

	let importPills = $derived<NavDot[]>(
		[
			{
				key: "running",
				label: i18n.lc_running(),
				count: navCounts.imports?.running ?? 0,
				dot: "downloading",
			},
			{
				key: "awaiting_review",
				label: i18n.common_awaiting_review(),
				count: navCounts.imports?.awaiting_review ?? 0,
				dot: "wanted",
			},
		].filter((p) => p.count > 0),
	);

	let role = $derived(roleLabel(auth.user?.role ?? "member"));

	async function signOut() {
		try {
			await fetch("/auth/logout", {
				method: "POST",
				credentials: "same-origin",
			});
		} finally {
			window.location.href = "/login";
		}
	}

	const itemBase =
		"group relative flex items-center gap-3 overflow-hidden rounded-md px-2.5 py-2 text-[13.5px] font-medium transition-colors duration-150";
	const itemInactive =
		"text-fg-muted hover:bg-surface hover:text-fg";
	const itemActive =
		"bg-accent-soft text-accent-text before:absolute before:-left-3.5 before:top-1/2 before:-translate-y-1/2 before:h-4 before:w-[3px] before:rounded-r-full before:bg-accent";

</script>

<!-- One vocabulary for every nav count: a status dot and its number, omitted
     when zero, so a settled row stays quiet. Declared before the nav that
     renders it — a snippet is not hoisted, and one defined below its
     {@render} throws "dotPills is not defined" at mount. -->
{#snippet dotPills(pills: NavDot[])}
	{#if pills.length > 0}
		<span
			class="flex shrink-0 items-center gap-1.5 font-mono text-[10px] tabular-nums leading-none text-fg-subtle"
		>
			{#each pills as p (p.key)}
				<span class="flex items-center gap-[3px]" title="{p.count} {p.label}">
					<span
						class="h-[5px] w-[5px] rounded-full"
						style:background-color="var(--status-{p.dot})"
					></span>
					{p.count}
				</span>
			{/each}
		</span>
	{/if}
{/snippet}


<aside
	class="sticky top-0 hidden h-dvh w-64 shrink-0 flex-col gap-3.5 border-r border-border bg-bg-elevated px-3.5 pb-5 pt-[calc(1.25rem+env(safe-area-inset-top))] lg:flex"
	aria-label={i18n.nav_primary_navigation()}
>
	<div class="px-2 pb-2 pt-1">
		<a
			href="/"
			aria-label={i18n.nav_home_dashboard()}
			class="flex items-center gap-3 rounded-md transition hover:opacity-90"
		>
			<img
				src="/static/images/icon-maskable-512.png"
				alt=""
				class="h-9 w-9 rounded-md object-cover shadow-sm ring-1 ring-border"
			/>
			<div class="min-w-0">
				<div class="text-[15px] font-semibold leading-tight tracking-tight text-fg">
					streamline
				</div>
				<div class="mt-px eyebrow text-[10px] text-fg-subtle">
					backstage
				</div>
			</div>
		</a>
	</div>

	<nav
		aria-label={i18n.nav_primary()}
		class="flex min-h-0 flex-1 flex-col gap-0.5 overflow-y-auto pr-0.5"
	>
		<div
			class="px-2 pb-1 pt-2 eyebrow text-[10px] text-fg-subtle"
		>
			{i18n.nav_library()}
		</div>
		<ul class="flex flex-col gap-px pb-3">
			{#each libraryItems as item (item.href)}
				{const active =
					$derived(item.href === "/"
						? isActiveFn("/", {}, { recursive: false })
						: isActiveFn(item.href))}
				<li>
					<a
						href={item.href}
						aria-current={active ? "page" : undefined}
						class={twMerge(itemBase, active ? itemActive : itemInactive)}
					>
						<item.icon size={18} class="shrink-0" />
						<span class="flex-1 truncate">{item.label}</span>
						{#if item.href === "/movies" && moviesCount !== null}
							<span
								class={twMerge(
									"shrink-0 font-mono text-[10.5px] tabular-nums",
									active ? "text-accent-text opacity-70" : "text-fg-subtle",
								)}
							>
								{moviesCount.toLocaleString()}
							</span>
						{:else if item.href === "/series" && seriesCount !== null}
							<span
								class={twMerge(
									"shrink-0 font-mono text-[10.5px] tabular-nums",
									active ? "text-accent-text opacity-70" : "text-fg-subtle",
								)}
							>
								{seriesCount.toLocaleString()}
							</span>
						{:else if (item.href === "/music" && musicCount !== null) || (item.href === "/books" && booksCount !== null)}
							<span
								class={twMerge(
									"shrink-0 font-mono text-[10.5px] tabular-nums",
									active ? "text-accent-text opacity-70" : "text-fg-subtle",
								)}
							>
								{(item.href === "/music" ? musicCount : booksCount)?.toLocaleString()}
							</span>
						{/if}
					</a>
				</li>
			{/each}
		</ul>

		<div
			class="px-2 pb-1 pt-2 eyebrow text-[10px] text-fg-subtle"
		>
			{i18n.nav_operations()}
		</div>
		<ul class="flex flex-col gap-px pb-3">
			{#each activityLinks as link (link.href)}
				{const current = $derived(activityCurrent(isActiveFn, link.href))}
				<li>
					<a
						href={link.href}
						aria-current={current ? "page" : undefined}
						class={twMerge(itemBase, current ? itemActive : itemInactive)}
					>
						<link.icon size={18} class="shrink-0" />
						<span class="min-w-0 flex-1 truncate">{link.label}</span>
						{#if link.href === "/activity"}
							{#if pendingAdoptions > 0}
								<span
									class="shrink-0 rounded-full bg-status-wanted/20 px-1.5 py-px font-mono text-[10.5px] tabular-nums text-status-wanted"
									title={i18n.nav_adopted_needs_attention()}
								>
									{pendingAdoptions.toLocaleString()}
								</span>
							{/if}
							{@render dotPills(queuePills)}
						{/if}
						{#if link.href === "/torrents"}
							{@render dotPills(torrentPills)}
						{/if}
						{#if link.href === "/transcoding"}
							{@render dotPills(transcodePills)}
						{/if}
						{#if link.href === "/metadata-changes" && pendingChanges > 0}
							<span
								class="shrink-0 rounded-full bg-status-wanted/20 px-1.5 py-px font-mono text-[10.5px] tabular-nums text-status-wanted"
							>
								{pendingChanges.toLocaleString()}
							</span>
						{/if}
					</a>
				</li>
			{/each}
			{#each opsItems as item (item.href)}
				{const active = $derived(isActiveFn(item.href))}
				<li>
					<a
						href={item.href}
						aria-current={active ? "page" : undefined}
						class={twMerge(itemBase, active ? itemActive : itemInactive)}
					>
						<item.icon size={18} class="shrink-0" />
						<span class="flex-1 truncate">{item.label}</span>
						{#if item.href === "/imports"}
							{@render dotPills(importPills)}
						{/if}
						{#if item.href === "/requests" && pendingRequests > 0}
							<span
								class="shrink-0 rounded-full bg-status-wanted/20 px-1.5 py-px font-mono text-[10.5px] tabular-nums text-status-wanted"
							>
								{pendingRequests.toLocaleString()}
							</span>
						{/if}
					</a>
				</li>
			{/each}
		</ul>
	</nav>

	<div class="flex flex-col gap-2 border-t border-border pt-3">
		{#if auth.isAdmin}
			<a
				href="/settings"
				aria-current={isActiveFn("/settings") ? "page" : undefined}
				class={twMerge(itemBase, isActiveFn("/settings") ? itemActive : itemInactive)}
			>
				<Settings size={18} class="shrink-0" />
				<span class="flex-1 truncate">{i18n.nav_settings()}</span>
			</a>
		{/if}

		{#if auth.user}
			{const accountActive = $derived(isActiveFn("/account"))}
			<div class="flex items-center gap-1">
				<a
					href="/account"
					aria-current={accountActive ? "page" : undefined}
					aria-label={i18n.nav_account_settings()}
					class={twMerge(
						"flex min-w-0 flex-1 items-center gap-2.5 rounded-md px-2 py-1.5 transition-colors",
						accountActive
							? "bg-accent-soft text-accent-text"
							: "text-fg-muted hover:bg-surface hover:text-fg",
					)}
				>
					<Avatar
						email={auth.user.email}
						name={auth.user.display_name}
						size={32}
					/>
					<div class="min-w-0 flex-1">
						<div class="truncate text-[13px] font-medium leading-tight">
							{auth.user.display_name || auth.user.email}
						</div>
						<div class="mt-px truncate font-mono text-[10px] text-fg-subtle">
							{role}{version ? ` · ${version}` : ""}
						</div>
					</div>
				</a>
				<Button
					variant="ghost"
					size="icon"
					class="shrink-0 hover:bg-status-failed/10 hover:text-status-failed"
					type="button"
					onclick={signOut}
					aria-label={i18n.common_sign_out()}
					title={i18n.common_sign_out()}
				>
					<LogOut size={18} aria-hidden="true" />
				</Button>
			</div>
		{/if}
	</div>
</aside>
