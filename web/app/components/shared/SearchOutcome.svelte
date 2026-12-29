<script lang="ts">
	import { Clock, SearchX, TriangleAlert, X } from "@lucide/svelte";
	import { twMerge } from "tailwind-merge";
	import type { SearchState } from "@lib/auto-search.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// What the last automatic search came to when it grabbed nothing, on a line
	// beside its button. A grab needs no line: a toast says it and the title's
	// own status follows.
	let {
		search,
		onRetry,
		onManual,
		onDismiss,
		class: klass = "",
	}: {
		search: SearchState;
		onRetry?: (() => void) | undefined;
		// The manual search, where there is one: it lists what was turned down.
		onManual?: (() => void) | undefined;
		// Draws a close button, for the phone's pinned bar, which the line would
		// otherwise keep taller for as long as the page is open.
		onDismiss?: () => void;
		class?: string;
	} = $props();

	let issue = $derived(search.phase === "issue" ? search.issue : null);
	let line = $derived.by(() => {
		if (!issue) return null;
		const list = onManual ? { label: i18n.search_see_list(), run: onManual } : undefined;
		const retry = onRetry ? { label: i18n.common_retry(), run: onRetry } : undefined;
		switch (issue.kind) {
			case "none": {
				const n = issue.results;
				if (n === 0) return { icon: SearchX, tone: "text-fg-subtle", text: i18n.grab_no_releases() };
				const text =
					n === undefined
						? i18n.search_none_suitable()
						: (n === 1 ? i18n.search_none_suitable_one : i18n.search_none_suitable_other)({ count: n.toLocaleString() });
				return { icon: SearchX, tone: "text-fg-subtle", text, action: list };
			}
			case "failed":
				return { icon: TriangleAlert, tone: "text-status-failed", text: issue.message, action: retry };
			case "refused":
				return { icon: TriangleAlert, tone: "text-status-failed", text: i18n.search_grab_refused(), action: retry };
			case "nothing":
				return { icon: SearchX, tone: "text-fg-subtle", text: i18n.search_nothing_to_search() };
			case "silent":
				return { icon: Clock, tone: "text-fg-subtle", text: i18n.search_no_answer_yet() };
			default: {
				const unhandled: never = issue;
				return unhandled;
			}
		}
	});
</script>

<div role="status" class="contents">
	{#if line}
		{const Icon = $derived(line.icon)}
		<div data-search-outcome={issue?.kind} class={twMerge("flex items-start gap-2 text-[13px] leading-[18px] text-fg-muted", klass)}>
			<Icon size={16} class={twMerge("mt-px shrink-0", line.tone)} aria-hidden="true" />
			<p class="min-w-0 flex-1">
				{line.text}
				{#if line.action}
					<button
						type="button"
						onclick={line.action.run}
						class="touch-hit -my-[15px] font-semibold text-accent-text underline underline-offset-2 transition hover:text-accent lg:my-0"
					>
						{line.action.label}
					</button>
				{/if}
			</p>
			{#if onDismiss}
				<button
					type="button"
					onclick={onDismiss}
					aria-label={i18n.common_close()}
					class="-my-[13px] -mr-1 grid h-11 w-11 shrink-0 place-items-center text-fg-subtle"
				>
					<X size={16} aria-hidden="true" />
				</button>
			{/if}
		</div>
	{/if}
</div>
