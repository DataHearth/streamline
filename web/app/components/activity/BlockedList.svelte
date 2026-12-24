<script lang="ts">
	import { Ban, ChevronRight, ExternalLink, RotateCcw } from "@lucide/svelte";
	import BottomSheet from "@components/shared/BottomSheet.svelte";
	import Button from "@components/shared/Button.svelte";
	import SkeletonList from "@components/shared/SkeletonList.svelte";
	import { blockedReason, entryHeading, entryHref } from "@lib/activity-touch";
	import { errorText } from "@lib/api";
	import { formatDateTime, formatRelative } from "@lib/dates";
	import { formatBytes } from "@lib/format";
	import type { HistoryEntry } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// The releases the automatic searches skip, each its history record. A table
	// from md; below it a row opens its details in a sheet, as the other views do.
	let {
		items,
		loading,
		error,
		busyId = null,
		onUnblock,
	}: {
		items: HistoryEntry[];
		loading: boolean;
		error: Error | null;
		busyId?: number | null;
		// Absent for someone who may not act on it.
		onUnblock?: (id: number) => void;
	} = $props();

	// By id: allowing a release drops its row from the list, and its sheet with it.
	let openId = $state<number | null>(null);
	let open = $derived(items.find((i) => i.id === openId) ?? null);
	let details = $derived<[string, string][]>(
		open
			? [
					[i18n.common_release(), open.title],
					[i18n.blocked_reason(), blockedReason(open)],
					[i18n.common_indexer(), open.indexer || "—"],
					[i18n.common_size(), formatBytes(open.size)],
					[i18n.blocked_when(), formatDateTime(open.blocked_at)],
				]
			: [],
	);

	const th = "border-b border-border bg-bg-elevated px-2 py-2.5 font-medium first:pl-4 last:pr-4";
	const fit = "w-px whitespace-nowrap";
</script>

{#snippet disc()}
	<span
		class="grid h-10 w-10 shrink-0 place-items-center rounded-full border-2 border-status-wanted/60 text-status-wanted"
		aria-hidden="true"
	>
		<Ban size={15} />
	</span>
{/snippet}

{#if loading}
	<div class="mt-3"><SkeletonList variant="divided" count={4} /></div>
{:else if error}
	<div class="mt-3 rounded-lg border border-border bg-bg-elevated px-5 py-10 text-center">
		<p class="text-sm font-semibold text-status-failed">{i18n.blocked_load_failed()}</p>
		<p class="mt-1 text-xs text-fg-subtle">{errorText(error)}</p>
	</div>
{:else if items.length === 0}
	<div
		class="mt-3 flex flex-col items-center gap-1.5 rounded-lg border border-border bg-bg-elevated px-5 py-12 text-center"
	>
		<Ban size={28} class="text-fg-faint" aria-hidden="true" />
		<p class="text-sm font-medium text-fg">{i18n.blocked_empty()}</p>
		<p class="text-xs text-fg-muted">{i18n.blocked_empty_help()}</p>
	</div>
{:else}
	<div
		class="@container mt-3 hidden overflow-auto rounded-lg border border-border bg-bg-elevated md:block md:min-h-[14rem]"
	>
		<table class="w-full border-collapse text-left">
			<thead class="sticky top-0 z-10 text-[10px] uppercase tracking-[0.12em] text-fg-subtle">
				<tr>
					<th scope="col" class="{th} w-full max-w-0">{i18n.common_title()}</th>
					<th scope="col" class="{th} {fit}">{i18n.blocked_reason()}</th>
					<th scope="col" class="{th} {fit} hidden @4xl:table-cell">{i18n.common_indexer()}</th>
					<th scope="col" class="{th} {fit}">{i18n.blocked_when()}</th>
					{#if onUnblock}
						<th scope="col" class="{th} {fit}">
							<span class="sr-only">{i18n.common_action()}</span>
						</th>
					{/if}
				</tr>
			</thead>
			<tbody>
				{#each items as b (b.id)}
					<tr class="border-b border-border text-sm transition last:border-b-0 hover:bg-surface">
						<td class="w-full max-w-0 py-3 pl-4 pr-2">
							<a
								href={entryHref(b)}
								class="block truncate font-medium text-fg hover:text-accent hover:underline focus-visible:underline"
							>
								{entryHeading(b)}
							</a>
							<div class="truncate font-mono text-[11px] text-fg-subtle" title={b.title}>
								{b.title}
							</div>
						</td>
						<td class="px-2 py-3 text-xs text-fg-muted {fit}">{blockedReason(b)}</td>
						<td class="hidden px-2 py-3 text-xs text-fg-subtle @4xl:table-cell {fit}">
							{b.indexer || "—"}
						</td>
						<td
							class="px-2 py-3 text-xs text-fg-subtle {fit}"
							title={formatDateTime(b.blocked_at)}
						>
							{formatRelative(b.blocked_at)}
						</td>
						{#if onUnblock}
							<td class="py-3 pl-2 pr-4 text-right {fit}">
								<Button
									variant="secondary"
									size="sm"
									type="button"
									disabled={busyId === b.id}
									onclick={() => onUnblock(b.id)}
								>
									{i18n.action_allow_release()}
								</Button>
							</td>
						{/if}
					</tr>
				{/each}
			</tbody>
		</table>
	</div>

	<div class="mt-3 overflow-hidden rounded-xl border border-border bg-bg-elevated md:hidden">
		{#each items as b (b.id)}
			<button
				type="button"
				onclick={() => (openId = b.id)}
				class="flex w-full items-center gap-3 border-b border-border px-3 py-2.5 text-left transition last:border-b-0 active:bg-surface focus:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-ring"
			>
				{@render disc()}
				<span class="min-w-0 flex-1">
					<span class="block truncate text-sm font-semibold tracking-[-0.01em] text-fg">
						{entryHeading(b)}
					</span>
					<span class="block truncate font-mono text-[11px] text-fg-subtle">{b.title}</span>
					<span class="block truncate font-mono text-[11px] text-fg-muted">
						{formatRelative(b.blocked_at)} · {blockedReason(b)}
					</span>
				</span>
				<ChevronRight size={15} class="shrink-0 text-fg-faint" aria-hidden="true" />
			</button>
		{/each}
	</div>
{/if}

{#if open}
	<BottomSheet
		label={i18n.blocked_detail()}
		onClose={() => (openId = null)}
		hideFrom="md"
		headerClass="items-start pb-3 pt-5"
		bodyClass="pb-3"
	>
		{#snippet header()}
			<div class="flex min-w-0 items-center gap-3">
				{@render disc()}
				<div class="min-w-0">
					<h2 class="truncate text-[16.5px] font-semibold tracking-tight text-fg">
						{entryHeading(open)}
					</h2>
					<p class="truncate font-mono text-[11px] text-fg-subtle">{open.title}</p>
				</div>
			</div>
		{/snippet}
		<dl class="grid grid-cols-[max-content_1fr] gap-x-3.5 gap-y-1.5">
			{#each details as [label, value] (label)}
				<dt class="pt-px text-[9.5px] font-medium uppercase tracking-[0.1em] text-fg-subtle">
					{label}
				</dt>
				<dd class="min-w-0 break-words font-mono text-[11.5px] text-fg-muted">{value}</dd>
			{/each}
		</dl>
		<a
			href={entryHref(open)}
			class="mt-3.5 inline-flex h-11 w-full items-center justify-center gap-2 rounded-xl border border-border bg-surface text-[14px] font-semibold text-fg transition active:bg-surface-2"
		>
			<ExternalLink size={16} aria-hidden="true" />
			{i18n.activity_open_item()}
		</a>
		{#snippet footer()}
			{#if onUnblock}
				<button
					type="button"
					disabled={busyId === open.id}
					onclick={() => onUnblock(open.id)}
					class="inline-flex h-11 flex-1 items-center justify-center gap-2 rounded-xl bg-accent/15 text-[14px] font-semibold text-accent transition active:bg-accent/25 disabled:opacity-50"
				>
					<RotateCcw size={16} aria-hidden="true" />
					{i18n.action_allow_release()}
				</button>
			{:else}
				<p class="w-full text-center text-xs text-fg-subtle">
					{i18n.activity_readonly_downloads()}
				</p>
			{/if}
		{/snippet}
	</BottomSheet>
{/if}
