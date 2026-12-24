<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import { Ban, ChevronRight } from "@lucide/svelte";
	import StatusPill from "@components/shared/StatusPill.svelte";
	import ProgressBar from "@components/shared/ProgressBar.svelte";
	import SelectBox from "@components/shared/SelectBox.svelte";
	import { twMerge } from "tailwind-merge";
	import { entryHeading, entryHref, entryRelease, holdSummary, stalledLabel } from "@lib/activity-touch";
	import { pillStatus, formatBytes, formatSpeed, formatEta } from "@lib/format";
	import { formatRelative, formatDateTime } from "@lib/dates";
	import type { QueueEntry, HistoryEntry } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";

	let {
		item,
		view,
		expanded,
		onToggle,
		onResolve,
		checked,
		onCheck,
	}: {
		item: QueueEntry | HistoryEntry;
		view: "queue" | "history";
		expanded: boolean;
		onToggle: (id: number) => void;
		onResolve?: (item: QueueEntry) => void;
		// Bulk selection; undefined when the table has no checkbox column.
		checked?: boolean;
		onCheck?: (id: number, on: boolean) => void;
	} = $props();

	const pad = "py-3";
	// Data columns hold their content width; the title column takes the remainder
	// and truncates (w-full + max-w-0), so a long release can't widen the table.
	const tight = "w-px whitespace-nowrap";
	let isActive = $derived(view === "queue" && item.status === "downloading");
	let queue = $derived(item as QueueEntry);
	let held = $derived(view === "queue" && queue.status === "held");
	let history = $derived(item as HistoryEntry);

	let speedEta = $derived.by(() => {
		if (queue.status === "stalled") return stalledLabel(queue);
		const parts = [
			formatSpeed(queue.download_speed),
			formatEta(queue.eta),
		].filter(Boolean);
		return parts.join(" · ");
	});

	// Shared with the touch row, which puts the same heading over the release line.
	let heading = $derived(entryHeading(item));
	let href = $derived(entryHref(item));
</script>

<tr
	class={twMerge(
		"group cursor-pointer border-b border-border text-sm transition hover:bg-surface",
		expanded && "bg-bg-card",
		checked && "bg-accent-soft",
	)}
	aria-expanded={expanded}
	onclick={() => onToggle(item.id)}
>
	{#if checked !== undefined}
		<td class={twMerge("pl-4 pr-1", tight, pad)}>
			<SelectBox
				{checked}
				onChange={(v) => onCheck?.(item.id, v)}
				label={checked
					? i18n.a11y_deselect_item({ title: heading })
					: i18n.a11y_select_item({ title: heading })}
			/>
		</td>
	{/if}
	<td class={twMerge(checked === undefined ? "pl-4 pr-2" : "px-2", tight, pad)}>
		<StatusPill
			status={pillStatus(item.status)}
			size="sm"
			live={isActive}
		/>
	</td>

	<td class={twMerge("w-full max-w-0 px-2", pad)}>
		<div class="truncate font-medium text-fg">
			{#if href}
				<!-- The row toggles its detail; the title alone leaves for the page. -->
				<a
					{href}
					onclick={(e) => e.stopPropagation()}
					class="hover:text-accent hover:underline focus-visible:underline"
				>
					{heading}
				</a>
			{:else}
				{heading}
			{/if}
		</div>
		<div class="truncate font-mono text-[11px] text-fg-subtle">
			{entryRelease(item)}
		</div>
		{#if view === "history" && history.blocked_at}
			<div class="mt-0.5 flex items-center gap-1 text-[11px] text-status-wanted">
				<Ban size={11} aria-hidden="true" />
				{i18n.blocked_mark()}
			</div>
		{/if}
	</td>

	{#if view === "queue"}
		<td class={twMerge("px-2", tight, pad)}>
			{#if held}
				<span
					class="whitespace-nowrap font-mono text-xs"
					style:color="var(--status-held)"
				>
					{holdSummary(queue)}
				</span>
			{:else}
			<div class="flex items-center gap-2">
				<div class="w-24 sm:w-28">
					<ProgressBar
						value={queue.status === "importing" ? 1 : queue.progress}
						status={queue.status === "importing"
							? "grabbing"
							: "downloading"}
						height={4}
						shimmer={isActive}
					/>
				</div>
				<span class="tabular-nums text-xs text-fg-muted">
					{Math.round((queue.progress ?? 0) * 100)}%
				</span>
			</div>
			{#if speedEta}
				<div class={twMerge("mt-1 tabular-nums text-[11px] text-fg-subtle @3xl:hidden", queue.status === "stalled" && "text-status-stalled")}>
					{speedEta}
				</div>
			{/if}
			{/if}
		</td>
		<td class={twMerge("hidden px-2 tabular-nums text-xs text-fg-muted @3xl:table-cell", tight, pad, queue.status === "stalled" && "text-status-stalled")}>
			{held ? "—" : speedEta || "—"}
		</td>
		<td class={twMerge("hidden px-2 text-xs text-fg-subtle @3xl:table-cell", tight, pad)}>
			{queue.uploaded ? i18n.activity_upload() : queue.download_client || "—"}
		</td>
		<td
			class={twMerge("hidden whitespace-nowrap px-2 text-xs text-fg-subtle @4xl:table-cell", tight, pad)}
			title={formatDateTime(queue.created_at)}
		>
			{formatRelative(queue.created_at)}
		</td>
	{:else}
		<td class={twMerge("hidden px-2 text-xs text-fg-subtle @3xl:table-cell", tight, pad)}>
			{history.uploaded ? i18n.activity_upload() : history.indexer || "—"}
		</td>
		<td class={twMerge("px-2 tabular-nums text-xs text-fg-muted", tight, pad)}>
			{formatBytes(history.size)}
		</td>
		<td
			class={twMerge("px-2 text-xs text-fg-subtle", tight, pad)}
			title={formatDateTime(history.updated_at)}
		>
			{formatRelative(history.updated_at)}
		</td>
	{/if}

	<td class={twMerge("pr-4 pl-2 text-right", tight, pad)}>
		{#if held && onResolve}
			<button
				type="button"
				onclick={(e) => {
					e.stopPropagation();
					onResolve(queue);
				}}
				class="resolve inline-flex h-7 items-center rounded-md px-2.5 text-xs font-semibold transition"
				style:--c="var(--status-held)"
			>
				{i18n.action_resolve()}
			</button>
		{:else}
		<Button
			variant="ghost"
			size="icon"
			type="button"
			aria-label={expanded ? i18n.action_collapse_details() : i18n.common_expand_details()}
			aria-expanded={expanded}
			onclick={(e) => {
				e.stopPropagation();
				onToggle(item.id);
			}}
		
		>
			<ChevronRight
				size={15}
				class={twMerge(
					"transition-transform motion-safe:duration-200",
					expanded && "rotate-90",
				)}
				aria-hidden="true"
			/>
		</Button>
		{/if}
	</td>
</tr>

<style>
	.resolve {
		background-color: var(--c);
		color: var(--bg-deep);
	}
	.resolve:hover {
		filter: brightness(1.08);
	}
</style>
