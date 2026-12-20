<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import { onMount } from "svelte";
	import { createMutation, createQuery } from "@tanstack/svelte-query";
	import { createForm } from "@tanstack/svelte-form";
	import * as v from "valibot";
	import {
		fetchAuthConfig,
		fetchInvitePrefill,
		postRegister,
		type AuthConfig,
		type RegisterInput,
	} from "@lib/auth_api";
	import { errorText } from "@lib/api";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import { documentTitle } from "@lib/page-title.svelte";
	import { email as emailSchema, password as passwordSchema } from "@lib/schemas";
	import TextField from "@components/forms/TextField.svelte";
	import AuthCard from "@components/auth/AuthCard.svelte";

	let token = $state("");
	let emailLocked = $state(false);
	let prefillError = $state("");

	onMount(async () => {
		const q = new URLSearchParams(window.location.search);
		const t = q.get("token") ?? "";
		token = t;
		if (t) {
			try {
				const inv = await fetchInvitePrefill(t);
				if (inv.email) {
					emailLocked = inv.email_locked;
					form.setFieldValue("email", inv.email);
				}
			} catch (err) {
				prefillError =
					errorText(err, i18n.auth_invite_invalid());
			}
		}
	});

	const cfg = createQuery<AuthConfig>(() => ({
		queryKey: ["auth", "config"],
		queryFn: fetchAuthConfig,
		staleTime: Infinity,
	}));

	let errorMsg = $state("");

	const register = createMutation<null, Error, RegisterInput>(() => ({
		mutationFn: postRegister,
		onSuccess: () => {
			window.location.assign("/");
		},
		onError: (err) => {
			errorMsg = errorText(err, i18n.auth_register_failed());
		},
	}));

	const form = createForm(() => ({
		defaultValues: {
			email: "",
			password: "",
			confirm: "",
			display_name: "",
		},
		validators: {
			onChange: v.pipe(
				v.object({
					email: emailSchema,
					password: passwordSchema,
					confirm: v.string(),
					display_name: v.string(),
				}),
				v.forward(
					v.check(
						(input) => input.password === input.confirm,
						i18n.validation_passwords_mismatch(),
					),
					["confirm"],
				),
			),
		},
		onSubmit: ({ value }) => {
			errorMsg = "";
			register.mutate({
				email: value.email,
				password: value.password,
				confirm: value.confirm,
				display_name: value.display_name || undefined,
				token: token || undefined,
			});
		},
	}));

	let mode = $derived(cfg.data?.registration_mode ?? "open");
	let blocked = $derived(mode === "disabled");
	let needsInvite = $derived(mode === "invite" && !token);
	let title = $derived(
		token ? i18n.auth_accept_invite_title() : i18n.auth_register_title(),
	);
	let subtitle = i18n.auth_register_subtitle();

	$effect(() => documentTitle.claim("/register", [i18n.auth_register_page_title()]));
</script>

<AuthCard {title} {subtitle} eyebrow="Streamline">
	{#if blocked}
		<p
			role="alert"
			class="rounded-md border border-status-failed/40 bg-status-failed/10 px-3 py-2 text-sm text-status-failed"
		>
			{i18n.auth_registration_disabled()}
		</p>
	{:else if needsInvite}
		<p
			role="alert"
			class="rounded-md border border-status-wanted/40 bg-status-wanted/10 px-3 py-2 text-sm text-status-wanted"
		>
			{i18n.auth_invite_required()}
		</p>
	{:else}
		{#if prefillError}
			<p
				role="alert"
				class="mb-4 rounded-md border border-status-failed/40 bg-status-failed/10 px-3 py-2 text-sm text-status-failed"
			>
				{prefillError}
			</p>
		{/if}
		{#if errorMsg}
			<p
				role="alert"
				class="mb-4 rounded-md border border-status-failed/40 bg-status-failed/10 px-3 py-2 text-sm text-status-failed"
			>
				{errorMsg}
			</p>
		{/if}

		<form
			class="space-y-4"
			onsubmit={(e) => {
				e.preventDefault();
				form.handleSubmit();
			}}
		>
			<form.Field name="email">
				{#snippet children(field)}
					<TextField
						{field}
						label={i18n.field_email()}
						type="email"
						autocomplete="username"
						readonly={emailLocked}
					/>
				{/snippet}
			</form.Field>
			<form.Field name="display_name">
				{#snippet children(field)}
					<TextField
						{field}
						label={i18n.field_display_name_optional()}
						autocomplete="nickname"
					/>
				{/snippet}
			</form.Field>
			<form.Field name="password">
				{#snippet children(field)}
					<TextField
						{field}
						label={i18n.field_password()}
						type="password"
						autocomplete="new-password"
						help={i18n.auth_password_help()}
					/>
				{/snippet}
			</form.Field>
			<form.Field name="confirm">
				{#snippet children(field)}
					<TextField
						{field}
						label={i18n.field_confirm_password()}
						type="password"
						autocomplete="new-password"
					/>
				{/snippet}
			</form.Field>
			<Button
				class="h-11 w-full"
				type="submit"
				disabled={!form.state.canSubmit || register.isPending}
			>
				{register.isPending ? i18n.auth_creating_account() : i18n.auth_create_account()}
			</Button>
		</form>
	{/if}

	{#snippet footer()}
		{i18n.auth_have_account()}
		<a
			href="/login"
			class="touch-hit inline-block cursor-pointer rounded font-medium text-accent hover:text-accent-hover hover:underline focus-visible:outline-2 focus-visible:outline-accent focus-visible:outline-offset-2"
		>
			{i18n.auth_sign_in()}
		</a>
	{/snippet}
</AuthCard>
