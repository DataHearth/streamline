<script lang="ts">
	import { createMutation } from "@tanstack/svelte-query";
	import { ShieldAlert, RotateCcw } from "@lucide/svelte";
	import { api, errorText } from "@lib/api";
	import { auth } from "@lib/auth.svelte";
	import { toast } from "@lib/toast";
	import Dialog from "@components/modals/Dialog.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import { parts } from "@lib/message-parts";

	// "rotate" is the literal word to type, so it stays as is in every language.
	const typeToConfirm = parts(i18n.jwt_type_to_confirm, ["word"]);

	type RotateResult = { token?: string; pending?: boolean };

	const rotate = createMutation<RotateResult, Error, void>(() => ({
		mutationFn: () =>
			api<RotateResult>("/auth/jwt/rotate", { method: "POST" }),
		onSuccess: (resp) => {
			// A read-only instance applied nothing yet: it hands the secret
			// over to copy into the config first, on the page built for that.
			if (resp.pending) {
				window.location.href = "/settings/auth";
				return;
			}
			toast.ok(i18n.jwt_rotated_signing_out());
			window.location.href = "/login";
		},
		onError: (err) => {
			toast.err(errorText(err));
			open = false;
		},
	}));

	let open = $state(false);
	let typed = $state("");
	// Reset the type-to-confirm input each time the dialog opens.
	$effect(() => {
		if (open) typed = "";
	});
	let canRotate = $derived(typed === "rotate" && !rotate.isPending);

	let isAdmin = $derived(auth.user?.role === "admin");
</script>

{#if isAdmin}
	<section
		class="overflow-hidden rounded-lg border border-status-failed/40 bg-status-failed/5"
	>
		<div
			class="flex flex-col gap-4 p-6 md:flex-row md:items-center md:justify-between"
		>
			<div class="flex items-start gap-3.5">
				<span
					class="grid h-10 w-10 shrink-0 place-items-center rounded-md bg-status-failed/12 text-status-failed"
					aria-hidden="true"
				>
					<ShieldAlert size={20} />
				</span>
				<div>
					<h3 class="text-base font-semibold text-fg">
						{i18n.account_rotate_key_long()}
					</h3>
					<p class="mt-1 max-w-xl text-sm text-fg-muted">
						{i18n.jwt_rotate_help()}
					</p>
				</div>
			</div>
			<button
				type="button"
				disabled={rotate.isPending}
				onclick={() => (open = true)}
				class="inline-flex h-10 shrink-0 items-center gap-2 rounded-md border border-status-failed/40 bg-status-failed/10 px-4 text-sm font-semibold text-status-failed transition hover:bg-status-failed/20 disabled:cursor-not-allowed disabled:opacity-60"
			>
				<RotateCcw size={14} aria-hidden="true" />
				{rotate.isPending ? i18n.auth_rotating() : i18n.action_rotate_key_ellipsis()}
			</button>
		</div>
	</section>

	<Dialog
		{open}
		title={i18n.account_rotate_key_confirm()}
		onClose={() => {
			if (!rotate.isPending) open = false;
		}}
		actions={[
			{ label: i18n.common_cancel(), variant: "ghost" },
			{
				label: i18n.account_rotate_key(),
				variant: "danger",
				dismiss: false,
				disabled: !canRotate,
				pending: rotate.isPending,
				onClick: () => rotate.mutate(),
			},
		]}
	>
		<p class="text-sm leading-relaxed text-fg-muted">
			{i18n.jwt_rotate_confirm_help()}
		</p>
		<!-- biome-ignore lint/a11y/noLabelWithoutControl: its text is inside an {#each}, which Biome does not read -->
		<label class="mt-4 block">
			<span class="mb-1 block text-xs font-medium text-fg-muted">
				{#each typeToConfirm as p}{#if p.slot === "word"}<code
							class="rounded bg-bg-deep px-1 py-0.5 font-mono text-fg">rotate</code
						>{:else}{p.text}{/if}{/each}
			</span>
			<input
				type="text"
				bind:value={typed}
				autocomplete="off"
				spellcheck="false"
				class="h-9 w-full rounded-md border border-border bg-bg px-3 font-mono text-sm text-fg placeholder:text-fg-subtle focus-visible:outline-2 focus-visible:outline-accent"
			/>
		</label>
	</Dialog>
{/if}
