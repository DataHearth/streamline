<script lang="ts" module>
	// Where a row is wide enough for the manual search to say its name. The row
	// (or an ancestor of it) is the @container, and each width is what that row
	// takes in French with every label shown.
	const LABEL_FROM = {
		448: "hidden @md:inline",
		640: "hidden @min-[640px]:inline",
		720: "hidden @min-[720px]:inline",
		740: "hidden @min-[740px]:inline",
	} as const;

	// row: the movie and series heroes. hero: the 44px rows of music and books.
	// panel: a release or a format inside a card.
	const SIZES = {
		row: "h-11 gap-1.5 px-2 text-sm @min-[480px]:gap-2 @min-[480px]:px-4 lg:h-10",
		hero: "h-11 px-3 text-[14px] @min-[480px]:px-4",
		panel: "h-11 px-3 text-[13px] lg:h-9",
	} as const;
	const SQUARE = { row: "min-w-11 lg:min-w-10", hero: "min-w-11", panel: "min-w-11 lg:min-w-9" } as const;
</script>

<script lang="ts">
	import { LoaderCircle, Radar, Search } from "@lucide/svelte";
	import { twMerge } from "tailwind-merge";
	import type { SearchState } from "@lib/auto-search.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// The two searches of a title, always in this order and always drawn alike:
	// the automatic one (Radar, filled), which grabs on its own, then the manual
	// one (Search, outlined), which lists the releases to pick from. The buttons
	// are siblings with no wrapper, so they sit in the caller's own row.
	//
	// The automatic one is there only while something is missing (`onAuto` set),
	// and while its search runs.
	let {
		size = "hero",
		bar = false,
		beside = false,
		labelFrom = 640,
		onAuto,
		search = { phase: "idle" },
		count,
		countLabel,
		onManual,
	}: {
		size?: keyof typeof SIZES;
		// The phone's shape: the automatic search fills the row and the manual
		// one is an icon, or fills it itself when it is alone.
		bar?: boolean;
		// Another button fills the bar, so the manual search stays an icon.
		beside?: boolean;
		labelFrom?: keyof typeof LABEL_FROM;
		onAuto?: (() => void) | undefined;
		search?: SearchState;
		// How many things are missing, where a page can miss several.
		count?: number;
		// The same, in words ("12 wanted"), for the accessible name.
		countLabel?: string;
		onManual?: (() => void) | undefined;
	} = $props();

	let running = $derived(search.phase === "running");
	let auto = $derived(!!onAuto || running);
	let alone = $derived(bar && !auto && !beside);
	const base =
		"inline-flex shrink-0 items-center justify-center gap-2 whitespace-nowrap rounded-md border transition duration-150 active:scale-[0.97]";
</script>

{#if auto}
	<!-- aria-disabled, not disabled: a button that goes disabled under the
	     pointer drops the keyboard focus it holds. -->
	<button
		type="button"
		data-search="auto"
		onclick={() => !running && onAuto?.()}
		aria-disabled={running || undefined}
		aria-busy={running || undefined}
		aria-label={running
			? i18n.search_auto_running()
			: countLabel
				? `${i18n.action_auto_search()} · ${countLabel}`
				: i18n.action_auto_search()}
		class={twMerge(
			base,
			"font-semibold",
			bar ? "h-11 min-w-0 flex-1 px-3 text-[14px]" : SIZES[size],
			running
				? "cursor-progress border-accent-line bg-accent-soft text-accent-text active:scale-100"
				: "border-transparent bg-accent text-fg-on-accent hover:bg-accent-hover active:bg-accent-pressed",
		)}
	>
		{#if running}
			<LoaderCircle size={16} class="shrink-0 motion-safe:animate-spin" aria-hidden="true" />
			{#if bar || size === "panel"}
				{i18n.search_auto_running()}
			{:else}
				<span class="@min-[480px]:hidden">{i18n.common_searching()}</span>
				<span class="hidden @min-[480px]:inline">{i18n.search_auto_running()}</span>
			{/if}
		{:else}
			<Radar size={16} class="shrink-0" aria-hidden="true" />
			{i18n.action_auto_search()}
			{#if count}
				<span
					class={twMerge(
						"rounded-full bg-bg-deep/15 px-1.5 py-px font-mono text-[11.5px] font-medium leading-4",
						!bar && "hidden @min-[480px]:inline",
					)}>{count.toLocaleString()}</span
				>
			{/if}
		{/if}
	</button>
{/if}

{#if onManual}
	<button
		type="button"
		data-search="manual"
		onclick={onManual}
		aria-label={i18n.action_manual_search_ellipsis()}
		title={i18n.action_manual_search_ellipsis()}
		class={twMerge(
			base,
			"border-border-strong font-medium",
			alone
				? "h-11 min-w-0 flex-1 bg-bg-elevated px-3 text-[14px] text-fg active:bg-surface"
				: bar
					? "h-11 w-11 bg-bg-elevated text-fg-muted active:bg-surface"
					: [
							SIZES[size],
							SQUARE[size],
							size === "panel"
								? "bg-surface text-fg hover:bg-surface-2"
								: "bg-white/[0.08] text-fg backdrop-blur-sm hover:bg-white/[0.14]",
						],
		)}
	>
		<Search size={bar && !alone ? 18 : 16} class="shrink-0" aria-hidden="true" />
		{#if alone}
			{i18n.action_manual_search_ellipsis()}
		{:else if !bar}
			<span class={LABEL_FROM[labelFrom]}>{i18n.action_manual_search_ellipsis()}</span>
		{/if}
	</button>
{/if}
