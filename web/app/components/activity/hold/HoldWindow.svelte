<script lang="ts">
	import { Check, CircleAlert } from "@lucide/svelte";
	import Button from "@components/shared/Button.svelte";
	import { entryHeading } from "@lib/activity-touch";
	import { errorText } from "@lib/api";
	import { holdFindings } from "@lib/hold-findings";
	import { holdRechecks, holdUnlocated, resolveHold } from "@lib/hold-resolve";
	import type { QueueEntry } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import Banner from "./Banner.svelte";
	import Finding from "./Finding.svelte";
	import HoldLayer from "./HoldLayer.svelte";
	import RefuseDialog from "./RefuseDialog.svelte";

	// A held download with nothing to place: what was found, and what to do about
	// it. An album and a discography have their page
	// (routes/activity/held/[id].svelte).
	let { item, onClose }: { item: QueueEntry | null; onClose: () => void } = $props();

	// Kept while the window plays its way out.
	let shown = $state.raw<QueueEntry | null>(null);
	$effect(() => {
		if (item) shown = item;
	});

	// Refusing takes the window's place, one layer at a time.
	let step = $state<"review" | "refuse">("review");
	$effect(() => {
		void item?.id;
		step = "review";
	});

	const lost = $derived(!!shown && holdUnlocated(shown));
	const findings = $derived(shown && !lost ? holdFindings(shown) : null);
	const place = $derived((shown?.hold_reasons ?? []).find((r) => r.check === "location"));

	const resolve = resolveHold(
		() => shown?.id ?? 0,
		() => onClose(),
	);
	// A failure said about another download is not this one's.
	$effect(() => {
		void item?.id;
		resolve.reset();
	});

	const canImport = $derived(!!shown && !shown.hold_reasons?.every((r) => r.check === "metadata"));
	const importable = $derived(!lost && canImport);
	const canRecheck = $derived(!!shown && holdRechecks(shown));
</script>

{#if shown}
	<HoldLayer open={!!item && step === "review"} title={i18n.hold_title()} subtitle={entryHeading(shown)} {onClose}>
		{#if resolve.isError}
			<Banner failed title={i18n.hold_failed()} body={errorText(resolve.error)} />
		{/if}
		{#if lost}
			<div class="flex flex-col gap-3.5">
				{@render heading(i18n.hold_lost())}
				<p class="text-sm text-fg-muted">{i18n.hold_lost_body()}</p>
				<dl class="flex flex-col gap-3 rounded-lg border border-border bg-bg-base p-4">
					<div>
						<dt class="text-[13px] text-fg-subtle">{i18n.hold_location_expected()}</dt>
						<dd class="font-mono text-[13px] text-fg [overflow-wrap:anywhere]">{place?.expected}</dd>
					</div>
					<div>
						<dt class="text-[13px] text-fg-subtle">{i18n.hold_location_actual()}</dt>
						<dd class="font-mono text-[13px] text-fg [overflow-wrap:anywhere]">
							{place?.actual || i18n.hold_location_unreported()}
						</dd>
					</div>
				</dl>
				<p class="text-sm text-fg-muted">{i18n.hold_lost_fix()}</p>
			</div>
		{:else if findings}
			<div class="flex flex-col gap-3.5">
				{@render heading(findings.title, findings.ok)}
				{#if findings.body}<p class="text-sm text-fg-muted">{findings.body}</p>{/if}
				{#if findings.file}
					<p class="font-mono text-[13px] text-fg [overflow-wrap:anywhere]">{findings.file}</p>
				{/if}
				{#if findings.rows.length > 0}
					<ul class="max-h-80 overflow-y-auto rounded-lg border border-border bg-bg-base px-4 py-1">
						{#each findings.rows as r (r.label + r.expected + r.actual)}<Finding {...r} />{/each}
					</ul>
				{/if}
				{#if findings.fine}
					<p class="flex min-h-10 items-center gap-2 text-sm font-medium text-fg">
						<Check size={18} class="shrink-0 text-status-available" aria-hidden="true" />
						{findings.fine}
					</p>
				{/if}
				{#if findings.note}<p class="text-sm text-fg-muted">{findings.note}</p>{/if}
			</div>
		{/if}

		{#snippet footer(stacked: boolean)}
			{#if stacked}
				{@render importButton()}
				{@render recheckButton()}
				{@render refuseButton()}
			{:else}
				{@render refuseButton()}
				{@render recheckButton()}
				{@render importButton()}
			{/if}
		{/snippet}
	</HoldLayer>

	<RefuseDialog
		open={!!item && step === "refuse"}
		item={shown}
		busy={resolve.isPending}
		onRefuse={(action) => resolve.mutate({ action }, { onError: () => (step = "review") })}
		onClose={() => (step = "review")}
	/>
{/if}

{#snippet heading(text: string, ok = false)}
	<h3 class={["flex items-center gap-2 text-base font-semibold", ok ? "text-status-available" : "text-status-wanted"]}>
		{#if ok}
			<Check size={18} class="shrink-0" aria-hidden="true" />
		{:else}
			<CircleAlert size={18} class="shrink-0" aria-hidden="true" />
		{/if}
		{text}
	</h3>
{/snippet}
{#snippet refuseButton()}
	<Button
		variant="ghost"
		class="px-3 text-status-failed hover:bg-status-failed/10 hover:text-status-failed md:-ml-3 md:mr-auto"
		disabled={resolve.isPending}
		onclick={() => (step = "refuse")}
	>
		{i18n.hold_refuse_short()}
	</Button>
{/snippet}
{#snippet recheckButton()}
	{#if canRecheck}
		<Button
			variant={importable ? "ghost" : "primary"}
			class={importable && "max-md:border-border-strong max-md:bg-surface"}
			disabled={resolve.isPending}
			onclick={() => resolve.mutate({ action: "reverify" })}
		>
			{i18n.hold_reverify()}
		</Button>
	{/if}
{/snippet}
{#snippet importButton()}
	{#if importable}
		<Button
			disabled={resolve.isPending}
			onclick={() => resolve.mutate({ action: "import", started: shown ? entryHeading(shown) : undefined })}
		>
			{findings?.ok ? i18n.hold_import() : i18n.hold_import_anyway()}
		</Button>
	{:else if lost}
		<Button variant="secondary" onclick={onClose}>{i18n.common_close()}</Button>
	{/if}
{/snippet}
