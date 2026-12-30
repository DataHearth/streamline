import { onMount } from "svelte";
import { activeRoute, beforeUrlChange } from "@roxi/routify";

type Leaving = { url: string; mode: string };
type NativeHistory = History & { pushStateNative(data: unknown, unused: string, url: string): void };

const pathOf = (url: string) => url.split("?")[0] || "/";

// Asks before the page is left, for one holding work that leaving loses. Call
// it while the component initialises. `ask` gets the function that leaves for
// good; the page calls it once a person said so. The function returned lets the
// next navigation through, for the page's own way out.
//
// Routify runs its guards before every navigation, Back included, but by then a
// Back has moved the address bar already: the page's own address is pushed
// again over it, natively, since Routify would route the call. A rewrite of the
// page's own query passes. A reload or a closed tab gets the browser's prompt.
export function guardLeave(dirty: () => boolean, ask: (leave: () => void) => void): () => void {
	let open = false;
	onMount(() => {
		let own = "";
		const offRoute = activeRoute.subscribe((r) => {
			if (r && (own === "" || pathOf(r.url) === pathOf(own))) own = r.url;
		});
		const offGuard = beforeUrlChange.subscribe((guard) =>
			guard(({ route }: { route: Leaving }) => {
				if (open || pathOf(route.url) === pathOf(own) || !dirty()) return true;
				if (route.mode === "popState") {
					(window.history as NativeHistory).pushStateNative(null, "", own);
					ask(() => {
						open = true;
						window.history.back();
					});
				} else {
					ask(() => {
						open = true;
						// Routify's own pushState: its goto takes a route's file path,
						// not the address of a page with an id.
						window.history.pushState(null, "", route.url);
					});
				}
				return false;
			}),
		);
		const onUnload = (e: BeforeUnloadEvent) => {
			if (!open && dirty()) e.preventDefault();
		};
		window.addEventListener("beforeunload", onUnload);
		return () => {
			offRoute();
			offGuard();
			window.removeEventListener("beforeunload", onUnload);
		};
	});
	return () => (open = true);
}
