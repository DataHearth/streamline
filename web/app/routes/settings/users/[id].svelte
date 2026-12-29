<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import { createQuery } from "@tanstack/svelte-query";
	import { params } from "@roxi/routify";
	import { onMount } from "svelte";
	import { ArrowLeft } from "@lucide/svelte";
	import { api, errorText } from "@lib/api";
	import { auth } from "@lib/auth.svelte";
	import { requireAdmin } from "@lib/guards";
	import { userExtensionsKey, userExtensionsPath, type ExtensionUserCard } from "@lib/extensions";
	import type { UserDetail } from "@lib/types";
	import UserHero from "@components/users/UserHero.svelte";
	import UserDetailHeader from "@components/users/UserDetailHeader.svelte";
	import UserDangerActions from "@components/users/UserDangerActions.svelte";
	import UserSessionsCard from "@components/users/UserSessionsCard.svelte";
	import UserAPIKeysCard from "@components/users/UserAPIKeysCard.svelte";
	import UserConnectedAppsCard from "@components/users/UserConnectedAppsCard.svelte";
	import UserExtensionCard from "@components/users/UserExtensionCard.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	let routeParams = $state<Record<string, string>>({});
	onMount(() => {
		const unsub = params.subscribe((p) => (routeParams = p));
		return unsub;
	});

	$effect(() => {
		if (!auth.loading) requireAdmin();
	});

	const userId = $derived(Number(routeParams.id));

	const detail = createQuery<UserDetail>(() => ({
		queryKey: ["user", userId],
		queryFn: () => api<UserDetail>(`/users/${userId}`),
		enabled:
			Number.isFinite(userId) &&
			userId > 0 &&
			!auth.loading &&
			auth.user?.role === "admin",
	}));

	const extensionCards = createQuery<ExtensionUserCard[]>(() => ({
		queryKey: userExtensionsKey(userId),
		queryFn: () => api<ExtensionUserCard[]>(userExtensionsPath(userId)),
		enabled:
			Number.isFinite(userId) &&
			userId > 0 &&
			!auth.loading &&
			auth.user?.role === "admin",
	}));

	let target = $derived(detail.data?.user);
	let isSelf = $derived(target?.id === auth.user?.id);
</script>

<div class="mx-auto w-full max-w-5xl px-4 py-6 md:px-8 md:py-7">
	<Button
		variant="secondary"
		size="sm"
		href="/settings/users"
	>
		<ArrowLeft class="h-3.5 w-3.5" aria-hidden="true" />
		{i18n.users_back()}
	</Button>

	{#if detail.isPending}
		<div class="mt-6 py-16 text-center text-sm text-fg-subtle">
			{i18n.common_loading_user()}
		</div>
	{:else if detail.isError}
		<div
			class="mt-6 rounded-lg border border-dashed border-status-failed/40 bg-status-failed/5 py-12 text-center"
		>
			<p class="text-sm font-semibold text-status-failed">
				{i18n.users_load_failed()}
			</p>
			<p class="mt-1 text-xs text-fg-subtle">
				{errorText(detail.error, i18n.common_unknown_error())}
			</p>
		</div>
	{:else if target && detail.data}
		<div class="mt-4">
			<UserHero
				user={target}
				apiKeys={detail.data.api_keys}
				sessions={detail.data.sessions}
			/>
		</div>

		{@render section(i18n.account_section_identity(), i18n.users_identity_desc())}
		<div class="grid items-start gap-5">
			<UserDetailHeader user={target} />
		</div>

		{#if extensionCards.isError}
			{@render section(i18n.extensions_user_section_title(), i18n.extensions_user_section_desc())}
			<p class="text-sm text-status-failed">
				{i18n.extensions_user_load_failed({ message: errorText(extensionCards.error, i18n.common_unknown_error()) })}
			</p>
		{:else if extensionCards.data?.length}
			{@render section(i18n.extensions_user_section_title(), i18n.extensions_user_section_desc())}
			<div class="grid grid-cols-1 items-start gap-5">
				{#each extensionCards.data as card (`${card.extension}/${card.card}`)}
					<UserExtensionCard userId={target.id} {card} />
				{/each}
			</div>
		{/if}
		{@render section(
			i18n.account_section_devices(),
			i18n.users_devices_desc(),
		)}
		<div class="grid grid-cols-1 items-start gap-5 md:grid-cols-2">
			<UserAPIKeysCard
				userId={target.id}
				apiKeys={detail.data.api_keys}
			/>
			<UserConnectedAppsCard
				userId={target.id}
				apps={detail.data.connected_apps}
			/>
			<div class="md:col-span-2">
				<UserSessionsCard
					userId={target.id}
					sessions={detail.data.sessions}
				/>
			</div>
		</div>

		{@render section(
			i18n.account_section_danger(),
			i18n.users_danger_desc(),
			true,
		)}
		<UserDangerActions user={target} {isSelf} />
	{/if}
</div>

{#snippet section(title: string, subtitle: string, danger = false)}
	<header class="mb-4 mt-10 flex items-baseline gap-3">
		<h2
			class="text-[11px] font-semibold uppercase tracking-[0.14em] {danger
				? 'text-status-failed'
				: 'text-fg-subtle'}"
		>
			{title}
		</h2>
		<span class="h-px flex-1 bg-border" aria-hidden="true"></span>
		<p class="text-xs text-fg-subtle">{subtitle}</p>
	</header>
{/snippet}
