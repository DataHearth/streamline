<script lang="ts">
	import { createMutation, createQuery } from "@tanstack/svelte-query";
	import { Globe, Info, ShieldExclamationPoint } from "@lucide/svelte";
	import { twMerge } from "tailwind-merge";
	import { ApiError, api, errorText } from "@lib/api";
	import { documentTitle } from "@lib/page-title.svelte";
	import type { ApiKeyScope, OAuthConsent, User } from "@lib/types";
	import AuthCard from "@components/auth/AuthCard.svelte";
	import Button from "@components/shared/Button.svelte";
	import Skeleton from "@components/shared/Skeleton.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	const PARAMS = [
		"client_id",
		"redirect_uri",
		"response_type",
		"state",
		"code_challenge",
		"code_challenge_method",
		"resource",
	];

	// Read once: what the user is shown and what Approve sends are the same
	// values, even when the URL repeats a parameter.
	const query = new URLSearchParams(window.location.search);
	const request = Object.fromEntries(
		PARAMS.filter((p) => query.has(p)).map((p) => [p, query.get(p) ?? ""]),
	);

	type Decision = { approve: boolean; scope: ApiKeyScope };

	const me = createQuery<User>(() => ({
		queryKey: ["auth", "me"],
		queryFn: () => api<User>("/auth/me"),
	}));
	const consent = createQuery<OAuthConsent>(() => ({
		queryKey: ["oauth", "consent", request],
		queryFn: () => api<OAuthConsent>(`/oauth/consent?${new URLSearchParams(request)}`),
		// Every read makes the server fetch the app's own page.
		refetchOnWindowFocus: false,
		retry: false,
	}));

	// Replaces this page, so Back from the app does not land on a spent request.
	const leave = (to: string) => window.location.replace(to);

	const decide = createMutation<{ redirect_to: string }, Error, Decision>(() => ({
		mutationFn: (decision) =>
			api<{ redirect_to: string }>("/oauth/consent", {
				method: "POST",
				body: { ...request, ...decision },
			}),
		onSuccess: (r) => leave(r.redirect_to),
	}));

	let scope = $state<ApiKeyScope>("read");

	const codeOf = (err: unknown) => (err instanceof ApiError ? err.body?.code : undefined);
	let error = $derived(consent.error ?? me.error ?? decide.error);
	let code = $derived(codeOf(error));

	// The trusted network lets a browser in with no account behind it. Connecting
	// an app needs one, and api() only sends a browser nobody is signed in on.
	$effect(() => {
		if (code === "login_required")
			leave(`/login?next=${encodeURIComponent(window.location.pathname + window.location.search)}`);
	});
	$effect(() => {
		if (consent.data?.redirect_to) leave(consent.data.redirect_to);
	});

	type Refusal = { title: string; body: string; detail?: string; href: string; action: string };
	let refusal = $derived.by((): Refusal | null => {
		const home = { href: "/", action: i18n.oauth_back_to_streamline() };
		switch (code) {
			case "invalid_client":
				return { title: i18n.oauth_bad_client_title(), body: i18n.oauth_bad_client_body(), detail: request.client_id, ...home };
			case "invalid_redirect":
				return { title: i18n.oauth_bad_redirect_title(), body: i18n.oauth_bad_redirect_body(), detail: request.redirect_uri, ...home };
			case "oauth_disabled":
				return { title: i18n.oauth_off_title(), body: i18n.oauth_off_body(), ...home };
			case "connected_app_quota":
				return { title: i18n.oauth_quota_title(), body: i18n.oauth_quota_body(), href: "/account", action: i18n.oauth_open_account() };
			default:
				return null;
		}
	});

	// Both read before either is tested: a query says nothing about a field no
	// one has read yet, so the account arriving first would go unnoticed.
	let ready = $derived.by(() => {
		const app = consent.data;
		const user = me.data;
		return app && !app.redirect_to && user ? { app, user } : null;
	});
	let busy = $derived(decide.isPending || decide.isSuccess);

	$effect(() => documentTitle.claim("/oauth/authorize", [refusal?.title ?? i18n.oauth_title()]));
</script>

{#snippet option(value: ApiKeyScope, label: string, hint: string, disabled = false)}
	<label
		class={twMerge(
			"flex items-start gap-3 rounded-md border border-border px-3.5 py-3 transition",
			disabled
				? "cursor-not-allowed"
				: "cursor-pointer hover:border-border-strong has-[:checked]:border-accent has-[:checked]:bg-accent-soft",
			"has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-offset-2 has-[:focus-visible]:outline-accent",
		)}
	>
		<input
			type="radio"
			name="scope"
			{value}
			{disabled}
			bind:group={scope}
			class="mt-[3px] size-4 shrink-0 appearance-none rounded-full border border-fg-subtle outline-none checked:border-[5px] checked:border-accent checked:bg-fg-on-accent"
		/>
		<span class="min-w-0">
			<span class={twMerge("block text-sm font-semibold", disabled ? "text-fg-subtle" : "text-fg")}>{label}</span>
			<span class="block text-[13px] text-fg-muted">{hint}</span>
		</span>
	</label>
{/snippet}

{#if refusal}
	<AuthCard title={refusal.title} subtitle={refusal.body} eyebrow="Streamline">
		{#if refusal.detail}
			<code class="block break-words rounded-md bg-bg-deep px-3 py-2 text-center font-mono text-xs text-fg-muted [overflow-wrap:anywhere]"
				>{refusal.detail}</code
			>
		{/if}
		<!-- A full load: the shell reads who is signed in as it starts. -->
		<Button variant="secondary" class="mt-5 h-11 w-full" href={refusal.href} target="_self">{refusal.action}</Button>
	</AuthCard>
{:else if ready}
	{const { app, user } = $derived(ready)}
	<AuthCard title={i18n.oauth_title()} subtitle={i18n.oauth_subtitle()} eyebrow="Streamline">
		<div class="rounded-lg border border-border bg-bg-card">
			<div class="flex items-center gap-3 px-4 py-3.5">
				<div class="grid size-10 shrink-0 place-items-center rounded-md bg-bg-elevated text-fg-muted" aria-hidden="true">
					<Globe size={18} />
				</div>
				<div class="min-w-0">
					<p class="font-mono text-base font-semibold leading-tight text-fg [overflow-wrap:anywhere]">{app.client_host}</p>
					<p class="text-[13px] text-fg-muted [overflow-wrap:anywhere]">{i18n.oauth_calls_itself({ name: app.client_name })}</p>
				</div>
			</div>
			<dl class="grid gap-1.5 border-t border-border px-4 py-2.5 text-[13px]">
				<div class="flex justify-between gap-3">
					<dt class="shrink-0 text-fg-subtle">{i18n.oauth_sends_back()}</dt>
					<dd class="min-w-0 text-right font-mono text-fg [overflow-wrap:anywhere]">{app.redirect_host}</dd>
				</div>
				<div class="flex justify-between gap-3">
					<dt class="shrink-0 text-fg-subtle">{i18n.oauth_signed_in_as()}</dt>
					<dd class="min-w-0 text-right text-fg [overflow-wrap:anywhere]">{user.display_name?.trim() || user.email}</dd>
				</div>
			</dl>
		</div>

		{#if app.loopback_only}
			<p class="mt-3 flex gap-2.5 rounded-md border border-status-wanted/40 bg-status-wanted/9 px-3 py-2.5 text-[13px] text-fg-muted">
				<ShieldExclamationPoint size={16} class="mt-0.5 shrink-0 text-status-wanted" aria-hidden="true" />
				<span><b class="font-semibold text-fg">{i18n.oauth_loopback_lead()}</b> {i18n.oauth_loopback()}</span>
			</p>
		{/if}
		{#if app.server_writes && user.assistants?.writes === false}
			<p class="mt-3 flex gap-2.5 rounded-md border border-border bg-surface px-3 py-2.5 text-[13px] text-fg-muted">
				<Info size={16} class="mt-0.5 shrink-0" aria-hidden="true" />
				<span><b class="font-semibold text-fg">{i18n.oauth_user_writes_off_lead()}</b> {i18n.oauth_user_writes_off()}</span>
			</p>
		{/if}

		<form
			onsubmit={(e) => {
				e.preventDefault();
				decide.mutate({ approve: true, scope });
			}}
		>
			<fieldset class="mt-5 min-w-0" disabled={busy}>
				<legend class="mb-2 text-sm font-medium text-fg">{i18n.oauth_what_it_can_do()}</legend>
				<div class="grid gap-2">
					{@render option("read", i18n.apikey_scope_read(), i18n.oauth_scope_read_help())}
					{@render option(
						"full",
						i18n.apikey_scope_full(),
						!app.server_writes
							? i18n.assistants_server_off()
							: user.role === "request_only"
								? i18n.oauth_scope_full_help_requests()
								: i18n.oauth_scope_full_help(),
						!app.server_writes,
					)}
				</div>
			</fieldset>

			{#if decide.isError}
				<p role="alert" class="mt-3 rounded-md border border-status-failed/40 bg-status-failed/10 px-3 py-2 text-sm text-status-failed">
					{errorText(decide.error)}
				</p>
			{/if}

			<div class="mt-5 flex gap-2">
				<Button
					variant="secondary"
					class="h-11 flex-1"
					type="button"
					disabled={busy}
					onclick={() => decide.mutate({ approve: false, scope: "read" })}
				>
					{i18n.oauth_deny()}
				</Button>
				<Button class="h-11 flex-1" type="submit" disabled={busy}>{i18n.oauth_approve()}</Button>
			</div>
		</form>

		{#snippet footer()}{i18n.oauth_disconnect_later()}{/snippet}
	</AuthCard>
{:else}
	<AuthCard title={i18n.oauth_title()} subtitle={i18n.oauth_subtitle()} eyebrow="Streamline">
		{#if error && code !== "login_required"}
			<p role="alert" class="rounded-md border border-status-failed/40 bg-status-failed/10 px-3 py-2 text-sm text-status-failed">
				{errorText(error)}
			</p>
			<Button
				variant="secondary"
				class="mt-5 h-11 w-full"
				type="button"
				onclick={() => {
					me.refetch();
					consent.refetch();
				}}
			>
				{i18n.common_retry()}
			</Button>
		{:else}
			<div class="grid gap-3" aria-busy="true">
				<Skeleton h={128} round="md" />
				<Skeleton h={64} round="md" />
				<Skeleton h={64} round="md" />
			</div>
		{/if}
	</AuthCard>
{/if}
