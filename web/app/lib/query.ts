import {
	MutationCache,
	QueryClient,
	type InvalidateOptions,
	type InvalidateQueryFilters,
	type Query,
	type QueryKey,
} from "@tanstack/svelte-query";
import { ApiError } from "./api";

// Keys the nav badges read (lib/nav-counts.ts). They are always-mounted
// queries on their own poll — 30 s for the queue, 60 s for imports — so a scan
// you just started, or a title you just added, showed a stale badge for up to a
// minute. Anything that changes them is a mutation, so one cache-wide hook
// refreshes them all rather than every call site remembering to.
const NAV_COUNT_KEYS = [
	["movies", "counts"],
	["series", "counts"],
	["activity", "queue"],
	["imports", "counts"],
	["metadata-changes"],
] as const;

// Tag a query `meta: SILENT` to keep it out of the global loading bar
// (components/layout/GlobalActivityBar.svelte). For polls the user did not
// trigger and cannot wait on — nav badges, the dashboard's glance panels —
// where a bar reads as a stall rather than as progress.
export const SILENT = { silent: true } as const;

// One cadence for every badge and counter in the nav, so the chrome refreshes
// as a unit rather than each corner of it drifting on its own timer. Pages own
// their own rate — the torrents page polls its list every 2 s and the nav rides
// that same cache entry while you are on it.
export const NAV_POLL_MS = 15_000;

// A `refetchInterval` for a query that is not polled: asked again on the nav's
// cadence for as long as its last answer is a failure, and left alone once one
// succeeds.
export const pollWhileFailed = (q: Pick<Query, "state">) => (q.state.status === "error" ? NAV_POLL_MS : false);

// The dashboard's ledger, one answer about all four libraries.
export const LIBRARY_SUMMARY_KEY = ["library", "summary"] as const;

// The families a change to a library invalidates (lib/actions.ts names the
// same ones). A query sits under one key and the summary depends on four, so
// the client refreshes it with whichever is invalidated.
const LIBRARY_ROOTS: readonly unknown[] = ["movies", "series", "music", "books"];
const isLibraryRoot = (key: QueryKey | undefined) => key?.length === 1 && LIBRARY_ROOTS.includes(key[0]);

class LibraryQueryClient extends QueryClient {
	#summaryStale = false;

	override invalidateQueries<TTaggedQueryKey extends QueryKey = QueryKey>(
		filters?: InvalidateQueryFilters<TTaggedQueryKey>,
		options?: InvalidateOptions,
	): Promise<void> {
		if (isLibraryRoot(filters?.queryKey)) this.#refreshSummary();
		return super.invalidateQueries(filters, options);
	}

	// Once per run of calls: a queue change invalidates the four families in a
	// row, and each invalidation of a mounted query is a request.
	#refreshSummary() {
		if (this.#summaryStale) return;
		this.#summaryStale = true;
		queueMicrotask(() => {
			this.#summaryStale = false;
			void super.invalidateQueries({ queryKey: LIBRARY_SUMMARY_KEY });
		});
	}
}

export const queryClient = new LibraryQueryClient({
	mutationCache: new MutationCache({
		onSuccess: () => {
			for (const queryKey of NAV_COUNT_KEYS) {
				queryClient.invalidateQueries({ queryKey });
			}
		},
	}),
	defaultOptions: {
		queries: {
			staleTime: 30_000,
			gcTime: 5 * 60_000,
			refetchOnWindowFocus: true,
			// A 429 says when to come back; asking again sooner spends the
			// provider budget it is waiting on and is refused anyway.
			retry: (failures, err) => failures < 1 && !(err instanceof ApiError && err.status === 429),
		},
		mutations: {
			retry: 0,
		},
	},
});
