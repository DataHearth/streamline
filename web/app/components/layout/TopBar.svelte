<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import HealthPill from "./HealthPill.svelte";
	import { onMount, tick, onDestroy } from "svelte";
	import { fromAction } from "svelte/attachments";
	import { fade, fly } from "svelte/transition";
	import { cubicOut } from "svelte/easing";
	import { activeRoute } from "@roxi/routify";
	import {
		Search,
		Plus,
		Film,
		Tv,
		Music,
		BookOpen,
		FolderInput,
		X,
	} from "@lucide/svelte";
	import { auth } from "@lib/auth.svelte";
	import { SETTINGS_TITLES } from "@lib/settings-nav.svelte";
	import { pageTitle, sectionFor } from "@lib/page-title.svelte";
	import { selectionHeader } from "@lib/selection-header.svelte";
	import { twMerge } from "tailwind-merge";
	import { toast } from "@lib/toast";
	import { isApple, modKey } from "@lib/platform";
	import { openAdd } from "@lib/add-flow";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// Routify's `activeRoute` only emits once a navigation has resolved, so
	// its `.url` is always the page we're actually on. Reading
	// `window.location.pathname` from the `isActive` subscription instead
	// lagged one navigation behind (it fired before the URL updated).
	let pathname = $state(
		typeof window !== "undefined" ? window.location.pathname : "/",
	);
	// Routify reports the root index route's url as "" — a truthy guard on
	// r.url would keep the previous page's path when navigating home.
	onMount(() =>
		activeRoute.subscribe((r) => {
			if (r) pathname = (r.url ?? "").split("?")[0] || "/";
		}),
	);

	type Crumb = { label: string; href?: string; title?: boolean };
	// Every page's title sits at the left of this bar: a section root shows its
	// section's name (or what the page claimed through pageTitle), a named
	// sub-page (settings) ends its breadcrumb on its title, and a record's
	// detail page keeps a plain trail — its hero carries the h1. Pages do not
	// set an h1 of their own, so the heading never moves between tabs. The
	// sections are listed in lib/page-title, which the document title shares.

	// Sub-pages are named by their full path, from the same titles their own
	// page heading uses. Deriving the crumb from the slug ("media-servers" →
	// "Media servers") only ever produced English. Every sub-route not listed
	// here is a numeric id.
	const PAGE_LABELS: Record<string, () => string> = {
		...SETTINGS_TITLES,
	};

	function segmentLabel(segment: string, href: string): string {
		// Every dynamic route under these sections keys off a numeric id, which
		// carries no name until its record loads.
		if (/^\d+$/.test(segment)) return i18n.common_details();
		const known = PAGE_LABELS[href];
		if (known) return known();
		// A path no list names yet: the slug is better than nothing.
		return segment
			.split("-")
			.map((w, i) => (i === 0 ? w.charAt(0).toUpperCase() + w.slice(1) : w))
			.join(" ");
	}

	let root = $derived(sectionFor(pathname));
	let barTitle = $derived(
		root && !pathname.slice(root.prefix.length).replace(/^\//, "")
			? (pageTitle.valueFor(pathname) ?? root.label())
			: "",
	);
	const titleClass =
		"truncate text-[17px] font-semibold leading-[22px] tracking-[-0.02em] text-fg";

	// Below md a live touch selection takes the bar over (lib/selection-header).
	// The bar's own row goes invisible rather than unmounting, so the header
	// keeps its height and the list under it does not move.
	let selection = $derived(selectionHeader.state);
	let hideForSelection = $derived(selection ? "max-md:invisible" : "");

	let crumbs = $derived.by<Crumb[]>(() => {
		if (!root) return [];
		const rest = pathname.slice(root.prefix.length).replace(/^\//, "");
		if (!rest) return [];
		const segments = rest.split("/").filter(Boolean);
		const trail: Crumb[] = [{ label: root.label(), href: root.prefix }];
		let href = root.prefix;
		segments.forEach((seg, i) => {
			href += `/${seg}`;
			// /books/series/3 is one page, not a stop under a "Series" crumb.
			if (root.prefix === "/books" && seg === "series") return;
			const label = segmentLabel(seg, href);
			const last = i === segments.length - 1;
			trail.push(last ? { label, title: !/^\d+$/.test(seg) && !!PAGE_LABELS[href] } : { label, href });
		});
		return trail;
	});

	// Shared by the search bar's two forms (link and palette button); each adds
	// the display that shows it for its pointer.
	const searchBarClass =
		"hidden h-10 w-full max-w-[540px] flex-1 shrink-0 items-center gap-2.5 rounded-md border border-border bg-surface px-3.5 text-left text-[13px] text-fg-subtle transition hover:border-border-strong hover:bg-surface-2 hover:text-fg-muted";

	function openPalette() {
		window.dispatchEvent(new CustomEvent("streamline:open-palette"));
	}

	// Add-to-library dropdown ------------------------------------------------
	// md and up, beside the search field. Below that the plus is not in the bar
	// at all: on a phone it is the pill above the bottom nav (AddButton), since
	// the top-right corner is the furthest point from a thumb. Both raise the
	// same two events.
	// request_only users may only request, so they see a trimmed menu (every
	// title kind, which the modals route to a request) under a "Request a title"
	// heading. admins/members get the full "Add to library" menu.
	type AddItem = {
		id: "movie" | "import" | "series" | "artist" | "book";
		label: string;
		desc: string;
		icon: typeof Film;
		soon?: boolean;
		divider?: boolean;
		requestable?: boolean;
	};
	const ADD_ITEMS: AddItem[] = [
		{
			id: "movie",
			label: i18n.common_movie(),
			desc: i18n.add_search_tmdb_track(),
			icon: Film,
			requestable: true,
		},
		{
			id: "series",
			label: i18n.settings_series(),
			desc: i18n.add_tv_anime_daily(),
			icon: Tv,
			requestable: true,
		},
		// An artist rather than an album: adding one follows every release.
		{
			id: "artist",
			label: i18n.common_artist(),
			desc: i18n.add_artist_desc(),
			icon: Music,
			requestable: true,
		},
		{
			id: "book",
			label: i18n.common_book(),
			desc: i18n.add_book_desc(),
			icon: BookOpen,
			requestable: true,
		},
		{
			id: "import",
			label: i18n.add_import_existing(),
			desc: i18n.add_adopt_on_disk(),
			icon: FolderInput,
			divider: true,
		},
	];

	let addHeading = $derived(
		auth.canAddDirectly ? i18n.action_add_to_library() : i18n.action_request_title(),
	);
	// request_only only sees the requestable items (the title kinds); Import is
	// admin-only, so members lose it too.
	let addItems = $derived.by(() => {
		const base = auth.canAddDirectly
			? ADD_ITEMS
			: ADD_ITEMS.filter((i) => i.requestable);
		return auth.isAdmin ? base : base.filter((i) => i.id !== "import");
	});

	let addOpen = $state(false);
	let addTrigger = $state<HTMLButtonElement | null>(null);
	let addMenu = $state<HTMLDivElement | null>(null);
	let addMenuTop = $state(0);
	let addMenuRight = $state(0);
	const ADD_MENU_W = 280;
	const ADD_MENU_GAP = 8;

	function recomputeAdd() {
		if (!addTrigger) return;
		const r = addTrigger.getBoundingClientRect();
		if (
			r.bottom < 0 ||
			r.top > window.innerHeight ||
			r.right < 0 ||
			r.left > window.innerWidth
		) {
			closeAdd();
			return;
		}
		addMenuTop = r.bottom + ADD_MENU_GAP;
		addMenuRight = Math.max(8, window.innerWidth - r.right);
	}

	async function openAddMenu() {
		addOpen = true;
		await tick();
		recomputeAdd();
		window.addEventListener("scroll", recomputeAdd, true);
		window.addEventListener("resize", recomputeAdd);
	}

	function closeAdd() {
		if (!addOpen) return;
		addOpen = false;
		window.removeEventListener("scroll", recomputeAdd, true);
		window.removeEventListener("resize", recomputeAdd);
	}

	function toggleAdd() {
		if (addOpen) closeAdd();
		else openAddMenu();
	}

	function pickAdd(item: AddItem) {
		closeAdd();
		if (item.soon) {
			toast.info(i18n.common_not_implemented({ label: item.label }));
			return;
		}
		if (item.id === "import") window.location.href = "/imports";
		else openAdd(item.id);
	}

	function onAddKey(e: KeyboardEvent) {
		if (!addOpen) return;
		if (e.key === "Escape") {
			e.preventDefault();
			closeAdd();
			addTrigger?.focus();
		}
	}
	function onAddDocClick(e: MouseEvent) {
		if (!addOpen) return;
		const t = e.target as Node;
		if (addMenu?.contains(t)) return;
		if (addTrigger?.contains(t)) return;
		closeAdd();
	}
	$effect(() => {
		if (addOpen) {
			document.addEventListener("mousedown", onAddDocClick);
			document.addEventListener("keydown", onAddKey);
			return () => {
				document.removeEventListener("mousedown", onAddDocClick);
				document.removeEventListener("keydown", onAddKey);
			};
		}
	});
	onDestroy(() => {
		window.removeEventListener("scroll", recomputeAdd, true);
		window.removeEventListener("resize", recomputeAdd);
	});

	function portal(node: HTMLElement) {
		document.body.appendChild(node);
		return {
			destroy() {
				node.parentNode?.removeChild(node);
			},
		};
	}
</script>

<!-- Near-opaque while it holds a selection: the count and select all are
     controls, and the rows scrolling under the usual 70% read through them. -->
<header
	class={twMerge(
		"sticky top-0 z-30 flex min-h-(--top-bar-height) items-center gap-2 border-b border-border bg-bg-deep/70 pl-4 pr-2 pt-[env(safe-area-inset-top)] backdrop-blur-md saturate-150 md:gap-4 md:px-8",
		selection && "max-md:bg-bg-deep/95",
	)}
>
	<div class={twMerge("min-w-0 flex-1", hideForSelection)}>
		<div class="flex h-[22px] min-w-0 items-center">
			{#if crumbs.length > 1}
				<nav
					aria-label={i18n.nav_breadcrumb()}
					class="flex min-w-0 items-center gap-2 text-sm text-fg-muted"
				>
					{#each crumbs as c, i (i)}
						{#if c.href}
							<a
								href={c.href}
								class="touch-hit shrink-0 transition hover:text-fg"
							>
								{c.label}
							</a>
						{:else if c.title}
							<h1 aria-current="page" class={titleClass}>{c.label}</h1>
						{:else}
							<span aria-current="page" class="truncate text-fg">{c.label}</span>
						{/if}
						{#if i < crumbs.length - 1}
							<span class="text-fg-faint" aria-hidden="true">/</span>
						{/if}
					{/each}
				</nav>
			{:else if barTitle}
				<h1 class={titleClass}>{barTitle}</h1>
			{/if}
		</div>
	</div>

	<!-- From md the search bar is two controls, one per pointer, picked by the
	     same `pointer-fine` media query that decides whether routes/search.svelte
	     draws inline or full-screen, so the two can never disagree. A touch
	     screen gets a link to the search page, whose field sits above the
	     on-screen keyboard (on a landscape tablet the keyboard covers most of
	     the palette's box); a mouse or trackpad gets the palette. -->
	{#snippet searchBarLabel()}
		<Search size={14} aria-hidden="true" />
		<span class="flex-1 truncate">{i18n.search_field_placeholder()}</span>
	{/snippet}
	<!-- No aria-label on either: the visible text is the name (WCAG 2.5.3). -->
	<a
		href="/search"
		class="{hideForSelection} {searchBarClass} md:not-pointer-fine:flex"
	>
		{@render searchBarLabel()}
	</a>
	<button
		type="button"
		onclick={openPalette}
		aria-keyshortcuts={isApple ? "Meta+K" : "Control+K"}
		class="{hideForSelection} {searchBarClass} md:pointer-fine:flex"
	>
		{@render searchBarLabel()}
		<kbd
			aria-hidden="true"
			class="hidden rounded border border-border bg-surface px-1.5 py-px font-mono text-[10.5px] text-fg-subtle lg:inline"
		>
			{modKey} K
		</kbd>
	</button>

	<!-- flex-none below lg: on a phone this group holds one 44px icon button, and
	     a flex-1 here took half the header from the breadcrumbs. -->
	<div class={twMerge("flex flex-none items-center justify-end gap-2 lg:flex-1", hideForSelection)}>
		<!-- A link, not the palette: below md search is a page of its own, so
		     Back closes it (routes/search.svelte). -->
		<Button
			variant="ghost"
			size="icon"
			class="md:hidden"
			href="/search"
		>
			<span class="sr-only">{i18n.common_search()}</span>
			<Search size={19} aria-hidden="true" />
		</Button>
		<button
			bind:this={addTrigger}
			type="button"
			onclick={toggleAdd}
			aria-label={addHeading}
			aria-haspopup="menu"
			aria-expanded={addOpen}
			title={addHeading}
			class="hidden h-10 w-10 place-items-center rounded-md text-fg-muted transition hover:bg-surface hover:text-fg md:grid"
		>
			<Plus size={18} aria-hidden="true" />
		</button>

		{#if auth.isAdmin}
			<HealthPill />
		{/if}
	</div>

	{#if selection}
		<div
			transition:fade={{ duration: 140 }}
			class="absolute inset-x-0 bottom-0 flex h-16 items-center gap-1 pl-1.5 pr-2 md:hidden"
			role="toolbar"
			aria-label={i18n.bulk_selection()}
		>
			<Button
				variant="ghost"
				size="icon"
				class="shrink-0"
				type="button"
				onclick={selection.onClear}
				aria-label={i18n.bulk_exit_selection()}
			>
				<X size={20} aria-hidden="true" />
			</Button>
			<span class={twMerge(titleClass, "min-w-0 flex-1 pl-1 tabular-nums")} aria-live="polite">
				{selection.count === 0
					? i18n.a11y_select_all_of({ items: selection.noun.items })
					: (selection.count === 1
							? i18n.common_n_selected_one
							: i18n.common_n_selected_other)({
							count: selection.count.toLocaleString(),
						})}
			</span>
			<button
				type="button"
				onclick={selection.count < selection.total
					? selection.onSelectAll
					: selection.onClear}
				class="h-11 shrink-0 rounded-full px-3 text-[14px] font-semibold text-accent-text transition active:bg-accent-soft"
			>
				{selection.count < selection.total
					? i18n.bulk_select_all_n({ total: selection.total })
					: i18n.common_clear()}
			</button>
		</div>
	{/if}
</header>

{#if addOpen}
	<div
		bind:this={addMenu}
		{@attach fromAction(portal)}
		role="menu"
		aria-label={addHeading}
		transition:fly={{ duration: 160, y: -4, easing: cubicOut }}
		class="add-menu fixed z-50 overflow-hidden rounded-md border border-border-strong bg-bg-elevated p-1 text-fg shadow-4"
		style:--menu-top="{addMenuTop}px"
		style:--menu-right="{addMenuRight}px"
		style:--menu-width="{ADD_MENU_W}px"
	>
		<div
			class="px-3 pb-1.5 pt-2 eyebrow text-[9.5px] text-fg-subtle"
		>
			{addHeading}
		</div>
		{#each addItems as item, i (item.id)}
			{#if item.divider && i > 0}
				<hr class="-mx-1 my-1 h-px border-0 bg-border" />
			{/if}
			<button
				role="menuitem"
				type="button"
				disabled={item.soon}
				onclick={() => pickAdd(item)}
				class={`flex w-full items-center gap-2.5 rounded-sm px-2.5 py-2 text-left transition-colors hover:bg-bg-hover focus-visible:bg-bg-hover focus-visible:outline-none ${
					item.soon ? "opacity-55 cursor-not-allowed hover:bg-transparent" : ""
				}`}
			>
				<span
					class="grid h-7 w-7 shrink-0 place-items-center rounded-sm bg-bg-card text-fg-muted"
				>
					<item.icon size={15} aria-hidden="true" />
				</span>
				<span class="flex min-w-0 flex-1 flex-col">
					<span class="text-[13px] font-medium leading-tight">
						{item.label}
					</span>
					<span class="mt-0.5 text-[10.5px] text-fg-subtle">
						{item.desc}
					</span>
				</span>
				{#if item.soon}
					<span
						class="rounded-sm border border-border px-1.5 py-px eyebrow text-[9px] text-fg-subtle"
					>
						{i18n.common_soon()}
					</span>
				{/if}
			</button>
		{/each}
	</div>
{/if}

<style>
	.add-menu {
		top: var(--menu-top);
		right: var(--menu-right);
		width: var(--menu-width);
	}
</style>
