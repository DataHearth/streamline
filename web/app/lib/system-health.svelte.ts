import { createQuery } from "@tanstack/svelte-query";
import { FolderX, Film, HardDrive, KeyRound, LockOpen } from "@lucide/svelte";
import { api } from "./api";
import { auth } from "./auth.svelte";
import { SILENT } from "./query";
import { SETTINGS_TITLES } from "./settings-nav.svelte";
import { toast } from "./toast";
import type { DiskUsage, LibraryOfflineRoot, SystemInfo } from "./types";
import { m as i18n } from "./paraglide/messages.js";

// What GET /system/info says about the server's health, as the top bar's pill
// and the phone's More menu both show it. `action` is something stopped or
// about to stop, `attention` something that works less well. `info` is worth
// knowing and never counts: a pill it coloured would be amber on every plain
// http install and hide the day something breaks.
export type HealthLevel = "action" | "attention" | "info";
export type HealthState = "ok" | "attention" | "action" | "unknown";

export type HealthCause = {
	id: string;
	level: HealthLevel;
	icon: typeof HardDrive;
	title: string;
	body: string;
	href: string;
	// The settings page the link names.
	page: string;
	// The field that page scrolls to and focuses, read from sessionStorage.
	focusField?: string;
};

const LEVELS: HealthLevel[] = ["action", "attention", "info"];

const OFFLINE_TITLES: Record<LibraryOfflineRoot["root"], () => string> = {
	movies: i18n.health_offline_movies,
	series: i18n.health_offline_series,
	music: i18n.health_offline_music,
	ebooks: i18n.health_offline_ebooks,
	audiobooks: i18n.health_offline_audiobooks,
};

function offlineReason(r: LibraryOfflineRoot): string {
	if (r.reason === "path_missing") return i18n.library_offline_path_missing({ path: r.path });
	if (r.reason === "path_empty") return i18n.library_offline_path_empty({ path: r.path });
	return i18n.library_offline_files_missing({ path: r.path, tracked: r.tracked });
}

// The API measures the data directory and the database's one after the other
// and does not name their volumes. The same size with free space a write apart
// is the same volume, and one full disk is one cause.
const SAME_VOLUME_SLACK = 64 * 1024 * 1024;
function sameVolume(a: DiskUsage, b: DiskUsage): boolean {
	return a.total === b.total && Math.abs(a.free_bytes - b.free_bytes) <= SAME_VOLUME_SLACK;
}

function settingsLink(href: string) {
	return { href, page: SETTINGS_TITLES[href.split("#")[0] ?? href]?.() ?? "" };
}

function diskCause(id: string, usage: DiskUsage, title: string): HealthCause[] {
	if (usage.kind === "ok") return [];
	return [
		{
			id,
			level: usage.kind === "err" ? "action" : "attention",
			icon: HardDrive,
			title,
			body: i18n.health_disk_help({ free: usage.free, total: usage.total }),
			...settingsLink("/settings/general"),
		},
	];
}

// Every cause an answer holds, the most serious first.
export function healthCauses(info: SystemInfo): HealthCause[] {
	const causes: HealthCause[] = [];
	const { data_usage: data, db_usage: db } = info;
	if (data) causes.push(...diskCause("disk", data, i18n.health_disk({ pct: data.pct })));
	if (db && !(data && sameVolume(data, db))) {
		causes.push(...diskCause("disk-db", db, i18n.health_disk_db({ pct: db.pct })));
	}
	for (const r of info.library_offline ?? []) {
		causes.push({
			id: `offline-${r.root}`,
			level: "action",
			icon: FolderX,
			title: OFFLINE_TITLES[r.root](),
			body: `${offlineReason(r)} ${i18n.health_offline_help()}`,
			...settingsLink("/settings/library"),
		});
	}
	if (info.ffmpeg_warn) {
		causes.push({
			id: "ffprobe",
			level: "attention",
			icon: Film,
			title: i18n.health_ffprobe(),
			body: i18n.health_ffprobe_help(),
			...settingsLink("/settings/media-probe"),
		});
	}
	if (info.hardcover_auth_warn) {
		causes.push({
			id: "hardcover",
			level: "attention",
			icon: KeyRound,
			title: i18n.health_hardcover(),
			body: i18n.health_hardcover_help(),
			...settingsLink("/settings/metadata#hardcover"),
			focusField: "hardcover",
		});
	}
	if (info.https_warn) {
		causes.push({
			id: "https",
			level: "info",
			icon: LockOpen,
			title: i18n.health_https(),
			body: i18n.health_https_help({ url: info.public_url }),
			...settingsLink("/settings/general"),
		});
	}
	return causes.sort((a, b) => LEVELS.indexOf(a.level) - LEVELS.indexOf(b.level));
}

const STATE_LABELS: Record<HealthState, () => string> = {
	ok: i18n.health_ok,
	attention: i18n.health_attention,
	action: i18n.health_action,
	unknown: i18n.health_unknown,
};

export const LEVEL_LABELS: Record<HealthLevel, () => string> = {
	action: i18n.health_action,
	attention: i18n.health_attention,
	info: i18n.health_info,
};

// The colour each state and level is drawn in, as a CSS value.
export const HEALTH_TONE: Record<HealthState | HealthLevel, string> = {
	ok: "var(--status-available)",
	attention: "var(--status-wanted)",
	action: "var(--status-failed)",
	unknown: "var(--fg-muted)",
	info: "var(--fg-muted)",
};

export type SystemHealth = ReturnType<typeof createSystemHealth>;

// Call it while a component initialises. Admin-only, like the endpoint.
export function createSystemHealth() {
	const query = createQuery<SystemInfo>(() => ({
		queryKey: ["system", "info"],
		queryFn: () => api<SystemInfo>("/system/info"),
		enabled: auth.isAdmin,
		meta: SILENT,
		retry: false,
		// By default the observer reports only the properties read so far. The
		// panel reads the failure and the times long after the pill read `data`,
		// and would find them as they were at the first render.
		notifyOnChangeProps: "all",
	}));

	let causes = $derived(query.data ? healthCauses(query.data) : []);
	let count = $derived(causes.filter((c) => c.level !== "info").length);
	// Without an answer nothing was measured, so the state says so: `unknown`
	// covers the first load and a failed one alike. An answer kept from an
	// earlier fetch still counts.
	let state = $derived.by<HealthState>(() => {
		if (!query.data) return "unknown";
		const worst = causes[0]?.level;
		return worst === "action" || worst === "attention" ? worst : "ok";
	});
	let label = $derived(STATE_LABELS[state]());

	return {
		get info() {
			return query.data;
		},
		get causes() {
			return causes;
		},
		get count() {
			return count;
		},
		get state() {
			return state;
		},
		get label() {
			return label;
		},
		// The label with its number of causes, where there is room for words.
		get summary() {
			if (!count) return label;
			return (count === 1 ? i18n.health_state_causes_one : i18n.health_state_causes_other)({
				state: label,
				count,
			});
		},
		get failed() {
			return query.isError;
		},
		get checking() {
			return query.isFetching;
		},
		get checkedAt() {
			return query.dataUpdatedAt;
		},
		get triedAt() {
			return query.errorUpdatedAt;
		},
		async recheck() {
			if (query.isFetching) return;
			const { isError, data } = await query.refetch();
			// The panel keeps the last answer, so only a toast tells that this
			// check failed. With no answer to keep, the panel says it itself.
			if (isError && data) toast.err(i18n.health_unreadable());
		},
	};
}
