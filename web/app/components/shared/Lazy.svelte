<script lang="ts" generics="P extends Record<string, unknown>">
	import type { Component } from "svelte";

	// A component whose code is fetched the first time it is needed, for the
	// layers a page opens on demand: the shell mounts on every page, and what
	// it imports directly is downloaded before anything renders. Once loaded
	// the component stays mounted, so closing it runs its own transition.
	let {
		when,
		load,
		props,
	}: {
		when: boolean;
		load: () => Promise<{ default: Component<P> }>;
		props: P;
	} = $props();

	let Loaded = $state<Component<P> | null>(null);
	let asked = false;

	$effect(() => {
		if (!when || asked) return;
		asked = true;
		load().then(
			(mod) => (Loaded = mod.default),
			// A failed fetch (offline, a release swapped under the page) is
			// asked again at the next open.
			() => (asked = false),
		);
	});
</script>

{#if Loaded}
	<Loaded {...props} />
{/if}
