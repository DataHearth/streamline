<script lang="ts">
	import type { Snippet } from "svelte";
	import { Film, Search } from "@lucide/svelte";
	import MonitorToggle from "./MonitorToggle.svelte";
	import { twMerge } from "tailwind-merge";
	import { moviePosterUrl } from "@lib/posters";
	import Poster from "./Poster.svelte";
	import StatusPill from "./StatusPill.svelte";
	import ProgressBar from "./ProgressBar.svelte";
	import SelectBox from "./SelectBox.svelte";
	import type { StatusKind } from "./StatusPill.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import { formatDate } from "@lib/dates";
	import type { CoverMark } from "@lib/metadata-changes";
	import ChangeMark from "@components/changes/ChangeMark.svelte";

	type PosterMovie = {
		id: number;
		title: string;
		original_title?: string;
		year: number;
		// A release day when the caller has one (movies); series pass only a year,
		// and the caption prints whichever it was given.
		releaseDate?: string | null;
		status: StatusKind;
		monitored?: boolean;
		progress?: number;
		rating?: number;
		size_text?: string;
		resolution?: string;
	};

	let {
		movie,
		size = "md",
		detail,
		href,
		posterSrc,
		onMonitor,
		monitorPending = false,
		onSearch,
		selected = false,
		selectionActive = false,
		onSelect,
		onLongPress,
		kebab,
		mark,
	}: {
		movie: PosterMovie;
		size?: "sm" | "md" | "lg";
		// A qualifier under the title: what this card is here for when that is not
		// the title itself — the episodes an import landed ("S03E04 · Quartz").
		// Same vocabulary as eventSubject().detail.
		detail?: string;
		// Default to the movie detail route + movie poster; series pass their own.
		href?: string;
		posterSrc?: string;
		onMonitor?: () => void;
		// The monitor write is in flight.
		monitorPending?: boolean;
		onSearch?: () => void;
		// Selection is opt-in: pass onSelect to make the card selectable. The
		// checkbox hides behind hover until something is selected, so ordinary
		// browsing keeps the poster art clean.
		selected?: boolean;
		selectionActive?: boolean;
		onSelect?: (v: boolean) => void;
		// Touch has no hover to reveal the checkbox with: a press and hold enters
		// selection mode and takes this card with it.
		onLongPress?: () => void;
		kebab?: Snippet;
		// A provider change waits on this title (lib/metadata-changes).
		mark?: CoverMark;
	} = $props();

	let cardHref = $derived(href ?? `/movies/${movie.id}`);
	let cardPoster = $derived(posterSrc ?? moviePosterUrl(movie));
	// The same medium date the heroes print — the caption shares its line with the
	// rating, which is why it truncates rather than wrapping.
	let releasedText = $derived(formatDate(movie.releaseDate));

	// While a selection is in progress the whole card becomes a selection
	// target — clicking through to a detail page mid-triage loses the set.
	//
	// Capture phase, not bubble: Svelte delegates onclick to the app root, which
	// is *above* Routify's click scope, so a bubble-phase preventDefault lands
	// after Routify has already pushed the URL.
	function onCardClick(e: MouseEvent) {
		// The click that follows a long press would immediately undo it.
		if (longPressed) {
			longPressed = false;
			e.preventDefault();
			return;
		}
		if (!onSelect || !selectionActive) return;
		e.preventDefault();
		onSelect(!selected);
	}

	// ── Long press ───────────────────────────────────────────────────────────
	// Touch only: a mouse has hover, which already reveals the checkbox. 480ms
	// with 8px of slop, so a scroll that starts on a poster is still a scroll.
	const HOLD_MS = 480;
	const HOLD_SLOP = 8;
	let holdTimer: number | null = null;
	let holdX = 0;
	let holdY = 0;
	let longPressed = $state(false);
	let holding = $state(false);

	function cancelHold() {
		holding = false;
		if (holdTimer !== null) {
			clearTimeout(holdTimer);
			holdTimer = null;
		}
	}
	function onPointerDown(e: PointerEvent) {
		if (!onLongPress || selectionActive || e.pointerType === "mouse") return;
		cancelHold();
		holdX = e.clientX;
		holdY = e.clientY;
		longPressed = false;
		holding = true;
		holdTimer = window.setTimeout(() => {
			holdTimer = null;
			holding = false;
			longPressed = true;
			navigator.vibrate?.(10);
			onLongPress?.();
		}, HOLD_MS);
	}
	function onPointerMove(e: PointerEvent) {
		if (holdTimer === null) return;
		if (
			Math.abs(e.clientX - holdX) > HOLD_SLOP ||
			Math.abs(e.clientY - holdY) > HOLD_SLOP
		)
			cancelHold();
	}
	function onContextMenu(e: MouseEvent) {
		// Android fires the context menu on the same gesture.
		if (longPressed || holding) e.preventDefault();
	}

	function stop(handler?: (e: MouseEvent) => void) {
		return (e: MouseEvent) => {
			e.preventDefault();
			e.stopPropagation();
			handler?.(e);
		};
	}
</script>

<div
	id="poster-card-{movie.id}"
	class={twMerge(
		"group relative rounded-lg transition duration-200",
		"hover:scale-[1.02] hover:shadow-[var(--shadow-card-hover)]",
		"has-[:focus-visible]:scale-[1.02] has-[:focus-visible]:shadow-[var(--shadow-card-hover)]",
		size === "sm" && "w-[120px]",
		size === "md" && "w-full",
		size === "lg" && "w-[200px]",
		selected && "shadow-[0_0_0_2px_var(--accent),0_24px_48px_rgb(0_0_0_/0.5)]",
		holding && "scale-[0.97]",
	)}
>
	<a
		href={cardHref}
		onclickcapture={onCardClick}
		onpointerdown={onPointerDown}
		onpointermove={onPointerMove}
		onpointerup={cancelHold}
		onpointercancel={cancelHold}
		oncontextmenu={onContextMenu}
		class="relative block aspect-[2/3] w-full overflow-hidden rounded-lg [-webkit-touch-callout:none] focus:outline-none"
	>
		<div class="absolute inset-0 bg-bg-card"></div>
		<div class="absolute inset-0 grid place-items-center text-fg-faint">
			<Film class="h-10 w-10" aria-hidden="true" />
		</div>
		<Poster
			src={cardPoster}
			alt={i18n.common_poster_alt({ title: movie.title })}
			class="relative h-full w-full object-cover"
		/>
		<ChangeMark {mark} class="top-12" />

		<div
			class="pointer-events-none absolute inset-x-0 bottom-0 bg-gradient-to-t from-black/95 via-black/70 to-transparent px-3 pt-12 pb-2.5"
		>
			<p
				class="line-clamp-1 break-words group-hover:line-clamp-none group-has-[:focus-visible]:line-clamp-none text-sm font-semibold text-white drop-shadow-[0_1px_3px_rgb(0_0_0_/0.95)]"
				title={movie.title}
			>
				{movie.title}
			</p>
			{#if movie.original_title?.trim() && movie.original_title.trim() !== movie.title.trim()}
				<p
					class="line-clamp-1 break-words group-hover:line-clamp-none group-has-[:focus-visible]:line-clamp-none text-[11px] italic text-white/70 drop-shadow-[0_1px_2px_rgb(0_0_0_/0.9)]"
					title={movie.original_title}
				>
					{movie.original_title}
				</p>
			{/if}
			{#if detail}
				<p
					class="line-clamp-1 break-words group-hover:line-clamp-none group-has-[:focus-visible]:line-clamp-none mt-0.5 font-mono text-[11px] tracking-tight text-accent-text drop-shadow-[0_1px_2px_rgb(0_0_0_/0.9)]"
					title={detail}
				>
					{detail}
				</p>
			{/if}
			<p
				class="mt-0.5 truncate font-mono text-[11px] tracking-tight text-white/80 drop-shadow-[0_1px_2px_rgb(0_0_0_/0.9)]"
			>
				{releasedText || movie.year}{#if movie.rating && movie.rating > 0}{" "}<span class="text-white/70"
						>· ★ {movie.rating.toFixed(1)}</span
					>
				{/if}
			</p>
			{#if movie.resolution || movie.size_text}
				<p
					class="font-mono text-[11px] tracking-tight text-white/65 drop-shadow-[0_1px_2px_rgb(0_0_0_/0.9)]"
				>
					{[movie.resolution, movie.size_text].filter(Boolean).join(" · ")}
				</p>
			{/if}
		</div>

		<div
			class={twMerge(
				"absolute left-2 top-2 transition",
				onSelect &&
					(selectionActive
						? "opacity-0"
						: "group-hover:opacity-0 group-has-[:focus-visible]:opacity-0"),
			)}
		>
			<StatusPill
				status={movie.status}
				size="sm"
				live={movie.status === "downloading" || movie.status === "importing"}
			/>
		</div>

		<!-- An import has no percentage to report, so its bar runs indeterminate. -->
		{#if movie.status === "downloading" || movie.status === "importing"}
			<div class="absolute inset-x-0 bottom-0">
				<ProgressBar
					value={movie.status === "importing" ? undefined : movie.progress}
					status={movie.status}
					height={2}
					label={movie.status === "importing"
						? i18n.status_importing()
						: i18n.status_downloading()}
				/>
			</div>
		{/if}
	</a>

	{#if onSelect}
		<div
			class={twMerge(
				"absolute left-2 top-2 z-10 transition",
				selectionActive
					? "opacity-100"
					: "pointer-events-none opacity-0 group-hover:pointer-events-auto group-hover:opacity-100 group-has-[:focus-visible]:pointer-events-auto group-has-[:focus-visible]:opacity-100",
			)}
		>
			<SelectBox
				variant="card"
				checked={selected}
				onChange={(v) => onSelect(v)}
				label={selected
					? i18n.a11y_deselect_item({ title: movie.title })
					: i18n.a11y_select_item({ title: movie.title })}
			/>
		</div>
	{/if}

	{#if onMonitor && !selectionActive}
		<MonitorToggle
			monitored={movie.monitored ?? false}
			onToggle={stop(onMonitor)}
			pending={monitorPending}
			variant="overlay"
			class="absolute right-2 top-2 z-10"
		/>
	{/if}

	<div
		class="pointer-events-none absolute right-2 bottom-2 flex translate-y-1 gap-1 opacity-0 transition duration-200 group-hover:pointer-events-auto group-hover:translate-y-0 group-hover:opacity-100 group-has-[:focus-visible]:pointer-events-auto group-has-[:focus-visible]:translate-y-0 group-has-[:focus-visible]:opacity-100"
	>
		{#if onSearch}
			<button
				type="button"
				onclick={stop(onSearch)}
				aria-label={i18n.action_search_releases()}
				class="grid h-10 w-10 place-items-center rounded-full border border-white/10 bg-black/65 text-white backdrop-blur-sm transition hover:bg-black/80 lg:h-7 lg:w-7"
			>
				<Search size={14} aria-hidden="true" />
			</button>
		{/if}
		{#if kebab}
			{@render kebab()}
		{/if}
	</div>
</div>
