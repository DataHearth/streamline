<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import type { Snippet } from "svelte";
	import { createMutation } from "@tanstack/svelte-query";
	import {
		ChevronRight,
		CircleCheck,
		CircleX,
		Plug,
		TriangleAlert,
	} from "@lucide/svelte";
	import SaveWarningPanel from "./SaveWarningPanel.svelte";
	import SaveWarningSheet from "./SaveWarningSheet.svelte";
	import { api, errorText } from "@lib/api";
	import { twMerge } from "tailwind-merge";
	import { saveWarningTitle } from "@lib/save-warning";
	import type {
		DownloadClientSaveWarning,
		DownloadClientTestResult,
	} from "@lib/types";
	import { createMediaQuery, FROM_MD } from "@lib/viewport.svelte";
	import { toast } from "@lib/toast";
	import { m as i18n } from "@lib/paraglide/messages.js";

	type Props = {
		endpoint: string;
		label?: string;
		size?: "sm" | "md";
		// "block" is the touch form's layout: a full-width button with the failure
		// reason rendered underneath it. "card" is a config card's footer: the
		// reason goes to a toast and only a verdict badge stays behind, sharing
		// the button's own row. A result panel under the button cost the card a
		// permanent empty reservation or a shove of the grid below it, and a badge
		// up among the card's status pills wrapped that row onto a second line —
		// the row is the one place in the card with spare width. The inline
		// variant puts the reason in a title attribute, which a touch device has
		// no way to show.
		variant?: "inline" | "block" | "card";
		// card only: the row's trailing controls (edit / delete). Passed in so the
		// component owns the whole footer.
		trailing?: Snippet;
		// When set, the connection test POSTs these values instead of hitting a
		// saved row — used by the create form to probe a draft. Read lazily so
		// the latest form state is sent at click time.
		body?: () => unknown;
		// A warning an earlier test of the same client came back with, shown
		// until the test runs again here.
		initialWarning?: DownloadClientSaveWarning | null;
		// card only: opens the warning in the client's form, from md up. Below
		// md the bottom sheet shows it over the list.
		onWarningDetails?: (warning: DownloadClientSaveWarning) => void;
	};

	let {
		endpoint,
		label = i18n.common_test_connection(),
		size = "sm",
		variant = "inline",
		trailing,
		body,
		initialWarning = null,
		onWarningDetails,
	}: Props = $props();

	const fromMd = createMediaQuery(FROM_MD);
	let sheetOpen = $state(false);

	// Only a download client's test answers a body; the others are empty.
	const test = createMutation<DownloadClientTestResult | null, Error, void>(() => ({
		mutationFn: () =>
			api<DownloadClientTestResult | null>(endpoint, {
				method: "POST",
				body: body?.(),
			}),
		onSuccess: (result) => {
			if (variant !== "card") return;
			const found = result?.warning;
			if (!found) {
				toast.ok(i18n.test_connection_ok());
				return;
			}
			toast.warn(saveWarningTitle(found), {
				// Long enough to read it and reach the button.
				duration: 10_000,
				actionButtonStyle: `background:hsl(46 87% 65%);color:var(--bg-deep);${fromMd() ? "" : "height:44px"}`,
				action: {
					label: i18n.common_details(),
					onClick: () => {
						if (fromMd()) onWarningDetails?.(found);
						else sheetOpen = true;
					},
				},
			});
		},
		onError: (e) => {
			// The upstream status only ever appears in this message, so it is the
			// toast's body rather than a generic failure line.
			if (variant === "card") toast.err(errorText(e));
		},
	}));

	const warning = $derived(
		test.isIdle ? initialWarning : (test.data?.warning ?? null),
	);

	const sizing = $derived(
		size === "md" ? "h-9 px-3 text-sm" : "h-8 px-2.5 text-xs",
	);
</script>

{#if variant === "card"}
	<div class="@container mt-1 border-t border-border pt-3">
		<div class="flex items-center gap-2 @max-[22rem]:flex-wrap">
			<Button
				variant="secondary"
				class="min-w-0 flex-1 gap-1 px-1"
				type="button"
				disabled={test.isPending}
				onclick={() => test.mutate()}
			
			>
				<Plug size={13} aria-hidden="true" />
				{test.isPending ? i18n.common_testing() : label}
			</Button>
			{#if test.isSuccess || test.isError}
				<!-- Too narrow a card has no room for it beside the button's label. -->
				<div class="flex shrink-0 @max-[22rem]:order-last @max-[22rem]:w-full">
					<span
						class={twMerge(
							"inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide",
							test.isError
								? "bg-status-failed/10 text-status-failed"
								: warning
									? "bg-status-wanted/10 text-status-wanted"
									: "bg-status-available/10 text-status-available",
						)}
						title={test.isError ? errorText(test.error) : undefined}
					>
						{#if test.isError}
							<CircleX size={11} aria-hidden="true" />
							{i18n.conn_badge_failed()}
						{:else if warning}
							<TriangleAlert size={11} aria-hidden="true" />
							{i18n.save_warning_badge()}
						{:else}
							<CircleCheck size={11} aria-hidden="true" />
							{i18n.conn_badge_ok()}
						{/if}
					</span>
				</div>
			{/if}
			{@render trailing?.()}
		</div>
	</div>
{:else if variant === "block"}
	<div>
		<button
			type="button"
			disabled={test.isPending}
			onclick={() => test.mutate()}
			class="inline-flex h-11 w-full items-center justify-center gap-2 rounded-lg border border-border-strong text-sm font-medium text-fg-muted transition active:bg-bg-hover disabled:cursor-progress disabled:opacity-60"
		>
			<Plug size={15} aria-hidden="true" />
			{test.isPending ? i18n.common_testing() : label}
		</button>
		{#if warning && fromMd()}
			<div class="mt-2.5"><SaveWarningPanel {warning} /></div>
		{:else if warning}
			<button
				type="button"
				aria-haspopup="dialog"
				onclick={() => (sheetOpen = true)}
				class="mt-2.5 flex min-h-11 w-full items-center gap-2.5 rounded-lg border border-status-wanted/35 bg-status-wanted/[0.07] px-3 py-2 text-left text-[12.5px] text-status-wanted transition active:bg-status-wanted/15"
			>
				<TriangleAlert size={14} class="shrink-0" aria-hidden="true" />
				<span class="min-w-0 flex-1 font-medium">{i18n.save_warning_line()}</span>
				<span class="inline-flex shrink-0 items-center gap-0.5 font-semibold">
					{i18n.common_details()}
					<ChevronRight size={14} aria-hidden="true" />
				</span>
			</button>
		{:else if test.isSuccess}
			<div
				class="mt-2.5 flex gap-2.5 rounded-lg border border-status-available/35 bg-status-available/[0.07] px-3 py-2.5 text-status-available"
			>
				<CircleCheck size={14} class="mt-0.5 shrink-0" aria-hidden="true" />
				<p class="text-[12.5px] font-medium">{i18n.test_connection_ok()}</p>
			</div>
		{:else if test.isError}
			<div
				class="mt-2.5 flex gap-2.5 rounded-lg border border-status-failed/35 bg-status-failed/[0.07] px-3 py-2.5 text-status-failed"
			>
				<TriangleAlert size={14} class="mt-0.5 shrink-0" aria-hidden="true" />
				<div class="min-w-0">
					<p class="text-[12.5px] font-semibold">
						{i18n.test_connection_failed()}
					</p>
					<p
						class="mt-1 break-words text-[11.5px] leading-relaxed text-status-failed/80"
					>
						{errorText(test.error)}
					</p>
				</div>
			</div>
		{/if}
	</div>
{:else}
	{#if warning}
		<!-- A row of its own in the footer, above the buttons. -->
		<div class="order-first mb-1.5 w-full"><SaveWarningPanel {warning} /></div>
	{/if}
	<div class="flex items-center gap-2 sm:mr-auto">
	<button
		type="button"
		disabled={test.isPending}
		onclick={() => test.mutate()}
		class="inline-flex items-center gap-1.5 rounded-md border border-border bg-bg-base font-medium text-fg-muted transition hover:border-border-strong hover:text-fg disabled:cursor-progress disabled:opacity-60 {sizing}"
	>
		<Plug size={size === "md" ? 14 : 12} aria-hidden="true" />
		{test.isPending ? i18n.common_testing() : label}
	</button>

	{#if warning}
		<span
			class="inline-flex items-center gap-1 text-xs font-medium text-status-wanted"
		>
			<TriangleAlert size={12} aria-hidden="true" />
			{i18n.save_warning_check()}
		</span>
	{:else if test.isSuccess}
		<span
			class="inline-flex items-center gap-1 text-xs font-medium text-status-available"
		>
			<CircleCheck size={12} aria-hidden="true" />
			{i18n.common_ok()}
		</span>
	{:else if test.isError}
		<span
			class="inline-flex items-center gap-1 text-xs font-medium text-status-failed"
			title={errorText(test.error)}
		>
			<CircleX size={12} aria-hidden="true" />
			{i18n.status_failed()}
		</span>
	{/if}
</div>
{/if}

{#if warning && sheetOpen}
	<SaveWarningSheet {warning} onClose={() => (sheetOpen = false)} />
{/if}
