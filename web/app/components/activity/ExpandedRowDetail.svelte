<script lang="ts">
	import { slide } from "svelte/transition";
	import {
		Pause,
		Play,
		Ban,
		Trash2,
		RotateCcw,
		RotateCw,
		Replace,
		LoaderCircle,
		ArrowUpRight,
		ExternalLink,
	} from "@lucide/svelte";
	import DownloadConfirmDialog, {
		type DownloadConfirm,
	} from "./DownloadConfirmDialog.svelte";
	import { twMerge } from "tailwind-merge";
	import { formatBytes } from "@lib/format";
	import { formatDateTime } from "@lib/dates";
	import { blockedReason, canBlockRelease, canReplace, entryHref, failureText, formatIdle, nextStep } from "@lib/activity-touch";
	import type { QueueEntry, HistoryEntry } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";

	let {
		item,
		view,
		colspan,
		busy = false,
		canControl = false,
		torrentHref = null,
		onCancel,
		onPause,
		onResume,
		onRemove,
		onRetry,
		onBlock,
		onReplace,
		onUnblock,
	}: {
		item: QueueEntry | HistoryEntry;
		view: "queue" | "history";
		colspan: number;
		busy?: boolean;
		canControl?: boolean;
		// The torrents page entry for this record's torrent; null hides the link.
		torrentHref?: string | null;
		onCancel: (id: number, blocklist: boolean) => void;
		onPause: (id: number) => void;
		onResume: (id: number) => void;
		onRemove: (id: number) => void;
		onRetry: (id: number) => void;
		onBlock: (id: number) => void;
		onReplace: (id: number) => void;
		onUnblock: (id: number) => void;
	} = $props();

	let confirm = $state<DownloadConfirm | null>(null);

	let canRetry = $derived(view === "history" && (item as HistoryEntry).retryable);

	let isPaused = $derived(view === "queue" && item.status === "paused");
	// A held record is off the network — pause and cancel reach the download
	// client for a torrent that is already done, and the backend refuses them.
	// Resolve is the only move, and the row itself carries that button.
	let isHeld = $derived(view === "queue" && item.status === "held");
	// The record's own verbs. The torrent link is not one of them: it shows on
	// a held record too, whose torrent is still there to inspect.
	let controls = $derived(canControl && !isHeld);
	let itemHref = $derived(entryHref(item));
	let blocked = $derived(view === "history" && !!(item as HistoryEntry).blocked_at);
	let canBlock = $derived(canBlockRelease(view, item));
	let queue = $derived(item as QueueEntry);

	// Applied: the file selection kept a subset of the torrent, so the
	// meaningful total is what got kept, not the whole release.
	let selectionApplied = $derived(
		view === "queue" && queue.selection_state === "applied",
	);
	let selectionUnsupported = $derived(
		view === "queue" && queue.selection_state === "unsupported",
	);

	type KV = { label: string; value: string };
	let rows = $derived.by<KV[]>(() => {
		let sizeValue = formatBytes(item.size);
		if (selectionApplied) {
			sizeValue = i18n.queue_selected_of({
				selected: formatBytes(queue.selected_bytes ?? 0),
				total: formatBytes(item.size),
			});
		} else if (selectionUnsupported) {
			sizeValue = `${sizeValue} — ${i18n.queue_selection_unsupported()}`;
		}
		// An upload has no release name, indexer or client — its row already says
		// it is one — so it lists only what it carries.
		const out: KV[] = item.uploaded
			? []
			: [
					{ label: i18n.common_release(), value: item.title },
					{ label: i18n.common_indexer(), value: item.indexer || "—" },
					{ label: i18n.common_client(), value: item.download_client || "—" },
				];
		out.push(
			{ label: i18n.common_size(), value: sizeValue },
			{ label: i18n.common_created(), value: formatDateTime(item.created_at) },
		);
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
			const h = item as HistoryEntry;
			out.push({
				label: i18n.activity_imported(),
				value: h.imported_at ? formatDateTime(h.imported_at) : "—",
			});
			if (h.replaced_by)
				out.push({ label: i18n.activity_replaced_by(), value: h.replaced_by });
			if (h.blocked_at)
				out.push({
					label: i18n.blocked_when(),
					// A stalled one says why under Error.
					value: h.blocked_reason === "stalled"
						? formatDateTime(h.blocked_at)
						: `${formatDateTime(h.blocked_at)} · ${blockedReason(h)}`,
				});
		}
		return out;
	});

	const btn =
		"inline-flex items-center gap-1.5 rounded-md px-3 py-1.5 text-xs font-semibold transition disabled:opacity-50";
</script>

<tr class="bg-bg-card">
	<td {colspan} class="border-t border-border p-0">
		<!-- slide on the inner div: Svelte's slide can't animate a <tr>'s height -->
		<div
			transition:slide={{ duration: 180 }}
			class="grid gap-4 p-4 lg:grid-cols-[1fr_auto]"
		>
			<dl
				class="grid grid-cols-[max-content_1fr] gap-x-6 gap-y-1.5 text-xs"
			>
				{#each rows as kv (kv.label)}
					<dt
						class="font-medium uppercase tracking-[0.1em] text-fg-subtle"
					>
						{kv.label}
					</dt>
					<dd class="min-w-0 break-words font-mono text-fg-muted">
						{kv.value}
					</dd>
				{/each}
				{#if item.failure_reason}
					<dt
						class="font-medium uppercase tracking-[0.1em] text-status-failed"
					>
						{i18n.common_error()}
					</dt>
					<dd class="min-w-0 break-words font-mono text-status-failed">
						{failureText(item)}
					</dd>
				{/if}
			</dl>

			{#if itemHref || torrentHref || controls}
			<div class="flex flex-wrap items-start gap-2">
				{#if itemHref}
					<a
						href={itemHref}
						class={twMerge(btn, "bg-bg-subtle text-fg hover:bg-surface")}
					>
						<ExternalLink size={13} aria-hidden="true" />
						{i18n.activity_open_item()}
					</a>
				{/if}
				{#if torrentHref}
					<a
						href={torrentHref}
						class={twMerge(btn, "bg-bg-subtle text-fg hover:bg-surface")}
					>
						<ArrowUpRight size={13} aria-hidden="true" />
						{i18n.activity_open_torrent()}
					</a>
				{/if}
				{#if controls && canReplace(view, item)}
					<button
						type="button"
						disabled={busy}
						onclick={() => (confirm = "replace")}
						class={twMerge(btn, "bg-accent/15 text-accent hover:bg-accent/25")}
					>
						{#if busy}
							<LoaderCircle
								size={13}
								class="motion-safe:animate-spin"
								aria-hidden="true"
							/>
						{:else}
							<Replace size={13} aria-hidden="true" />
						{/if}
						{i18n.action_replace()}
					</button>
				{/if}
				{#if controls && view === "queue"}
					{#if isPaused}
						<button
							type="button"
							disabled={busy}
							onclick={() => onResume(item.id)}
							class={twMerge(btn, "bg-bg-subtle text-fg hover:bg-surface")}
						>
							{#if busy}
								<LoaderCircle
									size={13}
									class="motion-safe:animate-spin"
									aria-hidden="true"
								/>
							{:else}
								<Play size={13} aria-hidden="true" />
							{/if}
							{i18n.common_resume()}
						</button>
					{:else}
						<button
							type="button"
							disabled={busy}
							onclick={() => onPause(item.id)}
							class={twMerge(btn, "bg-bg-subtle text-fg hover:bg-surface")}
						>
							{#if busy}
								<LoaderCircle
									size={13}
									class="motion-safe:animate-spin"
									aria-hidden="true"
								/>
							{:else}
								<Pause size={13} aria-hidden="true" />
							{/if}
							{i18n.common_pause()}
						</button>
					{/if}
					<button
						type="button"
						disabled={busy}
						onclick={() => (confirm = "cancel")}
						class={twMerge(
							btn,
							"bg-status-failed/15 text-status-failed hover:bg-status-failed/25",
						)}
					>
						<Ban size={13} aria-hidden="true" />
						{i18n.common_cancel()}
					</button>
				{:else if controls}
					{#if canRetry}
						<button
							type="button"
							disabled={busy}
							onclick={() => (confirm = "retry")}
							class={twMerge(
								btn,
								"bg-accent/15 text-accent hover:bg-accent/25",
							)}
						>
							<RotateCw size={13} aria-hidden="true" />
							{i18n.activity_retry_import()}
						</button>
					{/if}
					{#if blocked}
						<button
							type="button"
							disabled={busy}
							onclick={() => onUnblock(item.id)}
							class={twMerge(btn, "bg-bg-subtle text-fg hover:bg-surface")}
						>
							<RotateCcw size={13} aria-hidden="true" />
							{i18n.action_allow_release()}
						</button>
					{:else if canBlock}
						<button
							type="button"
							disabled={busy}
							onclick={() => (confirm = "block")}
							class={twMerge(btn, "bg-bg-subtle text-fg hover:bg-surface")}
						>
							<Ban size={13} aria-hidden="true" />
							{i18n.action_block_release()}
						</button>
					{/if}
					<button
						type="button"
						disabled={busy}
						onclick={() => (confirm = "remove")}
						class={twMerge(
							btn,
							"bg-status-failed/15 text-status-failed hover:bg-status-failed/25",
						)}
					>
						<Trash2 size={13} aria-hidden="true" />
						{i18n.common_remove()}
					</button>
				{/if}
			</div>
			{/if}
		</div>
	</td>
</tr>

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
	}}
/>
