<script lang="ts">
	import BottomSheet from "@components/shared/BottomSheet.svelte";
	import { ArrowUpRight, Ban, ExternalLink, LoaderCircle, Pause, Play, Replace, RotateCcw, RotateCw, Trash2 } from "@lucide/svelte";
	import DownloadConfirmDialog, {
		type DownloadConfirm,
	} from "./DownloadConfirmDialog.svelte";
	import ProgressRing from "./ProgressRing.svelte";
	import StatusPill from "@components/shared/StatusPill.svelte";
	import { twMerge } from "tailwind-merge";
	import { blockedReason, canBlockRelease, canReplace, entryHeading, entryHref, entryRelease, failureText, formatIdle, historyMeta, nextStep, queueMeta } from "@lib/activity-touch";
	import { formatBytes, pillStatus } from "@lib/format";
	import { formatDateTime } from "@lib/dates";
	import type { HistoryEntry, QueueEntry } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// Where a queue or history row opens below md, and the labelled home of
	// pause, resume, cancel, retry and remove on touch. The row's swipes are
	// shortcuts to the same verbs and ask the same questions (no per-row kebab).
	let {
		item,
		view,
		busy = false,
		canControl = false,
		torrentHref = null,
		onClose,
		onCancel,
		onPause,
		onResume,
		onRemove,
		onRetry,
		onBlock,
		onReplace,
		onUnblock,
	}: {
		item: QueueEntry | HistoryEntry | null;
		view: "queue" | "history";
		busy?: boolean;
		canControl?: boolean;
		// The torrents page entry for this record's torrent; null hides the link.
		torrentHref?: string | null;
		onClose: () => void;
		onCancel: (id: number, blocklist: boolean) => void;
		onPause: (id: number) => void;
		onResume: (id: number) => void;
		onRemove: (id: number) => void;
		onRetry: (id: number) => void;
		onBlock: (id: number) => void;
		onReplace: (id: number) => void;
		onUnblock: (id: number) => void;
	} = $props();

	// Mounted with the page; open while it has an item. A watcher armed while closed
	// would take the phone's Back from the page.
	let confirm = $state<DownloadConfirm | null>(null);


	let queue = $derived(item as QueueEntry | null);
	let history = $derived(item as HistoryEntry | null);
	let isPaused = $derived(view === "queue" && item?.status === "paused");
	// A held record is off the network — pause and cancel reach the download
	// client for a torrent that is already done, and the backend refuses them.
	// Resolve is the only move, and it lives on the row this sheet opened from.
	let isHeld = $derived(view === "queue" && item?.status === "held");
	let canRetry = $derived(view === "history" && !!history?.retryable);
	let progress = $derived(
		view === "history" ? 1 : queue?.status === "importing" ? 1 : (queue?.progress ?? 0),
	);
	// Applied: the file selection kept a subset of the torrent, so the size
	// tile's meaningful total is what got kept, not the whole release.
	let selectionApplied = $derived(
		view === "queue" && queue?.selection_state === "applied",
	);
	let selectionUnsupported = $derived(
		view === "queue" && queue?.selection_state === "unsupported",
	);
	let sizeValue = $derived.by(() => {
		if (!item) return "—";
		const size = formatBytes(item.size);
		if (selectionApplied) {
			return i18n.queue_selected_of({
				selected: formatBytes(queue?.selected_bytes ?? 0),
				total: size,
			});
		}
		return size;
	});
	let meta = $derived(
		item
			? view === "queue"
				? queueMeta(item as QueueEntry)
				: historyMeta(item as HistoryEntry)
			: null,
	);

	const blockClass =
		"inline-flex h-11 flex-1 items-center justify-center gap-2 rounded-xl border border-border bg-surface text-[14px] font-semibold text-fg transition active:bg-surface-2 disabled:opacity-50";

	type KV = { label: string; value: string; tone?: string };
	let rows = $derived.by<KV[]>(() => {
		if (!item) return [];
		// An upload has no release name or indexer; the client tile goes too.
		const out: KV[] = item.uploaded
			? []
			: [
					{ label: i18n.common_release(), value: item.title },
					{ label: i18n.common_indexer(), value: item.indexer || "—" },
				];
		out.push({ label: i18n.common_created(), value: formatDateTime(item.created_at) });
		if (view === "queue" && item.status === "stalled" && ((item as QueueEntry).idle_seconds ?? 0) >= 60)
			out.push({
				label: i18n.queue_no_data_for(),
				value: formatIdle((item as QueueEntry).idle_seconds ?? 0),
			});
		if (view === "queue" && item.status === "stalled") {
			const step = nextStep(item as QueueEntry);
			if (step) out.push({ label: i18n.queue_next_step(), value: step });
		}
		if (view === "history") {
			out.push({
				label: i18n.activity_imported(),
				value: history?.imported_at ? formatDateTime(history.imported_at) : "—",
			});
			if (history?.replaced_by)
				out.push({ label: i18n.activity_replaced_by(), value: history.replaced_by });
			if (history?.blocked_at)
				out.push({
					label: i18n.blocked_when(),
					// A stalled one says why under Error.
					value: history.blocked_reason === "stalled"
						? formatDateTime(history.blocked_at)
						: `${formatDateTime(history.blocked_at)} · ${blockedReason(history)}`,
				});
		}
		if (item.failure_reason) {
			out.push({
				label: i18n.common_error(),
				value: failureText(item),
				tone: "var(--status-failed)",
			});
		}
		return out;
	});
</script>

{#snippet blockButton(entry: QueueEntry | HistoryEntry)}
	{#if canControl && history?.blocked_at}
		<button
			type="button"
			disabled={busy}
			onclick={() => onUnblock(entry.id)}
			class={blockClass}
		>
			<RotateCcw size={16} aria-hidden="true" />
			{i18n.action_allow_release()}
		</button>
	{:else if canControl && canBlockRelease(view, entry)}
		<button
			type="button"
			disabled={busy}
			onclick={() => (confirm = "block")}
			class={blockClass}
		>
			<Ban size={16} aria-hidden="true" />
			{i18n.action_block_release()}
		</button>
	{/if}
{/snippet}

{#if item}
	<BottomSheet
		label={i18n.activity_download_detail()}
		{onClose}
		hideFrom="md"
		headerClass="items-start pb-3 pt-5"
		bodyClass="pb-3"
	>
		{#snippet header()}
			<div class="flex min-w-0 items-center gap-3">
				<ProgressRing status={pillStatus(item.status)} {progress} />
				<div class="min-w-0">
					<h2 class="truncate text-[16.5px] font-semibold tracking-tight text-fg">
						{entryHeading(item)}
					</h2>
					<p class="truncate font-mono text-[11px] text-fg-subtle">{entryRelease(item)}</p>
				</div>
			</div>
		{/snippet}
		<div class="flex items-center justify-between gap-3">
			<StatusPill status={pillStatus(item.status)} live={item.status === "downloading"} />
			<span
				class="truncate font-mono text-[11.5px]"
				style:color={meta?.color ?? "var(--fg-muted)"}
			>
				{meta?.text}
			</span>
		</div>

		<div
			class={twMerge(
				"mt-3.5 grid gap-px overflow-hidden rounded-lg border border-border bg-border",
				item.uploaded ? "grid-cols-1" : "grid-cols-2",
			)}
		>
			<div class="bg-bg-elevated px-3 py-2.5">
				<div class="font-mono text-[13.5px] font-semibold tabular-nums text-fg">
					{sizeValue}
				</div>
				<div
					class="mt-px text-[9px] font-medium uppercase tracking-[0.12em] text-fg-subtle"
				>
					{i18n.common_size()}
				</div>
				{#if selectionUnsupported}
					<div class="mt-1 text-[9.5px] text-fg-subtle">
						{i18n.queue_selection_unsupported()}
					</div>
				{/if}
			</div>
			{#if !item.uploaded}
				<div class="bg-bg-elevated px-3 py-2.5">
					<div class="truncate font-mono text-[12.5px] font-semibold text-fg">
						{item.download_client || "—"}
					</div>
					<div
						class="mt-px text-[9px] font-medium uppercase tracking-[0.12em] text-fg-subtle"
					>
						{i18n.common_client()}
					</div>
				</div>
			{/if}
		</div>

		<dl class="mt-3.5 grid grid-cols-[max-content_1fr] gap-x-3.5 gap-y-1.5">
			{#each rows as kv (kv.label)}
				<dt
					class="pt-px text-[9.5px] font-medium uppercase tracking-[0.1em]"
					style:color={kv.tone ?? "var(--fg-subtle)"}
				>
					{kv.label}
				</dt>
				<dd
					class="min-w-0 break-words font-mono text-[11.5px]"
					style:color={kv.tone ?? "var(--fg-muted)"}
				>
					{kv.value}
				</dd>
			{/each}
		</dl>

		{#if canControl && canReplace(view, item)}
			<button
				type="button"
				disabled={busy}
				onclick={() => (confirm = "replace")}
				class="mt-3.5 inline-flex h-11 w-full items-center justify-center gap-2 rounded-xl bg-accent/15 text-[14px] font-semibold text-accent transition active:bg-accent/25 disabled:opacity-50"
			>
				<Replace size={16} aria-hidden="true" />
				{i18n.action_replace()}
			</button>
		{/if}
		{#if item && entryHref(item)}
			<a
				href={entryHref(item)}
				class="mt-3.5 inline-flex h-11 w-full items-center justify-center gap-2 rounded-xl border border-border bg-surface text-[14px] font-semibold text-fg transition active:bg-surface-2"
			>
				<ExternalLink size={16} aria-hidden="true" />
				{i18n.activity_open_item()}
			</a>
		{/if}
		{#if torrentHref}
			<a
				href={torrentHref}
				class="mt-3.5 inline-flex h-11 w-full items-center justify-center gap-2 rounded-xl border border-border bg-surface text-[14px] font-semibold text-fg transition active:bg-surface-2"
			>
				<ArrowUpRight size={16} aria-hidden="true" />
				{i18n.activity_open_torrent()}
			</a>
		{/if}
		<!-- Beside Retry and Remove it would be a third label on one phone line. -->
		{#if canRetry}
			<div class="mt-3.5 flex">{@render blockButton(item)}</div>
		{/if}
		{#snippet footer()}
			{#if canControl && !isHeld}
				{#if view === "queue"}
					<button
						type="button"
						disabled={busy}
						onclick={() => (isPaused ? onResume(item.id) : onPause(item.id))}
						class="inline-flex h-11 flex-1 items-center justify-center gap-2 rounded-xl border border-border bg-surface text-[14px] font-semibold text-fg transition active:bg-surface-2 disabled:opacity-50"
					>
						{#if busy}
							<LoaderCircle size={16} class="motion-safe:animate-spin" aria-hidden="true" />
						{:else if isPaused}
							<Play size={16} aria-hidden="true" />
						{:else}
							<Pause size={16} aria-hidden="true" />
						{/if}
						{isPaused ? i18n.schedule_resume() : i18n.schedule_pause()}
					</button>
					<button
						type="button"
						disabled={busy}
						onclick={() => (confirm = "cancel")}
						class="inline-flex h-11 flex-1 items-center justify-center gap-2 rounded-xl bg-status-failed/15 text-[14px] font-semibold text-status-failed transition active:bg-status-failed/25 disabled:opacity-50"
					>
						<Ban size={16} aria-hidden="true" />
						{i18n.common_cancel()}
					</button>
				{:else}
					{#if canRetry}
						<button
							type="button"
							disabled={busy}
							onclick={() => (confirm = "retry")}
							class={twMerge(
								"inline-flex h-11 flex-1 items-center justify-center gap-2 rounded-xl bg-accent/15 text-[14px] font-semibold text-accent transition active:bg-accent/25 disabled:opacity-50",
							)}
						>
							<RotateCw size={16} aria-hidden="true" />
							{i18n.activity_retry_import()}
						</button>
					{/if}
					{#if !canRetry}{@render blockButton(item)}{/if}
					<button
						type="button"
						disabled={busy}
						onclick={() => (confirm = "remove")}
						class={twMerge(
							"inline-flex h-11 flex-1 items-center justify-center gap-2 rounded-xl bg-status-failed/15 text-[14px] font-semibold text-status-failed transition active:bg-status-failed/25 disabled:opacity-50",
						)}
					>
						<Trash2 size={16} aria-hidden="true" />
						{canBlockRelease(view, item) || history?.blocked_at ? i18n.common_remove() : i18n.action_remove_from_history()}
					</button>
				{/if}
			{:else}
				<p class="w-full text-center text-xs text-fg-subtle">
					{canControl
						? i18n.activity_held_resolve_hint()
						: i18n.activity_readonly_downloads()}
				</p>
			{/if}
		{/snippet}
	</BottomSheet>

	<DownloadConfirmDialog
		kind={confirm}
		{item}
		onClose={() => (confirm = null)}
		onConfirm={(kind, id, blocklist) => {
			if (kind === "cancel") onCancel(id, blocklist);
			else if (kind === "retry") onRetry(id);
			else if (kind === "block") onBlock(id);
		else if (kind === "replace") onReplace(id);
			else onRemove(id);
			onClose();
		}}
	/>
{/if}
