<script lang="ts">
	import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
	import { Bot, Clipboard, Lock } from "@lucide/svelte";
	import { twMerge } from "tailwind-merge";
	import { api, errorText } from "@lib/api";
	import { auth } from "@lib/auth.svelte";
	import { toast } from "@lib/toast";
	import type { ConnectedApp, User, UserAssistants } from "@lib/types";
	import Button from "@components/shared/Button.svelte";
	import ConnectedAppList from "@components/shared/ConnectedAppList.svelte";
	import SkeletonList from "@components/shared/SkeletonList.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	let { assistants }: { assistants: UserAssistants } = $props();

	const qc = useQueryClient();
	const queryKey = ["auth", "me", "connected-apps"];

	const apps = createQuery<ConnectedApp[]>(() => ({
		queryKey,
		queryFn: () => api<ConnectedApp[]>("/account/connected-apps"),
	}));

	const save = createMutation<User, Error, boolean>(() => ({
		mutationFn: (assistant_writes) => api<User>("/auth/me", { method: "PATCH", body: { assistant_writes } }),
		onSuccess: (user) => {
			auth.user = user;
			qc.invalidateQueries({ queryKey: ["auth", "me"], exact: true });
		},
		onError: (err) => toast.err(errorText(err)),
	}));

	// What applies, not the user's own choice: the server's refusal shows as off.
	let on = $derived(assistants.server_writes && (save.isPending ? save.variables : assistants.writes));

	async function copyAddress(address: string) {
		try {
			await navigator.clipboard.writeText(address);
			toast.ok(i18n.common_copied());
		} catch {
			toast.err(i18n.common_clipboard_unavailable());
		}
	}
</script>

<section class="overflow-hidden rounded-lg border border-border bg-bg-elevated">
	<header class="border-b border-border px-5 py-3.5">
		<h3 class="text-base font-semibold text-fg">{i18n.assistants_title()}</h3>
		<p class="mt-0.5 text-xs text-fg-muted">{i18n.assistants_help()}</p>
	</header>

	<div class="flex items-center justify-between gap-4 border-b border-border px-5 py-3">
		<div class="min-w-0">
			<p class="text-sm font-medium text-fg">{i18n.assistants_writes()}</p>
			{#if assistants.server_writes}
				<p class="mt-0.5 text-xs text-fg-muted">{i18n.assistants_writes_help()}</p>
			{:else}
				<p class="mt-0.5 flex gap-1.5 text-xs text-fg-muted">
					<Lock size={13} class="mt-0.5 shrink-0 text-status-wanted" aria-hidden="true" />
					{i18n.assistants_server_off()}
				</p>
			{/if}
		</div>
		<Button
			variant="ghost"
			size="icon"
			class="shrink-0"
			type="button"
			role="switch"
			aria-checked={on}
			aria-label={i18n.assistants_writes()}
			disabled={!assistants.server_writes || save.isPending}
			onclick={() => save.mutate(!assistants.writes)}
		>
			<span
				class={twMerge(
					"relative h-[18px] w-[30px] rounded-full border transition",
					on ? "border-status-available/50 bg-status-available/20" : "border-border-strong bg-surface-2",
				)}
				aria-hidden="true"
			>
				<span
					class={twMerge(
						"absolute top-[2px] h-3 w-3 rounded-full transition-all",
						on ? "left-[14px] bg-status-available" : "left-[2px] bg-fg-subtle",
					)}
				></span>
			</span>
		</Button>
	</div>

	{#if assistants.address}
		{const address = $derived(assistants.address)}
		<div class="flex items-center gap-3 border-b border-border py-1 pl-5 pr-3">
			<span class="shrink-0 text-xs text-fg-subtle">{i18n.account_app_address()}</span>
			<code class="min-w-0 flex-1 font-mono text-[13px] text-fg [overflow-wrap:anywhere]">{address}</code>
			<Button
				variant="ghost"
				size="icon"
				class="shrink-0"
				type="button"
				aria-label={i18n.assistants_copy_address()}
				onclick={() => copyAddress(address)}
			>
				<Clipboard size={16} aria-hidden="true" />
			</Button>
		</div>
	{/if}

	{#if apps.isPending}
		<SkeletonList variant="divided" count={2} />
	{:else if apps.isError}
		<p class="px-5 py-6 text-sm text-status-failed">
			{i18n.err_load_failed_detail({ reason: errorText(apps.error) })}
		</p>
	{:else if apps.data.length === 0}
		<div class="flex items-center gap-2 px-5 py-6 text-sm text-fg-muted">
			<Bot size={16} class="shrink-0" aria-hidden="true" />
			<span>{assistants.address ? i18n.assistants_none() : i18n.connected_apps_none()}</span>
		</div>
	{:else}
		<h4 class="px-5 pb-0.5 pt-3.5 text-xs font-semibold text-fg-subtle">{i18n.connected_apps()}</h4>
		<ConnectedAppList apps={apps.data} path="/account/connected-apps" {queryKey} paused={!on} />
	{/if}
</section>
