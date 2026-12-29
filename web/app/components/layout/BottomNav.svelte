<script lang="ts">
	import BottomSheet from "@components/shared/BottomSheet.svelte";
	import Button from "@components/shared/Button.svelte";
	import { keyboardUp } from "@lib/keyboard.svelte";
	import { roleLabel } from "@lib/roles";
	import { onMount } from "svelte";
	import { fromAction } from "svelte/attachments";
	import {
		LayoutDashboard,
		Library,
		Film,
		Activity,
		ListVideo,
		Magnet,
		Replace,
		Tv,
		Music,
		BookMarked,
		CalendarDays,
		Inbox,
		FolderInput,
		Settings,
		LogOut,
		Ellipsis,
		ChevronRight,
		ChartColumn,
		RefreshCw,
	} from "@lucide/svelte";
	import { isActive as routifyIsActive } from "@roxi/routify";
	import { createQuery } from "@tanstack/svelte-query";
	import { api } from "@lib/api";
	import { NAV_POLL_MS, SILENT } from "@lib/query";
	import type { PendingList, RequestCounts } from "@lib/types";
	import { auth } from "@lib/auth.svelte";
	import { changeCountsQuery } from "@lib/metadata-changes";
	import { twMerge } from "tailwind-merge";
	import {
		TORRENT_PILLS,
		activityFeatures,
		torrentCountsQuery,
		transcodeCountsQuery,
		activityCurrent,
		activityGroupActive,
		type IsActiveFn,
	} from "@lib/activity-nav";
	import { navCountsQuery, type NavDot } from "@lib/nav-counts";
	import { createSystemHealth, HEALTH_TONE } from "@lib/system-health.svelte";
	import { bulkMode } from "@lib/bulk-mode.svelte";
	import Avatar from "./Avatar.svelte";
	import HealthCauses from "./HealthCauses.svelte";
	import HealthHeading from "./HealthHeading.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// Phone only. From md up the rail takes over (SidebarRail), and from lg the
	// full sidebar does.
	let isActiveFn = $state<IsActiveFn>(() => false);
	onMount(() => routifyIsActive.subscribe((fn) => (isActiveFn = fn)));

	const counts = navCountsQuery();
	const torrentCounts = torrentCountsQuery();
	const features = activityFeatures();

	const requestCountsQuery = createQuery<RequestCounts>(() => ({
		queryKey: ["requests", "counts"],
		queryFn: () => api<RequestCounts>("/requests/counts"),
		meta: SILENT,
		retry: false,
	}));
	let pendingRequests = $derived(requestCountsQuery.data?.pending ?? 0);
	// The badge already says how many are pending, so the line carries the rest
	// of the picture rather than repeating it.
	let requestsLine = $derived.by(() => {
		const d = requestCountsQuery.data;
		if (!d) return "";
		if (!d.pending) return i18n.nothing_waiting();
		return i18n.nav_requests_decided({
			approved: d.approved.toLocaleString(),
			denied: d.denied.toLocaleString(),
		});
	});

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

	const health = createSystemHealth();
	let version = $derived(health.info?.version ?? null);
	// More carries one dot. Something wrong with the server outranks a request
	// waiting, and an unread state shows none: nothing is known to be wrong.
	let moreDot = $derived.by(() => {
		if (health.state === "action" || health.state === "attention") {
			return HEALTH_TONE[health.state];
		}
		return "";
	});

	type Row = {
		label: string;
		href: string;
		icon: typeof Tv;
		line?: string;
		badge?: number;
		// Status counts in the line slot as coloured dots rather than plain text.
		dots?: NavDot[];
		// Torrents states go in the line slot as coloured dots, not as text.
		torrents?: boolean;
		// Same, for the transcode queue's running / failed pair.
		transcoding?: boolean;
	};

	// Every fan-out in the bar raises the same sheet; only the rows differ.
	// Imports is an operation, not a library destination, so it sits under More
	// with Calendar and Requests — the same grouping the desktop sidebar uses.
	let libraryRows = $derived<Row[]>([
		{ label: i18n.movies_label(), href: "/movies", icon: Film, line: counts.moviesLine },
		{ label: i18n.settings_series(), href: "/series", icon: Tv, line: counts.seriesLine },
		{ label: i18n.music_label(), href: "/music", icon: Music, line: counts.musicLine },
		{ label: i18n.books_label(), href: "/books", icon: BookMarked, line: counts.booksLine },
	]);
	const transcodeCounts = transcodeCountsQuery();
	// Words, not dots: this sheet is the phone's entry point and the two numbers
	// that matter read faster as a sentence than as two coloured pills.
	let transcodeLine = $derived.by(() => {
		const c = transcodeCounts.counts;
		const parts: string[] = [];
		if (c.running) parts.push(i18n.transcode_n_running({ n: c.running }));
		if (c.queued) parts.push(i18n.transcode_n_queued({ n: c.queued }));
		if (c.failed) parts.push(i18n.transcode_n_failed({ n: c.failed }));
		return parts.join(" · ") || i18n.transcode_nothing_in_flight();
	});

	const changeCounts = changeCountsQuery();
	let activityRows = $derived<Row[]>([
		{
			label: i18n.activity_queue_history(),
			href: "/activity",
			icon: ListVideo,
			dots: counts.queueDots,
			line: counts.queueLine,
			badge: pendingAdoptions,
		},
		// Each only while its feature is on (activityFeatures).
		...(features.torrents
			? [
					{
						label: i18n.torrent_label(),
						href: "/torrents",
						icon: Magnet,
						torrents: true,
					},
				]
			: []),
		...(features.transcoding
			? [
					{
						label: i18n.transcode_label(),
						href: "/transcoding",
						icon: Replace,
						line: transcodeLine,
						badge: transcodeCounts.counts.failed,
					},
				]
			: []),
		...(auth.isAdmin
			? [
					{
						label: i18n.nav_metadata_changes(),
						href: "/metadata-changes",
						icon: RefreshCw,
						badge: changeCounts.data?.total ?? 0,
					},
				]
			: []),
	]);
	let moreRows = $derived<Row[]>([
		{ label: i18n.common_calendar(), href: "/calendar", icon: CalendarDays },
		{
			label: i18n.requests_label(),
			href: "/requests",
			icon: Inbox,
			line: requestsLine,
			badge: pendingRequests,
		},
		...(auth.isAdmin
			? [
					{
						label: i18n.imports_label(),
						href: "/imports",
						icon: FolderInput,
						line: counts.importsLine,
					},
					{ label: i18n.stats_label(), href: "/stats", icon: ChartColumn },
				]
			: []),
	]);
	// Settings sits below a hairline rather than under an "Admin" heading — one
	// rule says the same thing in less space.
	let adminRows = $derived<Row[]>(
		auth.isAdmin
			? [{ label: i18n.nav_settings(), href: "/settings", icon: Settings }]
			: [],
	);

	const SECTIONS = ["Library", "Activity", "More"] as const;
	type Section = (typeof SECTIONS)[number];
	// Section ids are internal keys; this is what the sheet shows as its title.
	const SECTION_LABELS: Record<Section, string> = {
		Library: i18n.nav_library(),
		Activity: i18n.nav_activity(),
		More: i18n.common_more(),
	};

	let sheet = $state<Section | "">("");
	let sheetRows = $derived<Row[]>(
		sheet === "Library" ? libraryRows : sheet === "Activity" ? activityRows : moreRows,
	);

	// Secondary routes light up the cell that reaches them, so the bar still
	// says where you are while you are on a sheet-reached page.
	const IN_MORE = [
		"/calendar",
		"/requests",
		"/imports",
		"/stats",
		"/settings",
		"/account",
	];
	let libraryActive = $derived(["/movies", "/series", "/music", "/books"].some((p) => isActiveFn(p)));
	let activityActive = $derived(activityGroupActive(isActiveFn));
	let moreActive = $derived(IN_MORE.some((p) => isActiveFn(p)));
	let moreOn = $derived(moreActive || sheet === "More");

	const primary = [
		{ label: i18n.nav_dashboard(), href: "/", icon: LayoutDashboard },
		{ label: i18n.nav_library(), icon: Library, section: "Library" as const },
		{ label: i18n.nav_activity(), icon: Activity, section: "Activity" as const },
	];
	function cellActive(section: Section) {
		return section === "Library" ? libraryActive : activityActive;
	}

	let moreButton = $state<HTMLButtonElement | null>(null);
	// The health sheet takes the More sheet's place.
	let healthOpen = $state(false);
	function openHealth() {
		closeSheet();
		healthOpen = true;
	}
	function closeHealth() {
		healthOpen = false;
		moreButton?.focus();
	}

	function closeSheet() {
		sheet = "";
	}
	function toggleSheet(s: Section) {
		sheet = sheet === s ? "" : s;
	}

	// Routify intercepts internal <a> clicks and navigates client-side; close
	// the sheet on any click inside it so a tapped link doesn't leave the
	// overlay hanging over the new page.
	function onSheetClick(e: MouseEvent) {
		if ((e.target as HTMLElement).closest("a")) closeSheet();
	}

	async function signOut() {
		closeSheet();
		try {
			await fetch("/auth/logout", { method: "POST", credentials: "same-origin" });
		} finally {
			window.location.href = "/login";
		}
	}

	// Bound here rather than as onclick= on the sheet: a click handler on a
	// plain div is an a11y warning, and the links it delegates for are already
	// keyboard-operable (Enter fires click). The drag itself is `sheetSwipe`'s,
	// shared with every other bottom sheet.
	function sheetLinks(node: HTMLElement) {
		node.addEventListener("click", onSheetClick);
		return {
			destroy: () => node.removeEventListener("click", onSheetClick),
		};
	}

	let role = $derived(roleLabel(auth.user?.role ?? "member"));

	const cellBase =
		"relative flex flex-col items-center justify-center gap-1 px-2 pt-2.5 pb-3 text-[10.5px] transition-colors";
	const cellOn =
		"text-accent-text before:absolute before:inset-x-[18%] before:top-0 before:h-0.5 before:rounded-b-sm before:bg-accent";
	const cellOff = "text-fg-subtle hover:text-fg-muted";
	const rowBase =
		"relative flex items-center gap-3.5 rounded-xl px-2.5 py-3 transition-colors";
	const rowInactive = "text-fg-muted hover:bg-surface hover:text-fg";
	const rowActive = "bg-accent-soft text-accent-text";
</script>

<nav
	class={twMerge(
		"fixed inset-x-0 bottom-0 z-40 grid grid-cols-4 min-h-14 border-t border-border bg-bg-elevated/95 pb-[env(safe-area-inset-bottom)] backdrop-blur-md saturate-150 md:hidden",
		// A phone bulk selection puts its action bar here rather than stacking a
		// second bar on top of this one.
		bulkMode.active && "hidden",
		// The keyboard takes its place: a page being typed into keeps the room.
		keyboardUp() && "hidden",
	)}
	aria-label={i18n.nav_primary()}
>
	{#each primary as tab (tab.label)}
		{#if tab.section}
			{const on = $derived(cellActive(tab.section) || sheet === tab.section)}
			<button
				type="button"
				onclick={() => toggleSheet(tab.section)}
				aria-haspopup="dialog"
				aria-expanded={sheet === tab.section}
				aria-label={tab.label}
				class={twMerge(cellBase, on ? cellOn : cellOff)}
			>
				<tab.icon size={20} strokeWidth={on ? 2 : 1.6} />
				<span>{tab.label}</span>
			</button>
		{:else}
			{const active =
				$derived(tab.href === "/"
					? isActiveFn("/", {}, { recursive: false })
					: isActiveFn(tab.href ?? ""))}
			<a
				href={tab.href}
				aria-current={active ? "page" : undefined}
				class={twMerge(cellBase, active ? cellOn : cellOff)}
			>
				<tab.icon size={20} strokeWidth={active ? 2 : 1.6} />
				<span>{tab.label}</span>
			</a>
		{/if}
	{/each}

	<button
		bind:this={moreButton}
		type="button"
		onclick={() => toggleSheet("More")}
		aria-haspopup="dialog"
		aria-expanded={sheet === "More"}
		aria-label={moreDot
			? i18n.nav_more_destinations_health({ state: health.summary })
			: i18n.nav_more_destinations()}
		class={twMerge(cellBase, moreOn ? cellOn : cellOff)}
	>
		<div class="relative">
			<Ellipsis size={20} strokeWidth={moreOn ? 2 : 1.6} />
			{#if moreDot && sheet !== "More"}
				<span
					class="health-dot absolute -right-1.5 -top-1 h-2 w-2 rounded-full"
					style:background-color={moreDot}
					aria-hidden="true"
				></span>
			{:else if pendingRequests > 0 && sheet !== "More"}
				<span
					class="absolute -right-1.5 -top-1 h-1.5 w-1.5 rounded-full bg-status-wanted"
					aria-hidden="true"
				></span>
			{/if}
		</div>
		<span>{i18n.common_more()}</span>
	</button>
</nav>

{#if sheet}
	<BottomSheet
		title={SECTION_LABELS[sheet]}
		label={SECTION_LABELS[sheet]}
		onClose={closeSheet}
		hideFrom="md"
		layerClass="z-[60]"
		class="max-h-[85dvh]"
		headerClass="pb-1"
		bodyClass="px-2.5 pb-[max(env(safe-area-inset-bottom),12px)] pt-1"
	>
		<div {@attach fromAction(sheetLinks)}>
			<ul class="flex flex-col gap-0.5">
				{#each sheetRows as row (row.href)}
					{const active =
						$derived(sheet === "Activity"
							? activityCurrent(isActiveFn, row.href)
							: isActiveFn(row.href))}
					<li>
						<a
							href={row.href}
							aria-current={active ? "page" : undefined}
							class={twMerge(rowBase, active ? rowActive : rowInactive)}
						>
							<row.icon size={22} class="shrink-0" />
							<span class="min-w-0 flex-1">
								<span class="block text-[15px] font-medium leading-tight tracking-tight">
									{row.label}
								</span>
								{#if row.torrents}
									<span
										class="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[11px] leading-none tabular-nums text-fg-subtle"
									>
										{#each TORRENT_PILLS as p (p.key)}
											{#if (torrentCounts.counts[p.key] ?? 0) > 0}
												<span class="flex items-center gap-1.5">
													<span
														class="h-[6px] w-[6px] rounded-full"
														style:background-color="var(--status-{p.dot})"
													></span>
													{torrentCounts.counts[p.key]}
													{p.key}
												</span>
											{/if}
										{/each}
									</span>
								{:else if row.dots?.length}
									<span
										class="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[11px] leading-none tabular-nums text-fg-subtle"
									>
										{#each row.dots as p (p.key)}
											<span class="flex items-center gap-1.5">
												<span
													class="h-[6px] w-[6px] rounded-full"
													style:background-color="var(--status-{p.dot})"
												></span>
												{p.count}
												{p.label}
											</span>
										{/each}
									</span>
								{:else if row.line}
									<span
										class={twMerge(
											"mt-1 block truncate font-mono text-[11px]",
											active ? "text-accent-text opacity-80" : "text-fg-subtle",
										)}
									>
										{row.line}
									</span>
								{/if}
							</span>
							{#if row.badge}
								<span
									class="shrink-0 rounded-full bg-status-wanted/20 px-2 py-0.5 font-mono text-[11px] tabular-nums text-status-wanted"
								>
									{row.badge.toLocaleString()}
								</span>
							{:else}
								<ChevronRight
									size={18}
									class={twMerge("shrink-0", active ? "text-accent-text" : "text-fg-faint")}
									aria-hidden="true"
								/>
							{/if}
						</a>
					</li>
				{/each}
			</ul>

			{#if sheet === "More" && adminRows.length}
				<div class="my-2 h-px bg-border" role="presentation"></div>
				<ul class="flex flex-col gap-0.5">
					<li>
						<button
							type="button"
							onclick={openHealth}
							aria-haspopup="dialog"
							class={twMerge(rowBase, rowInactive, "w-full text-left")}
						>
							<Activity size={22} class="shrink-0" aria-hidden="true" />
							<span class="min-w-0 flex-1">
								<span class="block text-[15px] font-medium leading-tight tracking-tight text-fg">
									{i18n.health_title()}
								</span>
								<span class="mt-1 block text-[12.5px]" style:color={HEALTH_TONE[health.state]}>
									{health.summary}
								</span>
							</span>
							<ChevronRight size={18} class="shrink-0 text-fg-faint" aria-hidden="true" />
						</button>
					</li>
					{#each adminRows as row (row.href)}
						{const active = $derived(isActiveFn(row.href))}
						<li>
							<a
								href={row.href}
								aria-current={active ? "page" : undefined}
								class={twMerge(rowBase, active ? rowActive : rowInactive)}
							>
								<row.icon size={22} class="shrink-0" />
								<span class="min-w-0 flex-1 text-[15px] font-medium tracking-tight">
									{row.label}
								</span>
								<ChevronRight
									size={18}
									class={twMerge("shrink-0", active ? "text-accent-text" : "text-fg-faint")}
									aria-hidden="true"
								/>
							</a>
						</li>
					{/each}
				</ul>
			{/if}

			{#if sheet === "More" && auth.user}
				<div class="mt-2 flex items-center gap-2 border-t border-border px-1 pt-3">
					<a
						href="/account"
						aria-current={isActiveFn("/account") ? "page" : undefined}
						class={twMerge(
							"flex min-w-0 flex-1 items-center gap-3 rounded-lg px-1.5 py-2 transition-colors",
							isActiveFn("/account")
								? "bg-accent-soft text-accent-text"
								: "text-fg-muted hover:bg-surface hover:text-fg",
						)}
					>
						<Avatar email={auth.user.email} name={auth.user.display_name} size={38} />
						<div class="min-w-0 flex-1">
							<div class="truncate text-[14px] font-medium leading-tight text-fg">
								{auth.user.display_name || auth.user.email}
							</div>
							<div class="mt-0.5 truncate font-mono text-[11px] text-fg-subtle">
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
						<LogOut size={19} aria-hidden="true" />
					</Button>
				</div>
			{/if}
		</div>
	</BottomSheet>
{/if}

{#if healthOpen}
	<BottomSheet
		label={i18n.health_title()}
		onClose={closeHealth}
		hideFrom="md"
		layerClass="z-[60]"
		headerClass="border-b border-border pb-3 pt-5"
		bodyClass="px-0 pb-[max(env(safe-area-inset-bottom),24px)]"
	>
		{#snippet header()}
			<HealthHeading {health} touch />
		{/snippet}
		<HealthCauses {health} touch onNavigate={() => (healthOpen = false)} />
	</BottomSheet>
{/if}
