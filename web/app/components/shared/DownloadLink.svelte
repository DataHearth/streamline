<script lang="ts" module>
	import { entryHeading } from "@lib/activity-touch";
	import type { Release } from "@lib/music-books";
	import type { QueueEntry } from "@lib/types";

	/** Whether a download is for an episode, on its own or in a pack. */
	export const downloadsEpisode = (q: QueueEntry, seriesId: number, season: number, episode: number) =>
		q.episode?.series_id === seriesId &&
		(q.episode.scope === "series" ||
			(q.episode.season === season && (q.episode.scope === "season" || q.episode.episode === episode)));

	/** Whether a download is for a release, on its own or in its artist's discography. */
	export const downloadsRelease = (q: QueueEntry, artistId: number, r: Release) =>
		q.album?.id === r.id || (q.artist?.id === artistId && !!q.artist.album_titles?.includes(r.title));

	// What the headings of several downloads have in common, which the queue's
	// search finds them all by: "Show · S01" for two episodes of a season.
	function sharedHeading(hits: QueueEntry[]): string {
		const headings = hits.map(entryHeading);
		const first = headings[0] ?? "";
		let n = 0;
		while (n < first.length && headings.every((h) => h[n] === first[n])) n++;
		return n === first.length ? first : first.slice(0, n).replace(/E\d*$/, "").trim();
	}
</script>

<script lang="ts">
	import type { Snippet } from "svelte";
	import { createQuery } from "@tanstack/svelte-query";
	import { downloadHref } from "@lib/activity-nav";
	import { api } from "@lib/api";
	import { SILENT } from "@lib/query";
	import type { DownloadQueue } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// A title's status, as the link to its download on Activity while the queue
	// has one: the download opened, or the queue searched for them when several.
	// Without one it is the bare status.
	let {
		status,
		match,
		children,
	}: {
		status: string;
		match: (q: QueueEntry) => boolean;
		children: Snippet;
	} = $props();

	let live = $derived(["downloading", "importing", "paused"].includes(status));
	// The nav's QueueWatcher keeps this entry fresh.
	const queue = createQuery<DownloadQueue>(() => ({
		queryKey: ["activity", "queue"],
		queryFn: () => api<DownloadQueue>("/activity/queue"),
		meta: SILENT,
		enabled: live,
	}));
	let href = $derived.by(() => {
		const hits = live ? (queue.data?.items ?? []).filter(match) : [];
		if (hits.length < 2) return hits[0] && downloadHref(hits[0].id);
		return `/activity?${new URLSearchParams({ q: sharedHeading(hits) })}`;
	});
</script>

{#if href}
	<a
		{href}
		title={i18n.activity_open_download()}
		class="inline-block rounded-full transition hover:brightness-125 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring"
	>
		{@render children()}
		<span class="sr-only">{i18n.activity_open_download()}</span>
	</a>
{:else}
	{@render children()}
{/if}
