<script lang="ts">
	import { fromAction } from "svelte/attachments";
	import Button from "@components/shared/Button.svelte";
	import MonitorToggle from "@components/shared/MonitorToggle.svelte";
	import DownloadLink, { downloadsEpisode } from "@components/shared/DownloadLink.svelte";
	import LabelPill from "@components/shared/LabelPill.svelte";
	import { auth } from "@lib/auth.svelte";
	import { Info, Search, Trash2 } from "@lucide/svelte";
	import { twMerge } from "tailwind-merge";
	import { dragScroll } from "@lib/drag-scroll";
	import { episodeStatus, episodeTitle } from "@lib/status";
	import EpisodeDetailModal, {
		STATUS_META,
	} from "./EpisodeDetailModal.svelte";
	import { formatDateShort, formatRelative } from "@lib/dates";
	import { formatBytes } from "@lib/format";
	import type { Episode, SeriesType } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";

	let {
		seriesId,
		episodes,
		seasonNumber,
		seriesType,
		seasonMonitored,
		onMonitorEpisode,
		pendingEpisode = null,
		onManualSearch,
		onDeleteFile,
		showMonitored = true,
	}: {
		seriesId: number;
		episodes: Episode[];
		seasonNumber: number;
		seriesType: SeriesType;
		seasonMonitored: boolean;
		onMonitorEpisode: (ep: Episode) => void;
		// The episode id whose monitor write is in flight.
		pendingEpisode?: number | null;
		onManualSearch: (ep: Episode) => void;
		onDeleteFile: (ep: Episode) => void;
		showMonitored?: boolean;
	} = $props();

	function pad(n: number): string {
		return String(n).padStart(2, "0");
	}
	function epCode(ep: Episode): string {
		if (seriesType === "daily") return `#${ep.number}`;
		return `S${pad(seasonNumber)}E${pad(ep.number)}`;
	}

	let detail = $state<Episode | null>(null);
</script>

{#snippet status(ep: Episode)}
	{const meta = $derived(STATUS_META[episodeStatus(ep, showMonitored)])}
	<DownloadLink status={ep.status} match={(q) => downloadsEpisode(q, seriesId, seasonNumber, ep.number)}>
		<LabelPill token={meta.token} label={meta.label} variant="translucent" live={meta.live} />
	</DownloadLink>
	{#if ep.missing_from_disk}
		<span class="mt-1 block">
			<LabelPill token="wanted" label={i18n.file_missing_from_disk()} variant="translucent" />
		</span>
	{/if}
{/snippet}

<!-- What shows follows the width of this pane, not of the screen: the seasons
     beside it leave 390px of a 768px screen and 674px of a 1280px one. Each
     width below is what the columns take with three actions, the longest status
     and a readable title: the size and the absolute number come in at 800px, the
     air date at 640px, and under 480px the status sits below the title, as on a
     phone. The detail modal has all of them. overflow-x-auto and dragScroll only
     keep the actions reachable should a row still be wider, since below lg the
     app hides every scrollbar. -->
<div
	{@attach fromAction(dragScroll)}
	class="@container overflow-x-auto overflow-y-hidden rounded-lg border border-border bg-bg-elevated/70 backdrop-blur-md"
>
	<table class="w-full text-sm">
		<thead
			class="bg-bg-elevated/95 text-[10px] uppercase tracking-[0.12em] text-fg-subtle"
		>
			<tr class="border-b border-border">
				<th scope="col" class="w-10 px-2 py-2.5 @max-[480px]:px-1" aria-hidden="true"></th>
				<th scope="col" class="w-28 px-3 py-2.5 text-left font-medium @max-[480px]:px-2">#</th>
				<th scope="col" class="px-3 py-2.5 text-left font-medium @max-[480px]:px-2">{i18n.common_title()}</th>
				<th
					scope="col"
					class="hidden w-36 px-3 py-2.5 text-left font-medium @min-[640px]:table-cell"
				>
					{i18n.series_air_date()}
				</th>
				<th
					scope="col"
					class="hidden w-28 px-3 py-2.5 text-left font-medium @min-[480px]:table-cell"
				>
					{i18n.common_status()}
				</th>
				<th
					scope="col"
					class="hidden w-20 px-3 py-2.5 text-right font-medium @min-[800px]:table-cell"
				>
					{i18n.common_size()}
				</th>
				<th scope="col" class="w-20 px-2 py-2.5 text-right font-medium @max-[480px]:px-1">
					{i18n.common_actions()}
				</th>
			</tr>
		</thead>
		<tbody>
			{#each episodes as ep (ep.id)}
				{const monitorDisabled = $derived(ep.status === "unaired" && !seasonMonitored)}
				<tr
					class={twMerge(
						"group border-b border-border last:border-b-0 transition hover:bg-surface",
						ep.status === "unaired" && "opacity-70",
					)}
				>
					<td class="px-2 py-2.5 @max-[480px]:px-1">
						<MonitorToggle
							monitored={ep.monitored}
							onToggle={() => onMonitorEpisode(ep)}
							pending={pendingEpisode === ep.id}
							disabled={monitorDisabled || !auth.canAddDirectly}
							variant="ghost"
							size="xs"
							startLabel={i18n.action_monitor_episode()}
							stopLabel={i18n.action_stop_monitoring_episode()}
						/>
					</td>
					<td class="whitespace-nowrap px-3 py-2.5 font-mono text-xs tabular text-fg-muted @max-[480px]:px-2">
						{epCode(ep)}
						{#if ep.absolute_number && seriesType !== "anime"}
							<span class="hidden text-fg-subtle @min-[800px]:inline">· #{ep.absolute_number}</span>
						{/if}
					</td>
					<!-- max-w-0 + w-full, not min-w-0: the table lays out auto, where a
					     cell sizes to its content and min-width is ignored, so a long
					     title widened the column and scrolled the whole table sideways.
					     Zero max-width leaves the cell taking only what the fixed
					     columns don't, which is what lets truncate engage. -->
					<td class="w-full max-w-0 px-3 py-2.5 @max-[480px]:px-2">
						<button
							type="button"
							onclick={() => (detail = ep)}
							title={ep.title || i18n.series_episode_details()}
							class="block max-w-full truncate rounded-sm text-left text-fg transition hover:text-accent-text focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring"
						>
							{episodeTitle(ep)}
						</button>
						<div class="mt-1 @min-[480px]:hidden">{@render status(ep)}</div>
					</td>
					<td
						class="hidden whitespace-nowrap px-3 py-2.5 font-mono text-xs text-fg-muted @min-[640px]:table-cell"
					>
						{#if ep.air_date}
							{formatDateShort(ep.air_date)}
							<span class="block text-fg-subtle">{formatRelative(ep.air_date)}</span>
						{:else}
							—
						{/if}
					</td>
					<td class="hidden px-3 py-2.5 @min-[480px]:table-cell">
						{@render status(ep)}
					</td>
					<td
						class="hidden whitespace-nowrap px-3 py-2.5 text-right font-mono text-xs tabular text-fg-muted @min-[800px]:table-cell"
					>
						{formatBytes(ep.size)}
					</td>
					<td class="px-2 py-2.5 @max-[480px]:px-1">
						<div class="flex items-center justify-end gap-0.5">
							<Button
								variant="ghost"
								size="icon"
								type="button"
								onclick={() => (detail = ep)}
								aria-label={i18n.series_details_for({ code: epCode(ep) })}
								title={i18n.common_details()}
							
							>
								<Info size={14} aria-hidden="true" />
							</Button>
							{#if ep.status !== "unaired" && auth.canAddDirectly}
								<Button
									variant="ghost"
									size="icon"
									type="button"
									onclick={() => onManualSearch(ep)}
									aria-label={i18n.series_manual_search_for({ code: epCode(ep) })}
									title={i18n.action_manual_search_ellipsis()}
								
								>
									<Search size={14} aria-hidden="true" />
								</Button>
							{/if}
							{#if (ep.size ?? 0) > 0 && auth.canAddDirectly}
								<Button
									variant="ghost"
									size="icon"
									class="hover:bg-status-failed/10 hover:text-status-failed"
									type="button"
									onclick={() => onDeleteFile(ep)}
									aria-label={i18n.series_delete_file_for({ code: epCode(ep) })}
									title={i18n.action_delete_file()}
								
								>
									<Trash2 size={14} aria-hidden="true" />
								</Button>
							{/if}
						</div>
					</td>
				</tr>
			{/each}
		</tbody>
	</table>
</div>

<EpisodeDetailModal
	{seriesId}
	episode={detail}
	code={detail ? epCode(detail) : ""}
	onClose={() => (detail = null)}
	{onManualSearch}
	{onDeleteFile}
	{showMonitored}
/>
