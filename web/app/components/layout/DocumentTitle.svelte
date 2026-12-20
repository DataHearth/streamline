<script lang="ts">
	import { onMount } from "svelte";
	import { activeRoute } from "@roxi/routify";
	import { documentTitle } from "@lib/page-title.svelte";

	// The one writer of document.title, for every route, with or without the
	// shell (lib/page-title has the format and where each part comes from).
	// activeRoute emits once a navigation has resolved, so the title changes
	// with the page and not before it; the root index route's url is "".
	let pathname = $state(window.location.pathname);
	onMount(() =>
		activeRoute.subscribe((r) => {
			if (r) pathname = (r.url ?? "").split("?")[0] || "/";
		}),
	);

	$effect(() => {
		document.title = documentTitle.valueFor(pathname);
	});
</script>
