<script lang="ts" module>
	export type ActivitySwitchView = "queue" | "history" | "events" | "blocked";
</script>

<script lang="ts">
	import { fromAction } from "svelte/attachments";
	import { twMerge } from "tailwind-merge";
	import { dragScroll } from "@lib/drag-scroll";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// Queue, History, Events and Blocked are four readings of one page, so this
	// switches between them in place. Torrents is NOT one more cell: it's a
	// separate route, and the nav (sidebar from md, the Activity sheet on phone)
	// is where you go between pages.
	type View = ActivitySwitchView;

	let {
		view = "queue",
		counts,
		onViewChange,
	}: {
		view?: View;
		counts: { queue?: number; history?: number; events?: number; blocked?: number };
		onViewChange: (v: View) => void;
	} = $props();

	let cells = $derived<{ key: View; label: string; count?: number }[]>([
		{ key: "queue", label: i18n.activity_queue(), count: counts.queue },
		{ key: "history", label: i18n.activity_history(), count: counts.history },
		{ key: "events", label: i18n.activity_events(), count: counts.events },
		{ key: "blocked", label: i18n.blocked_tab(), count: counts.blocked },
	]);

	const cell =
		"inline-flex min-h-11 flex-auto shrink-0 items-center justify-center gap-1 whitespace-nowrap rounded-sm px-1.5 py-1.5 text-[12.5px] font-medium transition max-[379px]:gap-0.5 max-[379px]:px-1 md:min-h-0 md:flex-none md:gap-1.5 md:px-3";
	const on = "bg-accent-soft text-accent-text";
	const off = "text-fg-subtle hover:text-fg";
	const num = "font-mono text-[10.5px] tabular-nums";

	// The four cells fit a 360px phone in French with counts this short; past
	// that the strip scrolls like the filter chips, the active cell in view.
	const short = (n: number) => (n > 99 ? "99+" : String(n));
	let strip = $state<HTMLElement | null>(null);
	$effect(() => {
		view;
		strip
			?.querySelector<HTMLElement>('[aria-pressed="true"]')
			?.scrollIntoView({ block: "nearest", inline: "nearest" });
	});
</script>

<fieldset
	class="min-w-0 flex w-full shrink-0 rounded-md border border-border bg-bg-elevated p-[3px] md:w-auto"
	aria-label={i18n.activity_view()}
>
	<div
		bind:this={strip}
		{@attach fromAction(dragScroll)}
		class="filter-chips flex min-w-0 flex-1 items-center gap-0.5 overflow-x-auto overscroll-x-contain [scrollbar-width:none] [touch-action:pan-x_pan-y] [&::-webkit-scrollbar]:hidden"
	>
		{#each cells as c (c.key)}
			<button
				type="button"
				onclick={() => onViewChange(c.key)}
				aria-pressed={view === c.key}
				class={twMerge(cell, view === c.key ? on : off)}
			>
				{c.label}
				{#if c.count !== undefined}
					<span class={twMerge(num, view === c.key ? "opacity-80" : "text-fg-subtle")}>
						<span class="md:hidden">{short(c.count)}</span>
						<span class="hidden md:inline">{c.count}</span>
					</span>
				{/if}
			</button>
		{/each}
	</div>
</fieldset>
