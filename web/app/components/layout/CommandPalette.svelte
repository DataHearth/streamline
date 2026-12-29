<script lang="ts">
	import { onMount, tick } from "svelte";
	import { Search, Film, Tv, ArrowRight, Music, BookOpen, LoaderCircle } from "@lucide/svelte";
	import { twMerge } from "tailwind-merge";
	import { isPaletteShortcut } from "@lib/platform";
	import { initials } from "@lib/people";
	import { moviePosterUrl, tvPosterUrl } from "@lib/posters";
	import Poster from "@components/shared/Poster.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import Img from "@components/shared/Img.svelte";
	import LookupStrip from "./LookupStrip.svelte";
	import {
		createSearchModel,
		isTitleItem,
		itemKindLabel,
		itemSubline,
		searchNav,
		type SearchItem,
	} from "@lib/search-model.svelte";

	let open = $state(false);
	let closing = $state(false);
	let query = $state("");
	let cursor = $state(0);
	let inputEl = $state<HTMLInputElement | null>(null);
	let dialogEl = $state<HTMLDialogElement | null>(null);
	let prevFocus: HTMLElement | null = null;

	// The list itself lives in lib/search-model: the search page shows the same
	// items, ordered for touch. Here it keeps the palette's order — pages and
	// actions first, titles under them.
	const model = createSearchModel(() => query, {});
	const navigateTo = searchNav();
	let sections = $derived(model.sections);
	let flat = $derived(model.flat);
	// The lookup chips close `flat`, so their cursor stops start here.
	let lookupBase = $derived(flat.length - model.lookups.length);

	function indexOf(sectionIdx: number, itemIdx: number): number {
		const before = sections
			.slice(0, sectionIdx)
			.reduce((n, s) => n + s.items.length, 0);
		return before + itemIdx;
	}

	// Opened from the top bar with a fine pointer only (a touch screen's search
	// bar links to /search instead, see TopBar), and by Ctrl/⌘+K on any
	// pointer: a shortcut means a hardware keyboard, so no on-screen keyboard
	// rises over this box, and as a top-layer dialog it opens over the add
	// flow without the route change that would close it. On /search the page
	// takes the shortcut for its own field first (onKeydown skips it).
	async function show() {
		if (open) return;
		prevFocus = document.activeElement as HTMLElement | null;
		open = true;
		query = "";
		cursor = 0;
		await tick();
		dialogEl?.showModal();
		await tick();
		inputEl?.focus();
	}

	function restoreFocus() {
		queueMicrotask(() => prevFocus?.focus());
	}

	// `then` replaces the focus restore, once the dialog has closed.
	function hide(then?: () => void) {
		if (!open || closing) return;
		const d = dialogEl;
		const done = () => (then ? then() : restoreFocus());
		if (!d?.open) {
			open = false;
			then?.();
			return;
		}
		// Reduced motion: close immediately, no exit transition to wait on.
		if (window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
			open = false;
			d.close();
			done();
			return;
		}
		// Animate the exit by fading the box out (.is-closing) while the dialog
		// stays open, then close() on transitionend. close()-ing first and
		// relying on a display/overlay allow-discrete transition doesn't work
		// here — that discrete transition gets cancelled mid-flight.
		let timer = 0;
		const finish = () => {
			window.clearTimeout(timer);
			d.removeEventListener("transitionend", onEnd);
			closing = false;
			open = false;
			d.close();
			done();
		};
		const onEnd = (e: TransitionEvent) => {
			if (e.target === d && e.propertyName === "opacity") finish();
		};
		closing = true;
		d.addEventListener("transitionend", onEnd);
		timer = window.setTimeout(finish, 220);
	}

	function onCancel(e: Event) {
		// Native Escape closes instantly with no exit animation — run ours.
		e.preventDefault();
		hide();
	}

	function activate(item: SearchItem) {
		// These open another dialog, which can't take focus while this modal
		// <dialog> still makes the rest of the page inert.
		if (item.kind === "action" || item.kind === "lookup") {
			hide(() => navigateTo(item));
			return;
		}
		hide();
		navigateTo(item);
	}

	function onKeydown(e: KeyboardEvent) {
		if (!open) {
			if (isPaletteShortcut(e)) {
				// Taken by the page: /search focuses its own field instead.
				if (e.defaultPrevented) return;
				const active = document.activeElement as HTMLElement | null;
				const isInField =
					active &&
					(active.tagName === "INPUT" ||
						active.tagName === "TEXTAREA" ||
						active.isContentEditable);
				if (isInField) return;
				e.preventDefault();
				show();
			}
			return;
		}
		// Escape is left to the native <dialog>, which closes with the exit
		// animation and fires `close` → hide() for state cleanup.
		if (e.key === "ArrowDown") {
			e.preventDefault();
			if (flat.length === 0) return;
			cursor = (cursor + 1) % flat.length;
			scrollCursorIntoView();
		} else if (e.key === "ArrowUp") {
			e.preventDefault();
			if (flat.length === 0) return;
			cursor = (cursor - 1 + flat.length) % flat.length;
			scrollCursorIntoView();
		} else if (e.key === "Enter") {
			e.preventDefault();
			const item = flat[cursor];
			// With nothing matched yet the cursor starts on a lookup chip, and
			// until the library has answered that is no verdict: the title may
			// be there.
			if (!item || (item.kind === "lookup" && model.pending && !model.matched)) return;
			activate(item);
		}
	}

	function scrollCursorIntoView() {
		queueMicrotask(() => {
			dialogEl
				?.querySelector<HTMLElement>("[data-cmd-active]")
				?.scrollIntoView({ block: "nearest" });
		});
	}

	function onOpenEvent() {
		show();
	}

	function onBackdropClick(e: MouseEvent) {
		if (e.target === dialogEl) hide();
	}

	$effect(() => {
		// Reset cursor when query or sections shrink
		void query;
		void sections;
		cursor = 0;
	});

	onMount(() => {
		window.addEventListener("keydown", onKeydown);
		window.addEventListener("streamline:open-palette", onOpenEvent);
		return () => {
			window.removeEventListener("keydown", onKeydown);
			window.removeEventListener("streamline:open-palette", onOpenEvent);
		};
	});
</script>

<!-- biome-ignore lint/a11y/useKeyWithClickEvents: a click on the ::backdrop lands on the dialog; Escape is its oncancel -->
<dialog
	bind:this={dialogEl}
	aria-label={i18n.palette_label()}
	class={[
		"palette max-h-[70dvh] w-[min(640px,92vw)] overflow-hidden rounded-xl border border-border-strong bg-bg-elevated text-fg shadow-4",
		{ "is-closing": closing },
	]}
	onclick={onBackdropClick}
	oncancel={onCancel}
	onclose={() => hide()}
>
	<div class="flex flex-col max-h-[70dvh]">
			<div
				class="search-row flex items-center gap-3 border-b border-border px-4 py-3"
			>
				{#if model.pending}
					<LoaderCircle
						size={16}
						class="search-icon shrink-0 animate-spin text-accent"
						aria-hidden="true"
					/>
				{:else}
					<Search
						size={16}
						class="search-icon shrink-0 text-fg-subtle"
						aria-hidden="true"
					/>
				{/if}
				<input
					bind:this={inputEl}
					bind:value={query}
					type="text"
					placeholder={i18n.palette_placeholder()}
					class="search-input flex-1 border-0 bg-transparent text-[15px] text-fg placeholder:text-fg-subtle"
					autocomplete="off"
					spellcheck="false"
				/>
				<kbd
					class="rounded border border-border bg-surface px-1.5 py-0.5 font-mono text-[10px] text-fg-subtle"
					>ESC</kbd
				>
			</div>

			<div class="flex-1 overflow-y-auto p-1.5">
				{#each sections as section, sIdx (section.label)}
					<div
						class="px-3 pt-2.5 pb-1 eyebrow text-[9.5px] text-fg-subtle"
					>
						{section.label}
					</div>
					{#each section.items as item, iIdx (`${item.kind}-${iIdx}`)}
						{const flatIdx = $derived(indexOf(sIdx, iIdx))}
						{const active = $derived(flatIdx === cursor)}
						<button
							type="button"
							onmouseenter={() => (cursor = flatIdx)}
							onclick={() => activate(item)}
							data-cmd-active={active ? "" : undefined}
							class={twMerge(
								"flex w-full items-center gap-3 rounded-md px-3 py-2 text-left transition-colors",
								active
									? "bg-accent-soft text-fg"
									: "text-fg-muted hover:text-fg",
							)}
						>
							<!-- One slot for every kind, as wide as the widest art: posters
							     centre in it and the titles line up. -->
							<span class="grid w-8 shrink-0 place-items-center">
							{#if item.kind === "movie" || item.kind === "series" || item.kind === "episode"}
								{const MediaIcon = $derived(item.kind === "movie" ? Film : Tv)}
								{const poster =
									$derived(item.kind === "movie"
										? moviePosterUrl({ id: item.id })
										: tvPosterUrl(item.kind === "episode" ? item.seriesId : item.id))}
								<div
									class="relative h-9 w-6 shrink-0 overflow-hidden rounded-md bg-surface-2"
								>
									<div
										class="absolute inset-0 grid place-items-center text-fg-muted"
									>
										<MediaIcon size={14} aria-hidden="true" />
									</div>
									<Poster
										src={poster}
										alt={i18n.common_poster_alt({ title: item.label })}
										class="relative h-full w-full object-cover"
									/>
								</div>
							{:else if item.kind === "artist" || item.kind === "album" || item.kind === "track" || item.kind === "book"}
								<div
									class={twMerge(
										"relative shrink-0 overflow-hidden bg-surface-2",
										item.kind === "artist" && "h-7 w-7 rounded-full",
										(item.kind === "album" || item.kind === "track") && "h-8 w-8 rounded-md",
										item.kind === "book" && "h-9 w-6 rounded-md",
									)}
								>
									<div class="absolute inset-0 grid place-items-center text-fg-muted">
										{#if item.kind === "artist" || item.kind === "album" || item.kind === "track"}
											<Music size={13} aria-hidden="true" />
										{:else}
											<BookOpen size={13} aria-hidden="true" />
										{/if}
									</div>
									{#if item.image}
										<Img src={item.image} alt="" class="relative h-full w-full object-cover" />
									{/if}
								</div>
							{:else if item.kind === "person"}
								<div
									class="relative h-7 w-7 shrink-0 overflow-hidden rounded-full bg-surface-2"
								>
									{#if item.profile_url}
										<Img
											src={item.profile_url}
											alt={item.label}
											loading="lazy"
											class="h-full w-full object-cover"
										/>
									{:else}
										<span
											class="grid h-full w-full place-items-center font-mono text-[10px] font-bold text-fg-muted"
										>
											{initials(item.label)}
										</span>
									{/if}
								</div>
							{:else}
								{const Icon = $derived(item.icon)}
								<div
									class={twMerge(
										"grid h-7 w-7 shrink-0 place-items-center rounded-md transition-colors",
										active
											? "bg-accent text-fg-on-accent"
											: "bg-surface-2 text-fg-muted",
									)}
								>
									<Icon size={14} aria-hidden="true" />
								</div>
							{/if}
							</span>
							<div class="min-w-0 flex-1">
								<div class="truncate text-[13px] font-medium">
									{item.label}
								</div>
								{#if isTitleItem(item) && itemSubline(item)}
									<div
										class="truncate font-mono text-[10.5px] text-fg-subtle"
									>
										{itemSubline(item)}
									</div>
								{:else if item.kind === "person"}
									<div
										class="truncate font-mono text-[10.5px] text-fg-subtle"
									>
										{item.credits === 1
											? i18n.person_credit_count_one({ count: item.credits })
											: i18n.person_credit_count_other({ count: item.credits })}
									</div>
								{/if}
							</div>
							<span
								class="eyebrow text-[9.5px] text-fg-subtle"
							>
								{itemKindLabel(item)}
							</span>
							{#if active}
								<ArrowRight
									size={12}
									class="shrink-0 text-fg-faint"
									aria-hidden="true"
								/>
							{/if}
						</button>
					{/each}
				{/each}

				{#if !model.matched}
					<div role="status" class="px-3 py-8 text-center text-[12.5px] text-fg-subtle">
						{model.pending
							? i18n.common_searching()
							: model.lookups.length
								? i18n.search_no_library_matches_for({ query: query.trim() })
								: i18n.search_no_matches_for({ query: query.trim() })}
					</div>
				{/if}
			</div>

			<LookupStrip
				items={model.lookups}
				active={cursor - lookupBase}
				onhover={(i) => (cursor = lookupBase + i)}
				onpick={activate}
				class="border-t border-border px-4 py-2.5"
			/>

			<footer
				class="flex items-center gap-4 border-t border-border bg-bg-base px-4 py-2 font-mono text-[10.5px] text-fg-subtle"
			>
				<span>
					<kbd
						class="mr-1 rounded border border-border bg-surface px-1 py-px text-fg-subtle"
						>↑</kbd
					><kbd
						class="mr-1 rounded border border-border bg-surface px-1 py-px text-fg-subtle"
						>↓</kbd
					> {i18n.palette_hint_navigate()}
				</span>
				<span>
					<kbd
						class="mr-1 rounded border border-border bg-surface px-1 py-px text-fg-subtle"
						>↵</kbd
					> {i18n.palette_hint_select()}
				</span>
				<span>
					<kbd
						class="mr-1 rounded border border-border bg-surface px-1 py-px text-fg-subtle"
						>{i18n.palette_esc()}</kbd
					> {i18n.palette_hint_close()}
				</span>
			</footer>
		</div>
</dialog>

<style>
	/* Open/close animation matches Modal.svelte (modalIn): opacity + 8px
	   translateY + 0.97→1 scale, with a faster exit.

	   Enter rides the native showModal() via @starting-style. The exit is
	   driven by JS (hide()): it adds .is-closing to fade the box *while the
	   dialog stays open*, then calls close() on transitionend. We deliberately
	   avoid display/overlay `allow-discrete` — that discrete transition starts
	   late and gets cancelled mid-flight in this app, killing the exit. */
	.palette {
		margin: 12vh auto 0;
		opacity: 0;
		transform: translateY(8px) scale(0.97);
	}
	.palette[open] {
		opacity: 1;
		transform: none;
		/* enter timing matches Modal's 180ms cubicOut */
		transition:
			opacity 180ms cubic-bezier(0.33, 1, 0.68, 1),
			transform 180ms cubic-bezier(0.33, 1, 0.68, 1);
	}
	@starting-style {
		.palette[open] {
			opacity: 0;
			transform: translateY(8px) scale(0.97);
		}
	}
	/* exit: faster (~67% of enter), ease-in */
	.palette[open].is-closing {
		opacity: 0;
		transform: translateY(8px) scale(0.97);
		transition:
			opacity 120ms cubic-bezier(0.32, 0, 0.67, 0),
			transform 120ms cubic-bezier(0.32, 0, 0.67, 0);
	}
	.palette::backdrop {
		background: rgb(2 2 3 / 0);
		backdrop-filter: blur(0);
	}
	.palette[open]::backdrop {
		background: rgb(2 2 3 / 0.6);
		backdrop-filter: blur(8px);
		transition:
			background 180ms ease-out,
			backdrop-filter 180ms ease-out;
	}
	@starting-style {
		.palette[open]::backdrop {
			background: rgb(2 2 3 / 0);
			backdrop-filter: blur(0);
		}
	}
	.palette[open].is-closing::backdrop {
		background: rgb(2 2 3 / 0);
		backdrop-filter: blur(0);
		transition:
			background 120ms ease-in,
			backdrop-filter 120ms ease-in;
	}
	@media (prefers-reduced-motion: reduce) {
		.palette[open],
		.palette[open].is-closing,
		.palette[open]::backdrop,
		.palette[open].is-closing::backdrop {
			transition: none;
		}
	}
	.search-row:focus-within {
		background: color-mix(in srgb, var(--accent) 4%, transparent);
	}
	.search-row:focus-within :global(.search-icon) {
		color: var(--accent);
	}
	.search-input:focus,
	.search-input:focus-visible {
		outline: none;
		box-shadow: none;
		border-radius: 0;
	}
</style>
