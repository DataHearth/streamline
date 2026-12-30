import { createQuery } from "@tanstack/svelte-query";
import { downloadsRelease } from "@components/shared/DownloadLink.svelte";
import { api } from "./api";
import type { Release } from "./music-books";
import { SILENT } from "./query";
import type { DownloadQueue, QueueEntry } from "./types";

// The finished download of a release that waits on a person, off the queue the
// nav's QueueWatcher keeps fresh. The release itself still reads "downloading".
export function heldImportQuery(release: () => Release | undefined, artistId: () => number) {
	const queue = createQuery<DownloadQueue>(() => ({
		queryKey: ["activity", "queue"],
		queryFn: () => api<DownloadQueue>("/activity/queue"),
		meta: SILENT,
		enabled: release()?.status === "downloading",
	}));
	return (): QueueEntry | undefined => {
		const r = release();
		if (r?.status !== "downloading") return undefined;
		const mine = (queue.data?.items ?? []).filter((q) => downloadsRelease(q, artistId(), r));
		return mine.every((q) => q.status === "held") ? mine[0] : undefined;
	};
}
