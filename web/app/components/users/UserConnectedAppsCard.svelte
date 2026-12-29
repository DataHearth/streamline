<script lang="ts">
	import { Bot } from "@lucide/svelte";
	import type { ConnectedApp } from "@lib/types";
	import ConnectedAppList from "@components/shared/ConnectedAppList.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	let { userId, apps }: { userId: number; apps: ConnectedApp[] } = $props();
</script>

<section class="overflow-hidden rounded-lg border border-border bg-bg-elevated">
	<header class="border-b border-border px-5 py-3.5">
		<h3 class="text-base font-semibold text-fg">{i18n.connected_apps()}</h3>
		<p class="mt-0.5 text-xs text-fg-muted">
			{(apps.length === 1
				? i18n.connected_apps_on_record_one
				: i18n.connected_apps_on_record_other)({ count: apps.length })}
		</p>
	</header>

	{#if apps.length === 0}
		<div class="flex items-center gap-2 px-5 py-6 text-sm text-fg-muted">
			<Bot size={16} aria-hidden="true" />
			<span>{i18n.connected_apps_none()}</span>
		</div>
	{:else}
		<ConnectedAppList
			{apps}
			path={`/users/${userId}/connected-apps`}
			queryKey={["user", userId]}
			confirmBody={i18n.users_disconnect_app_body()}
		/>
	{/if}
</section>
