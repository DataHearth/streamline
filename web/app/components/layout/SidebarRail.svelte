<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import { onMount } from "svelte";
	import { fromAction } from "svelte/attachments";
	import { fly } from "svelte/transition";
	import { cubicOut } from "svelte/easing";
	import {
		LayoutDashboard,
		Library,
		Film,
		Tv,
		Music,
		BookMarked,
		Activity,
		ListVideo,
		Magnet,
		Replace,
		CalendarDays,
		Inbox,
		FolderInput,
		Settings,
		LogOut,
		ChartColumn,
		RefreshCw,
	} from "@lucide/svelte";
	import { isActive as routifyIsActive } from "@roxi/routify";
	import { createQuery } from "@tanstack/svelte-query";
	import { api } from "@lib/api";
	import { SILENT } from "@lib/query";
	import type { RequestCounts } from "@lib/types";
	import { auth } from "@lib/auth.svelte";
	import { twMerge } from "tailwind-merge";
	import {
		TORRENT_PILLS,
		activityFeatures,
		torrentCountsQuery,
		activityCurrent,
		activityGroupActive,
		type IsActiveFn,
	} from "@lib/activity-nav";
	import { navCountsQuery } from "@lib/nav-counts";
	import Avatar from "./Avatar.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// Tablet band (md → lg): the desktop sidebar collapsed to icons, rather than
	// the phone's four-cell bar. Every top-level destination is on screen, so
	// nothing hides behind a More sheet, and Library can keep growing without
	// running out of cells.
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

	type Link = { label: string; href: string; icon: typeof Tv };

	let MENUS = $derived<Record<string, Link[]>>({
		Library: [
			{ label: i18n.movies_label(), href: "/movies", icon: Film },
			{ label: i18n.settings_series(), href: "/series", icon: Tv },
			{ label: i18n.music_label(), href: "/music", icon: Music },
			{ label: i18n.books_label(), href: "/books", icon: BookMarked },
		],
		Activity: [
			{ label: i18n.activity_queue_history(), href: "/activity", icon: ListVideo },
			// Each only while its feature is on (activityFeatures).
			...(features.torrents
				? [{ label: i18n.torrent_label(), href: "/torrents", icon: Magnet }]
				: []),
			...(features.transcoding
				? [{ label: i18n.transcode_label(), href: "/transcoding", icon: Replace }]
				: []),
			...(auth.isAdmin
				? [{ label: i18n.nav_metadata_changes(), href: "/metadata-changes", icon: RefreshCw }]
				: []),
		],
	});

	let flyout = $state("");
	function closeFlyout() {
		flyout = "";
	}

	// Outside-click / Escape, without binding a ref inside the {#each}.
	function popover(node: HTMLElement) {
		const onDoc = (e: MouseEvent) => {
			if (!node.parentElement?.contains(e.target as Node)) closeFlyout();
		};
		const onKey = (e: KeyboardEvent) => {
			if (e.key === "Escape") closeFlyout();
		};
		const t = setTimeout(() => document.addEventListener("mousedown", onDoc));
		document.addEventListener("keydown", onKey);
		// Bound here rather than as onclick= on the menu: a click handler on a
		// role="menu" div is an a11y warning, and the menuitems it delegates for
		// are already keyboard-operable (Enter fires click).
		node.addEventListener("click", closeFlyout);
		return {
			destroy() {
				clearTimeout(t);
				document.removeEventListener("mousedown", onDoc);
				document.removeEventListener("keydown", onKey);
				node.removeEventListener("click", closeFlyout);
			},
		};
	}

	let libraryActive = $derived(["/movies", "/series", "/music", "/books"].some((p) => isActiveFn(p)));
	let activityActive = $derived(activityGroupActive(isActiveFn));
	let dashActive = $derived(isActiveFn("/", {}, { recursive: false }));

	// Dot badges ride the icon: the rail has no room for a number, but it can
	// say "something here wants you". Requests is pending approvals; Imports is
	// a scan waiting on a review decision, or one still running.
	let opsItems = $derived([
		{ label: i18n.common_calendar(), href: "/calendar", icon: CalendarDays, dot: null as string | null },
		{
			label: i18n.requests_label(),
			href: "/requests",
			icon: Inbox,
			dot: pendingRequests > 0 ? "wanted" : null,
		},
		...(auth.isAdmin
			? [
					{
						label: i18n.imports_label(),
						href: "/imports",
						icon: FolderInput,
						dot: counts.importsDot,
					},
				]
			: []),
		...(auth.isAdmin
			? [
					{ label: i18n.stats_label(), href: "/stats", icon: ChartColumn, dot: null },
					{ label: i18n.nav_settings(), href: "/settings", icon: Settings, dot: null },
				]
			: []),
	]);

	async function signOut() {
		try {
			await fetch("/auth/logout", { method: "POST", credentials: "same-origin" });
		} finally {
			window.location.href = "/login";
		}
	}

	const itemBase =
		"relative flex w-[68px] flex-col items-center gap-1.5 rounded-xl px-1 py-2.5 text-[10.5px] font-medium transition-colors";
	const itemInactive = "text-fg-subtle hover:bg-surface hover:text-fg";
	const itemActive =
		"bg-accent-soft text-accent-text before:absolute before:-left-2.5 before:top-1/2 before:h-5 before:w-[3px] before:-translate-y-1/2 before:rounded-r-full before:bg-accent";
	const menuRow =
		"flex items-center gap-3 rounded-lg px-3 py-2.5 text-[13.5px] font-medium transition-colors";
</script>

<aside
	class="sticky top-0 z-40 hidden h-dvh w-[88px] shrink-0 flex-col items-center gap-1 border-r border-border bg-bg-elevated px-2.5 pb-4 pt-[calc(1rem+env(safe-area-inset-top))] md:flex lg:hidden"
	aria-label={i18n.nav_primary_navigation()}
>
	<a
		href="/"
		class="mb-3 grid min-h-11 min-w-11 place-items-center rounded-md transition hover:opacity-90"
	>
		<span class="sr-only">{i18n.nav_home_dashboard()}</span>
		<img
			src="/static/images/icon-maskable-512.png"
			alt=""
			class="h-9 w-9 rounded-md object-cover shadow-sm ring-1 ring-border"
		/>
	</a>

	<nav aria-label={i18n.nav_primary()} class="flex flex-col items-center gap-1">
		<a
			href="/"
			aria-current={dashActive ? "page" : undefined}
			class={twMerge(itemBase, dashActive ? itemActive : itemInactive)}
		>
			<LayoutDashboard size={20} strokeWidth={dashActive ? 2 : 1.6} />
			<span>{i18n.nav_dashboard()}</span>
		</a>

		{#each [{ key: "Library", label: i18n.nav_library(), icon: Library, active: libraryActive }, { key: "Activity", label: i18n.nav_activity(), icon: Activity, active: activityActive }] as group (group.key)}
			{const on = $derived(group.active || flyout === group.key)}
			<div class="relative flex justify-center">
				<button
					type="button"
					onclick={() => (flyout = flyout === group.key ? "" : group.key)}
					aria-haspopup="menu"
					aria-expanded={flyout === group.key}
					class={twMerge(itemBase, on ? itemActive : itemInactive)}
				>
					<group.icon size={20} strokeWidth={on ? 2 : 1.6} />
					<span>{group.label}</span>
				</button>

				{#if flyout === group.key}
					<div
						{@attach fromAction(popover)}
						role="menu"
						aria-label={group.label}
						transition:fly={{ x: -8, duration: 160, easing: cubicOut }}
						class="absolute left-full top-0 z-50 ml-2.5 w-[272px] overflow-hidden rounded-xl border border-border-strong bg-bg-elevated p-1.5 shadow-4"
					>
						<div
							class="flex items-center justify-between px-2.5 pb-1.5 pt-1 eyebrow text-[9.5px] text-fg-subtle"
						>
							<span>{group.label}</span>
							{#if group.key === "Activity"}
								<span class="flex items-center gap-1.5 tracking-[0.08em]">
									<span class="h-[5px] w-[5px] rounded-full bg-status-available"></span>
									{i18n.common_live()}
								</span>
							{/if}
						</div>
						{#each MENUS[group.key] ?? [] as link (link.href)}
							{const current =
								$derived(group.key === "Activity"
									? activityCurrent(isActiveFn, link.href)
									: isActiveFn(link.href))}
							<a
								href={link.href}
								role="menuitem"
								aria-current={current ? "page" : undefined}
								class={twMerge(
									menuRow,
									current
										? "bg-accent-soft text-accent-text"
										: "text-fg-muted hover:bg-surface hover:text-fg",
								)}
							>
								<link.icon size={18} class="shrink-0" />
								<span class="min-w-0 flex-1 truncate">{link.label}</span>
								{#if link.href === "/movies" && counts.moviesTotal !== null}
									<span
										class={twMerge(
											"shrink-0 font-mono text-[11px] tabular-nums",
											current ? "text-accent-text opacity-70" : "text-fg-subtle",
										)}
									>
										{counts.moviesTotal.toLocaleString()}
									</span>
								{:else if link.href === "/series" && counts.seriesTotal !== null}
									<span
										class={twMerge(
											"shrink-0 font-mono text-[11px] tabular-nums",
											current ? "text-accent-text opacity-70" : "text-fg-subtle",
										)}
									>
										{counts.seriesTotal.toLocaleString()}
									</span>
								{:else if link.href === "/torrents"}
									<span
										class="flex shrink-0 items-center gap-1.5 font-mono text-[10px] leading-none tabular-nums text-fg-subtle"
									>
										{#each TORRENT_PILLS as p (p.key)}
											{#if (torrentCounts.counts[p.key] ?? 0) > 0}
												<span
													class="flex items-center gap-[3px]"
													title="{torrentCounts.counts[p.key]} {p.key}"
												>
													<span
														class="h-[5px] w-[5px] rounded-full"
														style:background-color="var(--status-{p.dot})"
													></span>
													{torrentCounts.counts[p.key]}
												</span>
											{/if}
										{/each}
									</span>
								{/if}
							</a>
						{/each}
					</div>
				{/if}
			</div>
		{/each}

		{#each opsItems as item (item.href)}
			{const active = $derived(isActiveFn(item.href))}
			<a
				href={item.href}
				aria-current={active ? "page" : undefined}
				class={twMerge(itemBase, active ? itemActive : itemInactive)}
			>
				<span class="relative">
					<item.icon size={20} strokeWidth={active ? 2 : 1.6} />
					{#if item.dot}
						<span
							class="absolute -right-1.5 -top-1 h-[7px] w-[7px] rounded-full ring-2 ring-bg-elevated"
							style:background-color="var(--status-{item.dot})"
							aria-hidden="true"
						></span>
					{/if}
				</span>
				<span>{item.label}</span>
			</a>
		{/each}
	</nav>

	<div class="flex-1"></div>

	{#if auth.user}
		{const accountActive = $derived(isActiveFn("/account"))}
		<div class="flex w-full flex-col items-center gap-1 border-t border-border pt-3">
			<a
				href="/account"
				aria-current={accountActive ? "page" : undefined}
				aria-label={i18n.nav_account_settings()}
				title={auth.user.display_name || auth.user.email}
				class={twMerge(
					"grid h-12 w-12 place-items-center rounded-xl transition-colors",
					accountActive ? "bg-accent-soft" : "hover:bg-surface",
				)}
			>
				<Avatar email={auth.user.email} name={auth.user.display_name} size={34} />
			</a>
			<Button
				variant="ghost"
				size="icon"
				class="hover:bg-status-failed/10 hover:text-status-failed"
				type="button"
				onclick={signOut}
				aria-label={i18n.common_sign_out()}
				title={i18n.common_sign_out()}
			>
				<LogOut size={19} aria-hidden="true" />
			</Button>
		</div>
	{/if}
</aside>
