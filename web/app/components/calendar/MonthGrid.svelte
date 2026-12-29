<script lang="ts">
	import { onDestroy, tick } from "svelte";
	import { fromAction } from "svelte/attachments";
	import { MediaQuery } from "svelte/reactivity";
	import { fly } from "svelte/transition";
	import { cubicOut } from "svelte/easing";
	import { twMerge } from "tailwind-merge";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import {
		buildMonthGrid,
		dotToken,
		eventsForDay,
		isSameDay,
		resolveWeekStart,
		weekdayLabels,
		type CalendarEvent,
	} from "@lib/calendar";
	import EventDot from "./EventDot.svelte";

	let {
		year,
		month0,
		events,
	}: { year: number; month0: number; events: CalendarEvent[] } = $props();

	const weekStart = resolveWeekStart();
	const labels = weekdayLabels(weekStart);
	const today = new Date();
	const longDate = new Intl.DateTimeFormat(undefined, {
		weekday: "long",
		month: "long",
		day: "numeric",
	});

	let grid = $derived(buildMonthGrid(year, month0, weekStart));

	// A cell holds up to three rows. Three releases show as three; a fourth
	// spends the last row on "+N", so four or more show two and the button.
	//
	// From lg the grid is clamped to the viewport and its weeks share that
	// height, so a short window gives a six-week month rows too low for three:
	// the cell then holds the rows that fit, and "+N" still takes the last. It
	// never holds fewer than two, the first release and "+N" under it: a day
	// that showed a count and no title said nothing. A row is the cell's 2px
	// of border, 12px of padding and its 16.5px date line, then 21.75px per
	// chip on a 4px gap. Where two rows do not fit at that spacing the cell
	// closes its gaps to 2px and its vertical padding to 4px (`tight`), and
	// the weeks keep the 74px two chips then cost: a window shorter still
	// scrolls the grid. Below lg a cell grows with what it holds, and three
	// always fit.
	const MAX_VISIBLE = 3;
	const MIN_VISIBLE = 2;
	const CELL_CHROME = 30.5;
	const CHIP_ROW = 25.75;
	const WEEK_GAP = 6;
	const clamped = new MediaQuery("min-width: 1024px");
	let gridHeight = $state(0);
	let fit = $derived.by(() => {
		if (!clamped.current || gridHeight === 0) return MAX_VISIBLE;
		const weeks = grid.length;
		const row = (gridHeight - WEEK_GAP * (weeks - 1)) / weeks;
		// A pixel of slack: rows land on fractions, and a row a tenth of a
		// pixel short of three chips holds three.
		return Math.floor((row - CELL_CHROME + 1) / CHIP_ROW);
	});
	let slots = $derived(Math.min(MAX_VISIBLE, Math.max(MIN_VISIBLE, fit)));
	let tight = $derived(fit < MIN_VISIBLE);
	const POP_W = 248;
	const GAP = 6;

	let openKey = $state<string | null>(null);
	let popEvents = $state<CalendarEvent[]>([]);
	let popLabel = $state("");
	let triggerEl: HTMLButtonElement | null = null;
	let popEl = $state<HTMLDivElement | null>(null);
	let popTop = $state(0);
	let popLeft = $state(0);

	function recompute() {
		if (!triggerEl) return;
		const r = triggerEl.getBoundingClientRect();
		if (
			r.bottom < 0 ||
			r.top > window.innerHeight ||
			r.right < 0 ||
			r.left > window.innerWidth
		) {
			close();
			return;
		}
		const h = popEl?.offsetHeight ?? 220;
		const below = r.bottom + GAP;
		// Flip above the trigger when it would spill past the viewport bottom.
		popTop =
			below + h > window.innerHeight - 8 && r.top - GAP - h > 8
				? r.top - GAP - h
				: below;
		popLeft = Math.min(
			Math.max(8, r.left),
			Math.max(8, window.innerWidth - POP_W - 8),
		);
	}

	async function open(
		key: string,
		dayEvents: CalendarEvent[],
		label: string,
		el: HTMLButtonElement,
	) {
		triggerEl = el;
		popEvents = dayEvents;
		popLabel = label;
		openKey = key;
		await tick();
		recompute();
		window.addEventListener("scroll", recompute, true);
		window.addEventListener("resize", recompute);
		const first = popEl?.querySelector<HTMLElement>("a");
		first?.focus();
	}

	function close() {
		if (openKey === null) return;
		openKey = null;
		window.removeEventListener("scroll", recompute, true);
		window.removeEventListener("resize", recompute);
		triggerEl?.focus();
		triggerEl = null;
	}

	function onKey(e: KeyboardEvent) {
		if (e.key === "Escape") {
			e.preventDefault();
			close();
		}
	}

	function onDocPointer(e: MouseEvent) {
		const t = e.target as Node;
		if (popEl?.contains(t) || triggerEl?.contains(t)) return;
		close();
	}

	$effect(() => {
		if (openKey !== null) {
			document.addEventListener("mousedown", onDocPointer);
			document.addEventListener("keydown", onKey);
			return () => {
				document.removeEventListener("mousedown", onDocPointer);
				document.removeEventListener("keydown", onKey);
			};
		}
	});

	onDestroy(() => {
		window.removeEventListener("scroll", recompute, true);
		window.removeEventListener("resize", recompute);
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

<!-- md and up only: below that the phone renders DotGrid, so this carries no
     small-screen variants. -->
<div
	class="flex flex-col rounded-lg border border-border bg-bg-elevated p-2 lg:h-full lg:min-h-0"
>
	<div
		class="grid flex-none grid-cols-7 gap-1.5 px-1 pb-2"
		aria-hidden="true"
	>
		{#each labels as label (label)}
			<span
				class="eyebrow text-[9.5px] text-fg-subtle"
			>
				{label}
			</span>
		{/each}
	</div>

	<div
		class="weeks grid grid-cols-7 gap-1.5 lg:min-h-0 lg:flex-1 lg:overflow-y-auto"
		style:--weeks={grid.length}
		bind:clientHeight={gridHeight}
	>
		{#each grid as week, w (w)}
			{#each week as cell (cell.date.toISOString())}
				{const evs = $derived(eventsForDay(events, cell.date))}
				{const vis = $derived(evs.length <= slots ? evs.length : slots - 1)}
				{const isToday = $derived(isSameDay(cell.date, today))}
				{const key = $derived(cell.date.toDateString())}
				<div
					class={twMerge(
						"flex min-h-[92px] flex-col gap-1 overflow-hidden rounded-md border border-border p-1.5 lg:min-h-0",
						tight && "gap-0.5 py-1",
						// 60% is the dimmest that keeps the cell's text above 4.5:1.
						!cell.inMonth && "opacity-60",
						isToday && "ring-2 ring-inset ring-accent",
					)}
				>
					<div class="flex flex-none items-center justify-between">
						<span
							class={twMerge(
								"font-mono text-[11px] font-semibold tabular",
								isToday ? "text-accent-text" : "text-fg-muted",
							)}
						>
							{cell.date.getDate()}
						</span>
					</div>

					<!-- The chip carries the title and nothing else. A `shrink-0`
					     "S01E06" plus a dot claimed ~45px of a 74px chip, and the
					     title — the only flexible child — absorbed the whole
					     shortfall: every episode rendered one character. Kind is
					     already the 2px coloured left border, and the episode number
					     is in the tooltip, the +N popover and the day panel. -->
					{#each evs.slice(0, vis) as e (e.id)}
						<a
							href={e.href}
							title={e.subtitle ? `${e.title} · ${e.subtitle}` : e.title}
							style:--c="var(--kind-{dotToken(e)})"
							class="chip block flex-none truncate rounded bg-bg-card px-1.5 py-0.5 text-left text-[10.5px] font-medium text-fg transition-colors hover:bg-bg-hover focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring"
						>
							{e.title}
						</a>
					{/each}

					{#if evs.length > vis}
						<button
							type="button"
							aria-haspopup="dialog"
							aria-expanded={openKey === key}
							aria-label={i18n.calendar_show_remaining({
								count: evs.length - vis,
								date: longDate.format(cell.date),
							})}
							onclick={(ev) =>
								open(
									key,
									evs.slice(vis),
									longDate.format(cell.date),
									ev.currentTarget,
								)}
							class={twMerge(
								"flex-none rounded px-1 py-0.5 text-left font-mono text-[11px] min-h-11 lg:min-h-0 flex items-center transition-colors hover:text-fg focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring",
								cell.inMonth ? "text-fg-subtle" : "text-fg-muted",
							)}
						>
							<!-- One line, always: a wrapped label is two rows of a cell
							     that has one left for it. -->
							<span class="truncate">
								{i18n.calendar_more_count({ count: evs.length - vis })}
							</span>
						</button>
					{/if}
				</div>
			{/each}
		{/each}
	</div>
</div>

{#if openKey !== null}
	<div
		bind:this={popEl}
		{@attach fromAction(portal)}
		role="dialog"
		aria-label={i18n.calendar_releases_on({ day: popLabel })}
		transition:fly={{ duration: 140, y: -4, easing: cubicOut }}
		class="pop fixed z-50 flex max-h-[60vh] flex-col overflow-hidden rounded-md border border-border-strong bg-bg-elevated shadow-4"
		style:--pop-top="{popTop}px"
		style:--pop-left="{popLeft}px"
		style:--pop-w="{POP_W}px"
	>
		<div
			class="border-b border-border px-3 py-2 eyebrow text-[10px] text-fg-subtle"
		>
			{popLabel}
		</div>
		<div class="flex flex-col gap-1 overflow-y-auto p-1.5">
			{#each popEvents as e (e.id)}
				<a
					href={e.href}
					title={e.subtitle ? `${e.title} · ${e.subtitle}` : e.title}
					style:--c="var(--kind-{dotToken(e)})"
					class="chip flex items-center gap-2 overflow-hidden rounded bg-bg-card px-2 py-1.5 text-left text-[12px] text-fg transition-colors hover:bg-bg-hover focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring"
				>
					<EventDot kind={dotToken(e)} />
					<span class="truncate font-medium">{e.title}</span>
					{#if e.subtitle}
						<span class="shrink-0 font-mono text-[10px] text-fg-subtle">
							{e.subtitle}
						</span>
					{/if}
				</a>
			{/each}
		</div>
	</div>
{/if}

<style>
	/* Height-clamped from lg: the weeks share whatever the viewport leaves, so a
	   five- and a six-week month both fit without the page scrolling. A row may
	   get lower than three chips need; `slots` above then shows the ones that
	   fit. The floor is what the two rows a cell always has cost at the tight
	   spacing; under it the grid scrolls. */
	@media (min-width: 1024px) {
		.weeks {
			grid-template-rows: repeat(var(--weeks), minmax(74px, 1fr));
		}
	}
	.chip {
		border: 1px solid var(--border);
		border-left: 2px solid var(--c);
	}
	.chip:hover {
		border-color: var(--border-strong);
		border-left-color: var(--c);
	}
	.pop {
		top: var(--pop-top);
		left: var(--pop-left);
		width: var(--pop-w);
	}
</style>
