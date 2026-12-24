import { useQueryClient, type QueryKey } from "@tanstack/svelte-query";
import { SvelteMap } from "svelte/reactivity";
import { api, errorText } from "./api";
import { toast } from "./toast";
import type { ActivityEvent, ActivityList } from "./types";
import { m as i18n } from "./paraglide/messages.js";

// The automatic search of a detail page: it runs in the background and its
// endpoint answers 202 before anything was searched, so what it came to is read
// from the `searched` event the pass leaves in the title's history.

export type SearchIssue =
	// Nothing was taken. `results` is how many releases came back: zero, or the
	// count of the one search it took. Over several it is left out, since one
	// release can answer more than one of them.
	| { kind: "none"; results?: number }
	// The search itself failed.
	| { kind: "failed"; message: string }
	// A release was taken and its download was refused.
	| { kind: "refused" }
	// The server found nothing it could search for.
	| { kind: "nothing" }
	// No event within QUIET_MS. The pass may still be running, and some never
	// leave one (an album with no download client enabled), so this says
	// nothing about what was found.
	| { kind: "silent" };

export type SearchState = { phase: "idle" } | { phase: "running" } | { phase: "issue"; issue: SearchIssue };

export type AutoSearch = {
	// The endpoint, below /api/v1.
	path: string;
	// The owner filter of GET /activity, e.g. "movie_id=3".
	owner: string;
	// Keeps the events of this search out of a wider owner: an album's among
	// its artist's, a format's among its book's.
	match?: (e: ActivityEvent) => boolean;
	// How many `searched` events the pass leaves, when it is not one. The books
	// endpoints answer their own count (`queued`).
	expected?: number;
	// Said of a `search_failed` pass. Only the caller knows whether that can be
	// anything but the indexers.
	failed?: () => string;
	// Re-read once the pass has ended.
	refresh: readonly QueryKey[];
};

const POLL_MS = 2_000;
const QUIET_MS = 120_000;
const IDLE: SearchState = { phase: "idle" };

const outcomeOf = (e: ActivityEvent) => String(e.payload?.outcome ?? "");
const numberOf = (e: ActivityEvent, key: string) => {
	const v = e.payload?.[key];
	return typeof v === "number" ? v : undefined;
};

// A series pass carries a count and an outcome only when it failed; every other
// pass carries an outcome.
const grabbed = (e: ActivityEvent) => outcomeOf(e) === "grabbed" || (numberOf(e, "grabbed") ?? 0) > 0;
const failed = (e: ActivityEvent) => ["search_failed", "blocklist_failed"].includes(outcomeOf(e));
const refused = (e: ActivityEvent) => ["grab_failed", "already_exists", "cue_image"].includes(outcomeOf(e));

// What the events of one pass add up to; null when a release was grabbed.
function issueOf(searched: ActivityEvent[], searchFailed: string): SearchIssue | null {
	if (searched.some(grabbed)) return null;
	const failure = searched.find(failed);
	if (failure) return { kind: "failed", message: outcomeOf(failure) === "search_failed" ? searchFailed : i18n.search_auto_failed() };
	if (searched.some(refused)) return { kind: "refused" };
	const results = searched.map((e) => numberOf(e, "results"));
	return { kind: "none", results: results.length === 1 || results.every((n) => n === 0) ? results[0] : undefined };
}

// One per page, holding the state of every search the page can run under a key
// of its own ("artist", "album:12"), so moving to another album or another
// title never shows the previous one's outcome. Call it at component init.
export function createAutoSearch() {
	const qc = useQueryClient();
	const states = new SvelteMap<string, SearchState>();
	const running = new Map<string, AbortController>();

	$effect(() => () => {
		for (const c of running.values()) c.abort();
	});

	const events = (owner: string, limit: number, signal: AbortSignal) =>
		api<ActivityList>(`/activity?${owner}&type=searched&type=grabbed&limit=${limit}`, { signal }).then((l) => l.events);

	const pause = (signal: AbortSignal) =>
		new Promise<void>((resolve) => {
			const timer = setTimeout(done, POLL_MS);
			function done() {
				clearTimeout(timer);
				signal.removeEventListener("abort", done);
				resolve();
			}
			signal.addEventListener("abort", done);
		});

	async function follow(s: AutoSearch, signal: AbortSignal): Promise<SearchIssue | null> {
		// Ids grow, and the server's clock is not this one's: an event belongs to
		// this search when its id is past the newest one from before the click.
		const before = Math.max(0, ...(await events(s.owner, 1, signal)).map((e) => e.id));
		const answer = await api<{ queued?: number } | undefined>(s.path, { method: "POST", signal });
		if (answer?.queued === 0) return { kind: "nothing" };
		const expected = Math.max(1, s.expected ?? answer?.queued ?? 1);

		let seen: ActivityEvent[] = [];
		let last = Date.now();
		while (!signal.aborted && Date.now() - last < QUIET_MS) {
			await pause(signal);
			if (signal.aborted) break;
			let fresh: ActivityEvent[];
			try {
				fresh = (await events(s.owner, 200, signal)).filter((e) => e.id > before && (s.match?.(e) ?? true));
			} catch {
				// One poll that failed: the next one asks again.
				continue;
			}
			if (fresh.length > seen.length) last = Date.now();
			seen = fresh;
			const searched = seen.filter((e) => e.type === "searched");
			if (searched.length >= expected || searched.some(failed)) break;
		}
		const searched = seen.filter((e) => e.type === "searched");
		if (searched.length === 0) return { kind: "silent" };
		const issue = issueOf(searched, (s.failed ?? i18n.search_auto_failed)());
		if (!issue && !signal.aborted) {
			const releases = seen
				.filter((e) => e.type === "grabbed")
				.map((e) => e.payload?.release_title)
				.filter((t): t is string => typeof t === "string");
			toast.ok(i18n.search_download_started(), releases.length === 1 ? { description: releases[0] } : undefined);
		}
		return issue;
	}

	return {
		state: (key: string): SearchState => states.get(key) ?? IDLE,
		dismiss: (key: string) => {
			if (!running.has(key)) states.delete(key);
		},
		async run(key: string, search: AutoSearch) {
			if (running.has(key)) return;
			const control = new AbortController();
			running.set(key, control);
			states.set(key, { phase: "running" });
			let issue: SearchIssue | null;
			try {
				issue = await follow(search, control.signal);
			} catch (e) {
				issue = { kind: "failed", message: errorText(e, i18n.search_auto_failed()) };
			}
			running.delete(key);
			if (control.signal.aborted) return;
			// Re-read before the button leaves its running state: a grab moves the
			// title out of wanted, and the button goes with it.
			await Promise.all(search.refresh.map((queryKey) => qc.invalidateQueries({ queryKey })));
			if (issue) states.set(key, { phase: "issue", issue });
			else states.delete(key);
		},
	};
}
