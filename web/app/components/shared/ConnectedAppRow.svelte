<script lang="ts">
	import { Bot, Unplug } from "@lucide/svelte";
	import { twMerge } from "tailwind-merge";
	import { formatDateTime, formatRelative } from "@lib/dates";
	import type { ConnectedApp } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";

	let {
		app,
		paused = false,
		disconnecting = false,
		onDisconnect,
	}: {
		app: ConnectedApp;
		// Full access that a switch, the user's or the server's, holds back.
		paused?: boolean;
		disconnecting?: boolean;
		onDisconnect: () => void;
	} = $props();

	let full = $derived(app.scope === "full");
</script>

<li class="flex items-start gap-3.5 px-5 py-3.5">
	<div
		class="grid h-10 w-10 shrink-0 place-items-center rounded-md bg-bg-card text-fg-muted"
		aria-hidden="true"
	>
		<Bot size={18} />
	</div>
	<div class="min-w-0 flex-1">
		<div class="flex flex-wrap items-center gap-x-2 gap-y-0.5">
			<p class="font-mono text-sm font-semibold text-fg [overflow-wrap:anywhere]">{app.client_host}</p>
			<span class="text-[13px] text-fg-muted [overflow-wrap:anywhere]">{i18n.connected_app_quoted_name({ name: app.client_name })}</span>
			<span
				class={twMerge(
					"shrink-0 rounded px-1.5 py-0.5 text-[11px] font-medium",
					full && !paused ? "bg-status-wanted/10 text-status-wanted" : "bg-bg-card text-fg-muted",
				)}
			>
				{full ? (paused ? i18n.connected_app_full_paused() : i18n.apikey_scope_full()) : i18n.apikey_scope_read()}
			</span>
		</div>
		<dl class="mt-1 flex flex-wrap gap-x-3.5 gap-y-0.5 text-xs text-fg-muted">
			<div class="flex items-center gap-1">
				<dt class="text-fg-subtle">{i18n.connected_app_connected()}</dt>
				<dd title={formatDateTime(app.created_at)}>{formatRelative(app.created_at)}</dd>
			</div>
			<div class="flex items-center gap-1">
				<dt class="text-fg-subtle">{i18n.connected_app_last_used()}</dt>
				<dd
					class={app.last_used_at ? undefined : "text-fg-subtle"}
					title={app.last_used_at ? formatDateTime(app.last_used_at) : undefined}
				>
					{app.last_used_at ? formatRelative(app.last_used_at) : i18n.lc_never()}
				</dd>
			</div>
		</dl>
	</div>
	<button
		type="button"
		disabled={disconnecting}
		onclick={onDisconnect}
		class="inline-flex min-h-11 shrink-0 items-center gap-1 rounded-md px-2 text-xs font-medium text-status-failed lg:h-8 lg:min-h-0 transition hover:bg-status-failed/10 disabled:cursor-not-allowed disabled:text-fg-faint disabled:hover:bg-transparent"
		aria-label={i18n.connected_app_disconnect_name({ host: app.client_host })}
	>
		<Unplug size={14} aria-hidden="true" />
		{i18n.connected_app_disconnect()}
	</button>
</li>
