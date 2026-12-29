<script lang="ts">
	import { onMount, type Snippet } from "svelte";
	import Sidebar from "./Sidebar.svelte";
	import SidebarRail from "./SidebarRail.svelte";
	import BottomNav from "./BottomNav.svelte";
	import AddButton from "./AddButton.svelte";
	import TopBar from "./TopBar.svelte";
	import CommandPalette from "./CommandPalette.svelte";
	import Lazy from "@components/shared/Lazy.svelte";
	import { restoreScrollOnBack } from "@lib/scroll-restore";
	import { BELOW_MD, createMediaQuery } from "@lib/viewport.svelte";
	import { keyboardUp } from "@lib/keyboard.svelte";
	import { twMerge } from "tailwind-merge";
	import { onOpenAdd } from "@lib/add-flow";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// `full` gives a page the whole window: no navigation, no top bar, and a
	// main area that does not scroll, the page having panes of its own.
	let { children, full = false }: { children: Snippet; full?: boolean } = $props();

	let addMovieOpen = $state(false);
	let addSeriesOpen = $state(false);
	let addArtistOpen = $state(false);
	let addBookOpen = $state(false);
	// Set on every open, so an opener sending no query clears the last one.
	let addQuery = $state("");
	// Below md the add/request flow is a full-screen search rather than the split
	// modal, and search itself is a page (/search) rather than the centred
	// palette — different components, not something CSS can pick. From md the
	// palette is mounted for a mouse's search bar and for Ctrl/⌘+K on any
	// pointer; a touch screen's search bar is a link to /search (TopBar).
	const belowMd = createMediaQuery(BELOW_MD);
	let compact = $derived(belowMd());
	let main = $state<HTMLElement | null>(null);

	// The add flows are fetched when first opened: the shell is on every page,
	// and these four pull in the lookup panels with them.
	const addMovieModal = () => import("@components/movies/AddMovieModal.svelte");
	const addSeriesModal = () => import("@components/series/AddSeriesModal.svelte");
	const addMusicBookModal = () => import("@components/shared/AddMusicBookModal.svelte");
	const mediaLookupScreen = () => import("@components/shared/MediaLookupScreen.svelte");
	const musicBookLookupScreen = () => import("@components/shared/MusicBookLookupScreen.svelte");

	onMount(() => (main ? restoreScrollOnBack(main) : undefined));

	onMount(() => {
		const offAdd = onOpenAdd((kind, query) => {
			addQuery = query;
			if (kind === "movie") addMovieOpen = true;
			else if (kind === "series") addSeriesOpen = true;
			else if (kind === "artist") addArtistOpen = true;
			else addBookOpen = true;
		});
		return offAdd;
	});
</script>

<!-- Where the layout viewport keeps its height under the on-screen keyboard
     (iOS Safari), --keyboard-inset (lib/keyboard.svelte.ts) is the part the
     keyboard covers, and the shell stops above it. Elsewhere it is 0. -->
<div class="flex h-[calc(100dvh_-_var(--keyboard-inset,0px))] overflow-hidden text-fg">
	<a
		href="#main"
		class="skip-link sr-only focus:not-sr-only rounded-md bg-accent px-3 py-2 text-sm font-semibold text-fg-on-accent shadow-lg"
	>
		{i18n.a11y_skip_to_content()}
	</a>
	{#if !full}
		<Sidebar />
		<SidebarRail />
	{/if}
	<!-- scrollbar-gutter keeps the content width identical whether or not a route
	     scrolls; without it a taller tab reclaims the scrollbar's ~15px and
	     reflows anything sitting on a wrap boundary. `relative` makes it the
	     containing block of every absolute descendant with no positioned
	     ancestor of its own (an `sr-only` label, mostly): without it those
	     resolve against <body>, escape this scroller's clip and stretch the
	     document, which then draws a second scrollbar beside this one.
	     The bottom padding clears the fixed BottomNav below md, which is its
	     row plus the safe-area inset, so the inset belongs here as well: on a
	     device with one the nav otherwise covers the end of every page. While
	     the on-screen keyboard is up the nav is hidden, and the page ends at
	     the keyboard. -->
	<main
		bind:this={main}
		id="main"
		class={twMerge(
			"relative min-w-0 flex-1 overflow-y-auto pb-[calc(5rem+env(safe-area-inset-bottom))] [scrollbar-gutter:stable] md:pb-0",
			(keyboardUp() || full) && "pb-0",
			full && "overflow-hidden [scrollbar-gutter:auto]",
		)}
	>
		{#if !full}<TopBar />{/if}
		{@render children?.()}
	</main>
	{#if !full}
		<BottomNav />
		<AddButton />
	{/if}
</div>
{#if !compact}
	<CommandPalette />
{/if}

{#if compact}
	<Lazy
		when={addMovieOpen}
		load={mediaLookupScreen}
		props={{ kind: "movie", open: addMovieOpen, seedQuery: addQuery, onClose: () => (addMovieOpen = false) }}
	/>
	<Lazy
		when={addSeriesOpen}
		load={mediaLookupScreen}
		props={{ kind: "series", open: addSeriesOpen, seedQuery: addQuery, onClose: () => (addSeriesOpen = false) }}
	/>
	<Lazy
		when={addArtistOpen}
		load={musicBookLookupScreen}
		props={{ kind: "artist", open: addArtistOpen, seedQuery: addQuery, onClose: () => (addArtistOpen = false) }}
	/>
	<Lazy
		when={addBookOpen}
		load={musicBookLookupScreen}
		props={{ kind: "book", open: addBookOpen, seedQuery: addQuery, onClose: () => (addBookOpen = false) }}
	/>
{:else}
	<Lazy
		when={addMovieOpen}
		load={addMovieModal}
		props={{ open: addMovieOpen, seedQuery: addQuery, onClose: () => (addMovieOpen = false) }}
	/>
	<Lazy
		when={addSeriesOpen}
		load={addSeriesModal}
		props={{ open: addSeriesOpen, seedQuery: addQuery, onClose: () => (addSeriesOpen = false) }}
	/>
	<Lazy
		when={addArtistOpen}
		load={addMusicBookModal}
		props={{ kind: "artist", open: addArtistOpen, seedQuery: addQuery, onClose: () => (addArtistOpen = false) }}
	/>
	<Lazy
		when={addBookOpen}
		load={addMusicBookModal}
		props={{ kind: "book", open: addBookOpen, seedQuery: addQuery, onClose: () => (addBookOpen = false) }}
	/>
{/if}

<style>
	/* Touch layouts have no pointer to grab a bar with, and a bar that appears
	   the moment content overflows steals width from the text under it — the
	   add sheet's synopsis reflowing mid-drag is the visible case. Hide the
	   bars below lg; scrolling itself is untouched. */
	@media (max-width: 1023px) {
		:global(*) {
			scrollbar-width: none;
			-ms-overflow-style: none;
		}
		:global(*::-webkit-scrollbar) {
			display: none;
		}
	}
</style>
