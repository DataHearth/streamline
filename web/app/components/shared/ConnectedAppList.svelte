<script lang="ts">
	import { createMutation, useQueryClient } from "@tanstack/svelte-query";
	import { api, errorText } from "@lib/api";
	import { toast } from "@lib/toast";
	import type { ConnectedApp } from "@lib/types";
	import Dialog from "@components/modals/Dialog.svelte";
	import ConnectedAppRow from "./ConnectedAppRow.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	let {
		apps,
		path,
		queryKey,
		paused = false,
		confirmBody = i18n.connected_app_disconnect_body(),
	}: {
		apps: ConnectedApp[];
		// The collection an app is deleted from, and the query that lists it.
		path: string;
		queryKey: readonly unknown[];
		paused?: boolean;
		confirmBody?: string;
	} = $props();

	const qc = useQueryClient();
	let leaving = $state<ConnectedApp | null>(null);

	const disconnect = createMutation<null, Error, number>(() => ({
		mutationFn: (id) => api<null>(`${path}/${id}`, { method: "DELETE" }),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey });
			toast.ok(i18n.connected_app_disconnected());
		},
		onError: (err) => toast.err(errorText(err)),
	}));
</script>

<ul class="max-h-[26rem] divide-y divide-border overflow-y-auto">
	{#each apps as app (app.id)}
		<ConnectedAppRow
			{app}
			{paused}
			disconnecting={disconnect.isPending}
			onDisconnect={() => (leaving = app)}
		/>
	{/each}
</ul>

<Dialog
	open={leaving !== null}
	title={i18n.connected_app_disconnect_title({ host: leaving?.client_host ?? "" })}
	body={confirmBody}
	onClose={() => (leaving = null)}
	actions={[
		{ label: i18n.common_cancel(), variant: "ghost", autofocus: true },
		{
			label: i18n.connected_app_disconnect(),
			variant: "danger",
			onClick: () => leaving && disconnect.mutate(leaving.id),
		},
	]}
/>
