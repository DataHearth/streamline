import { createMutation, useQueryClient } from "@tanstack/svelte-query";
import { api } from "./api";
import { m as i18n } from "./paraglide/messages.js";
import { toast } from "./toast";
import type { HoldAssignments, HoldReason, QueueEntry } from "./types";

export type HoldAction = "import" | "reverify" | "regrab" | "delete";
export type HoldDecision = {
	action: HoldAction;
	assignments?: HoldAssignments;
	// What the import takes, for the toast.
	started?: string;
};

// Settles a held download and says so. A refusal is the caller's to show: the
// page keeps it beside the choices it left untouched.
export function resolveHold(id: () => number, onDone: () => void) {
	const qc = useQueryClient();
	return createMutation<unknown, Error, HoldDecision>(() => ({
		mutationFn: ({ action, assignments }) =>
			api(`/downloads/${id()}/resolve`, { method: "POST", body: { action, ...assignments } }),
		onSuccess: (_r, { action, started }) => {
			for (const key of ["queue", "history", "blocklist"]) {
				qc.invalidateQueries({ queryKey: ["activity", key] });
			}
			onDone();
			if (action === "import") toast.ok(i18n.hold_started(), { description: started });
			else if (action === "reverify") toast.ok(i18n.hold_reverifying());
			else toast.ok(action === "regrab" ? i18n.hold_searching_again() : i18n.hold_deleted());
		},
	}));
}

const reasonsOf = (item: QueueEntry, check: HoldReason["check"]) =>
	(item.hold_reasons ?? []).filter((r) => r.check === check);

// One whole album: the only hold whose files the server can lay out by track.
export const holdOfAlbum = (item: QueueEntry) => !!item.album && !item.artist && !item.track;
export const holdOfFolders = (item: QueueEntry) => !!item.artist && reasonsOf(item, "folder").length > 0;

// The files are at neither path Streamline looks: the download monitor releases
// the hold once they are found, and nothing can be imported before.
export const holdUnlocated = (item: QueueEntry) => reasonsOf(item, "location").length > 0;

// Checking again changes nothing for a hold that only asked for approval or
// waits on where its files are.
export const holdRechecks = (item: QueueEntry) =>
	(item.hold_reasons ?? []).some((r) => r.check !== "location" && r.check !== "always_ask");

// An album and a discography are laid out track by track, or album by album, on
// their page; any other hold has nothing to place and takes the window.
export const holdNeedsPage = (item: QueueEntry) =>
	!holdUnlocated(item) && (holdOfFolders(item) || holdOfAlbum(item));

export const holdHref = (id: number) => `/activity/held/${id}`;
