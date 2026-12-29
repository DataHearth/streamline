<script lang="ts">
	import { countFuture } from "@lib/nouns";
	import { twMerge } from "tailwind-merge";
	import { missingEpisodes, seasonHeadline, seasonTallies } from "@lib/status";
	import SeasonProgress from "./SeasonProgress.svelte";
	import type { Season } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";

	let {
		seasons,
		selected,
		onSelect,
		vertical = false,
		showMonitored = true,
	}: {
		seasons: Season[];
		selected: number;
		onSelect: (n: number) => void;
		// The tablet two-pane layout stacks the strip down the left instead of
		// scrolling it across the top.
		vertical?: boolean;
		showMonitored?: boolean;
	} = $props();

	function pad(n: number): string {
		return String(n).padStart(2, "0");
	}
</script>

<div
	class={vertical
		? "flex flex-col gap-2"
		: "flex gap-2 overflow-x-auto pb-1"}
>
	{#each seasons as s (s.number)}
		{const active = $derived(selected === s.number)}
		{const missing = $derived(missingEpisodes(s.episodes ?? [], showMonitored))}
		{const headline = $derived(seasonHeadline(seasonTallies(s, showMonitored), missing))}
		<button
			type="button"
			onclick={() => onSelect(s.number)}
			aria-current={active ? "true" : undefined}
			class={twMerge(
				"flex flex-col gap-1.5 rounded-lg border p-3 text-left transition",
				vertical ? "w-full" : "w-48 shrink-0",
				active
					? "border-accent/60 bg-accent-soft"
					: "border-border bg-bg-elevated hover:border-border-strong",
			)}
		>
			<div class="font-mono text-xs font-semibold text-fg">
				{s.number === 0 ? i18n.series_specials_caps() : i18n.season_number({ number: pad(s.number) })}
			</div>
			{#if s.name && s.number !== 0}
				<div class="truncate text-[11px] text-fg-subtle">{s.name}</div>
			{/if}
			<div class="font-mono text-[11px] text-fg-muted">
				<span class="text-fg">{s.available ?? 0}</span>/{s.total ?? 0}
				{#if headline}
					<span class={headline.cls}>· {headline.text}</span>
				{/if}
				{#if (s.unaired ?? 0) > 0}
					<span class="text-fg-subtle">· {countFuture(s.unaired ?? 0)}</span>
				{/if}
			</div>
			<SeasonProgress season={s} {showMonitored} />
		</button>
	{/each}
</div>
