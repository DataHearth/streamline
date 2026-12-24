import { m as i18n } from "@lib/paraglide/messages.js";
import { parts, type Part } from "@lib/message-parts";
import type { DownloadClientSaveWarning } from "@lib/types";

// What each slot of a sentence shows: a name to look for on a screen, or a
// value to read as it is spelled.
type Slot = { text: string; mono?: boolean };
export type SaveWarningPart = { text: string; slot?: Slot };

function fill<K extends string>(
	render: (inputs: Record<K, string>) => string,
	slots: Record<K, Slot>,
): SaveWarningPart[] {
	return parts(render, Object.keys(slots) as K[]).map((p: Part<K>) =>
		p.slot ? { text: "", slot: slots[p.slot] } : { text: p.text ?? "" },
	);
}

export function saveWarningTitle(w: DownloadClientSaveWarning): string {
	return w.code === "outside_allowed_roots"
		? i18n.save_warning_title_roots()
		: i18n.save_warning_title();
}

export function saveWarningText(w: DownloadClientSaveWarning): {
	reason: SaveWarningPart[];
	fix: SaveWarningPart[];
} {
	const category = { text: "streamline" };
	const path = { text: w.download_path, mono: true };
	switch (w.code) {
		case "manual_management":
			return {
				reason: fill(i18n.save_warning_manual, { category }),
				fix: fill(i18n.save_warning_manual_fix, {
					mode: { text: i18n.save_warning_qbit_mode() },
					automatic: { text: i18n.save_warning_qbit_automatic() },
					category,
					path,
				}),
			};
		case "category_no_path":
			return {
				reason: fill(i18n.save_warning_no_path, { category }),
				fix: fill(i18n.save_warning_no_path_fix, { category, path }),
			};
		case "folder_unreachable":
			return {
				reason: fill(i18n.save_warning_unreachable, { category }),
				fix: fill(i18n.save_warning_unreachable_fix, {
					key: { text: "download.path_mappings", mono: true },
					path,
				}),
			};
		case "outside_allowed_roots":
			return {
				reason: [{ text: i18n.save_warning_roots() }],
				fix: fill(i18n.save_warning_roots_fix, {
					path: { text: w.mapped_path, mono: true },
					setting: { text: i18n.library_allowed_roots() },
				}),
			};
	}
}
