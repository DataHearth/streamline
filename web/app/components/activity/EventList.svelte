<script lang="ts">
	import { Activity } from "@lucide/svelte";
	import DownloadButton from "@components/shared/DownloadButton.svelte";
	import { formatRelative, formatDateTime } from "@lib/dates";
	import {
		eventSubject,
		EVENT_MARKS,
		monitoringDetail,
		widenDetail,
	} from "@lib/activity-event";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import type { ActivityEvent } from "@lib/types";

	let { events }: { events: ActivityEvent[] } = $props();



	function release(payload: Record<string, unknown> | undefined): string {
		if (!payload) return "";
		const v = payload.release_title;
		return typeof v === "string" ? v : "";
	}

	function size(payload: Record<string, unknown> | undefined): string {
		if (!payload) return "";
		const v = payload.size;
		return typeof v === "string" ? v : "";
	}

</script>

<ul class="flex flex-col gap-0.5 p-2">
	{#each events as event (event.id)}
		{const mark = $derived(EVENT_MARKS[event.type] ?? {
			icon: Activity,
			bg: "bg-surface-2",
			fg: "text-fg-muted",
			label: event.type,
		})}
		{const subject = $derived(eventSubject(event))}
		<li class="flex items-center gap-1">
			<svelte:element
				this={subject.href ? "a" : "div"}
				href={subject.href}
				class="grid min-w-0 flex-1 grid-cols-[26px_minmax(0,1fr)_auto] items-start gap-2.5 rounded-md px-2 py-2.5 transition {subject.href
					? 'hover:bg-surface'
					: ''}"
			>
				<span
					class={`grid h-[22px] w-[22px] place-items-center rounded-sm ${mark.bg} ${mark.fg}`}
				>
					<mark.icon size={13} aria-hidden="true" />
				</span>
				<div class="min-w-0">
					<span class="block truncate text-[12.5px] font-medium text-fg">
						{subject.title}
						{#if subject.detail}
							<span
								class="ml-1 font-mono text-[10.5px] font-normal text-fg-subtle"
								>· {subject.detail}</span
							>
						{/if}
					</span>
					{#if event.type === "download_replaced"}
						<div class="mt-0.5 truncate text-[11px] text-fg-muted">{mark.label}</div>
					{/if}
					<div class="mt-0.5 truncate font-mono text-[10.5px] text-fg-subtle">
						{widenDetail(event) || release(event.payload) || monitoringDetail(event) || mark.label}
					</div>
					{#if typeof event.payload?.replaced_title === "string"}
						<div class="mt-0.5 truncate font-mono text-[10.5px] text-fg-subtle">
							{i18n.evt_replaced_detail({ title: event.payload.replaced_title })}
						</div>
					{/if}
				</div>
				<!-- When and how big share one right-hand column, stacked on the row's two
				     lines. The time inside the title block and the size in a track of its
				     own would put the two right edges 80px apart and neither of them on a
				     line the eye can follow down the feed. -->
				<div class="flex flex-col items-end gap-0.5 font-mono text-[10.5px] tabular-nums">
					<time
						datetime={event.created_at}
						title={formatDateTime(event.created_at)}
						class="whitespace-nowrap text-fg-subtle"
					>
						{formatRelative(event.created_at)}
					</time>
					<span class="text-fg-subtle">{size(event.payload)}</span>
				</div>
			</svelte:element>
			{#if event.download_id}<DownloadButton id={event.download_id} />{/if}
		</li>
	{/each}
</ul>
