<script lang="ts">
	import { auth } from "@lib/auth.svelte";
	import { requireAdmin } from "@lib/guards";

	// Settling a held download is an admin's decision, the page included.
	$effect(() => {
		if (!auth.loading) requireAdmin();
	});
</script>

{#if auth.isAdmin}
	<!-- svelte-ignore slot_element_deprecated -->
	<slot />
{/if}
