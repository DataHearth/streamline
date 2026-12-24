<script lang="ts">
	import { RefreshCw } from "@lucide/svelte";
	import { twMerge } from "tailwind-merge";
	import { formatRelative, formatTime } from "@lib/dates";
	import type { SystemHealth } from "@lib/system-health.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// The health panel's title, when it was last checked, and the button that
	// checks again. `touch` is the phone sheet's drawing of the same row.
	let { health, touch = false }: { health: SystemHealth; touch?: boolean } = $props();

	// The sheet opens from a menu row that unmounts with its menu: without a
	// new home the focus falls back to the page under the sheet.
	let title = $state<HTMLHeadingElement | null>(null);
	$effect(() => {
		if (touch) title?.focus({ preventScroll: true });
	});

	const MIN = 60_000;
	let now = $state(Date.now());
	$effect(() => {
		// Read again on every new answer, or the last tick would leave it
		// checked in the future.
		void health.checkedAt;
		now = Date.now();
		const timer = setInterval(() => (now = Date.now()), 15_000);
		return () => clearInterval(timer);
	});

	let when = $derived.by(() => {
		if (!health.info) {
			return health.failed ? i18n.health_last_try({ time: formatTime(health.triedAt) }) : "";
		}
		const min = Math.floor((now - health.checkedAt) / MIN);
		if (min < 1) return i18n.health_checked_now();
		if (min < 60) return i18n.health_checked_min({ count: min });
		return i18n.health_checked({ when: formatRelative(new Date(health.checkedAt).toISOString()) });
	});

	// Spoken once a check asked for here is over: the button keeps the focus
	// and nothing else says what came back.
	let spoken = $state("");
	async function recheck() {
		spoken = "";
		await health.recheck();
		spoken = i18n.health_pill_label({ state: health.summary });
	}
</script>

<div class="min-w-0 flex-1">
	<h2
		bind:this={title}
		tabindex="-1"
		class={touch
			? "text-[17px] font-semibold tracking-tight text-fg focus:outline-none"
			: "text-[14px] font-semibold text-fg"}
	>
		{i18n.health_title()}
	</h2>
	{#if when}
		<p class={twMerge("mt-0.5 text-fg-subtle", touch ? "text-[12.5px]" : "text-[12px]")}>{when}</p>
	{/if}
	<p class="sr-only" role="status">{spoken}</p>
</div>
<!-- aria-disabled, not disabled: a disabled button drops the focus it holds. -->
<button
	type="button"
	onclick={recheck}
	aria-disabled={health.checking}
	aria-label={touch ? i18n.health_recheck() : undefined}
	class={touch
		? "grid h-11 w-11 shrink-0 place-items-center rounded-full bg-surface text-fg-muted transition active:bg-bg-hover"
		: "inline-flex h-8 shrink-0 items-center gap-1.5 rounded-md border border-border-strong bg-surface px-3 text-[12.5px] font-medium text-fg transition hover:bg-surface-2"}
>
	<RefreshCw
		size={touch ? 16 : 14}
		aria-hidden="true"
		class={health.checking ? "animate-spin motion-reduce:animate-none" : ""}
	/>
	{#if !touch}{i18n.health_recheck()}{/if}
</button>
