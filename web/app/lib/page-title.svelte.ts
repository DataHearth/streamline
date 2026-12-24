import { untrack } from "svelte";
import { m as i18n } from "./paraglide/messages.js";
import { SETTINGS_TITLES } from "./settings-nav.svelte";

const APP_NAME = "Streamline";

// The top bar names the section a root page belongs to. A page whose heading
// follows its own state (a books shelf, the activity view) claims the bar's
// title here instead; the claim's cleanup only clears its own title, so a
// page mounting before the previous one unmounts keeps what it set.
//
// A claim names the path it is for, and the bar only reads it back on that
// path. Otherwise a claim made on /books can outlive the page and name
// /calendar "Books" after a client-side navigation, and location.pathname
// cannot stand in for the path: the next page mounts, and claims, before the
// URL changes.
let current = $state<{ path: string; v: string } | null>(null);

export const pageTitle = {
	valueFor(path: string): string | null {
		return current && current.path === path ? current.v : null;
	},
	claim(path: string, v: string): () => void {
		const token = { path, v };
		current = token;
		return () => {
			if (current === token) current = null;
		};
	},
};

// The sections of the app, by path prefix. The top bar names a section root
// after its section, and the document title falls back on it. A new section
// needs an entry here or it has neither.
export const SECTIONS: { prefix: string; label: () => string }[] = [
	{ prefix: "/", label: () => i18n.nav_dashboard() },
	{ prefix: "/movies", label: () => i18n.movies_label() },
	{ prefix: "/series", label: () => i18n.settings_series() },
	{ prefix: "/music", label: () => i18n.music_label() },
	{ prefix: "/books", label: () => i18n.books_label() },
	{ prefix: "/activity", label: () => i18n.nav_activity() },
	{ prefix: "/torrents", label: () => i18n.torrent_label() },
	{ prefix: "/transcoding", label: () => i18n.transcode_label() },
	{ prefix: "/metadata-changes", label: () => i18n.nav_metadata_changes() },
	{ prefix: "/calendar", label: () => i18n.common_calendar() },
	{ prefix: "/requests", label: () => i18n.requests_label() },
	{ prefix: "/imports", label: () => i18n.imports_label() },
	{ prefix: "/stats", label: () => i18n.stats_label() },
	{ prefix: "/account", label: () => i18n.common_account() },
	{ prefix: "/settings", label: () => i18n.nav_settings() },
	{ prefix: "/search", label: () => i18n.common_search() },
];

export function sectionFor(path: string) {
	return SECTIONS.find((s) => path === s.prefix || path.startsWith(`${s.prefix}/`));
}

// The document title (the browser tab, its history menu, a bookmark) names
// the page, then the app: "<part> · <part> · Streamline". DocumentTitle.svelte
// is its only writer and derives it for every route from what the top bar
// shows: the section's name or what the page claimed through pageTitle at a
// section root, "Settings › Library" on a settings page, the section's name
// under it.
//
// A page showing one record (a movie, an artist with an album open, a search)
// claims the parts before the app's name here, most specific first, under the
// same rules as pageTitle: the claim names its path and is read back only on
// it. An empty claim (the record is loading) leaves the derived title. A page
// outside every section whose path it cannot know at mount (the 404) claims
// with a null path, which holds on any path until the page unmounts.
//
// Every live claim is kept and the newest that fits the path wins: a page on
// its way out that claims again (its query refetched) takes nothing from the
// page that replaced it.
type DocClaim = { path: string | null; parts: string[] };
let docClaims = $state.raw<DocClaim[]>([]);

export const documentTitle = {
	claim(path: string | null, parts: (string | null | undefined)[]): () => void {
		const token = { path, parts: parts.filter((p): p is string => !!p) };
		// Pages claim inside an $effect. A tracked read here would make that effect
		// depend on the list it writes, and it would re-run itself without end.
		docClaims = [...untrack(() => docClaims), token];
		return () => {
			docClaims = docClaims.filter((c) => c !== token);
		};
	},
	partsFor(path: string): string[] {
		const claimed = docClaims.findLast((c) => c.parts.length > 0 && (c.path === null || c.path === path));
		if (claimed) return claimed.parts;
		const root = sectionFor(path);
		if (!root) return [];
		if (path === root.prefix) return [pageTitle.valueFor(path) ?? root.label()];
		// The deepest named page on the way down: /settings/users/3 is "Users".
		for (let p = path; p.length > root.prefix.length; p = p.slice(0, p.lastIndexOf("/"))) {
			const named = SETTINGS_TITLES[p];
			if (named) return [`${root.label()} › ${named()}`];
		}
		return [root.label()];
	},
	valueFor(path: string): string {
		return [...documentTitle.partsFor(path), APP_NAME].join(" · ");
	},
};
