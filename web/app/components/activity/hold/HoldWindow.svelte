<script lang="ts">
	import { createQuery } from "@tanstack/svelte-query";
	import { Check, CircleAlert, RotateCw } from "@lucide/svelte";
	import Button from "@components/shared/Button.svelte";
	import Skeleton from "@components/shared/Skeleton.svelte";
	import { entryHeading } from "@lib/activity-touch";
	import { api, errorText } from "@lib/api";
	import { holdFindings } from "@lib/hold-findings";
	import { holdOfAlbum, holdRechecks, holdUnlocated, resolveHold } from "@lib/hold-resolve";
	import { HoldReview } from "@lib/hold-review.svelte";
	import type { QueueEntry, TrackPlan } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import AlbumFindings from "./AlbumFindings.svelte";
	import Banner from "./Banner.svelte";
	import EditionCompare from "@components/music/EditionCompare.svelte";
	import Finding from "./Finding.svelte";
	import HoldLayer from "./HoldLayer.svelte";
	import RefuseDialog from "./RefuseDialog.svelte";

	// A held download with little or nothing to place: what was found, and what
	// to do about it. A music download with files to sort has its page
	// (routes/activity/held/[id].svelte).
	let { item, onClose }: { item: QueueEntry | null; onClose: () => void } = $props();

	// Kept while the window plays its way out.
	let shown = $state.raw<QueueEntry | null>(null);
	$effect(() => {
		if (item) shown = item;
	});
	const id = $derived(shown?.id ?? 0);

	// Refusing and changing edition take the window's place, one layer at a time.
	let step = $state<"review" | "refuse" | "edition">("review");
	$effect(() => {
		void item?.id;
		step = "review";
	});

	const lost = $derived(!!shown && holdUnlocated(shown));
	const album = $derived(!!shown && holdOfAlbum(shown) && !lost);
	const findings = $derived(shown && !album && !lost ? holdFindings(shown) : null);
	const place = $derived((shown?.hold_reasons ?? []).find((r) => r.check === "location"));
	const asked = $derived(
		new Set((shown?.hold_reasons ?? []).filter((r) => r.check === "track").map((r) => r.file)),
	);

	const plan = createQuery<TrackPlan>(() => ({
		queryKey: ["hold-plan", id, "tracks"],
		queryFn: () => api<TrackPlan>(`/downloads/${id}/track-plan`),
		enabled: !!item && album,
		retry: false,
		gcTime: 0,
		staleTime: Number.POSITIVE_INFINITY,
		refetchOnWindowFocus: false,
		refetchOnReconnect: false,
	}));
	let review = $state.raw<HoldReview | null>(null);
	$effect(() => {
		const { data, dataUpdatedAt, isFetching } = plan;
		void dataUpdatedAt;
		review = album && data && !isFetching ? HoldReview.ofTracks(data) : null;
	});

	const resolve = resolveHold(
		() => id,
		() => onClose(),
	);
	// A failure said about another download is not this one's.
	$effect(() => {
		void item?.id;
		resolve.reset();
	});

	const canImport = $derived(
		album ? !!review && review.importing > 0 : !!shown && !shown.hold_reasons?.every((r) => r.check === "metadata"),
	);
	const importable = $derived(!lost && !(findings && !canImport));
	const importLabel = $derived(
		album && review && !review.qualityBanner && !review.taggedAlbum
			? review.importLabel
			: findings?.ok
				? i18n.hold_import()
				: i18n.hold_import_anyway(),
	);
	function send() {
		const title = shown?.album?.title ?? "";
		const count = review?.importing ?? 0;
		resolve.mutate({
			action: "import",
			assignments: review?.assignments(),
			started: review
				? (count === 1 ? i18n.hold_started_files_one : i18n.hold_started_files_other)({ count, title })
				: shown
					? entryHeading(shown)
					: undefined,
		});
	}
	const canRecheck = $derived(!!shown && holdRechecks(shown));
</script>

{#if shown}
	<HoldLayer open={!!item && step === "review"} title={i18n.hold_title()} subtitle={entryHeading(shown)} {onClose}>
		{#if resolve.isError}
			<Banner failed title={i18n.hold_failed()} body={errorText(resolve.error)} />
		{/if}
		{#if album}
			{#if review}
				<AlbumFindings
					{review}
					{asked}
					approval={!!shown.hold_reasons?.some((r) => r.check === "always_ask")}
					onEdition={() => (step = "edition")}
				/>
			{:else if plan.isError && !plan.isFetching}
				{@render heading(i18n.hold_unreadable())}
				<p class="mt-3.5 text-sm text-fg-muted">{i18n.hold_unreadable_body()}</p>
				<Button variant="secondary" class="mt-3.5" onclick={() => plan.refetch()}>
					<RotateCw size={16} aria-hidden="true" />
					{i18n.common_retry()}
				</Button>
			{:else}
				<p class="text-base font-semibold text-fg" role="status">{i18n.hold_reading()}</p>
				<p class="mb-3.5 mt-1 text-[13px] text-fg-subtle">{i18n.hold_reading_body()}</p>
				<Skeleton h={104} round="md" />
			{/if}
		{:else if lost}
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
				{#if review && asked.size > 0}
					<span
						aria-live="polite"
						class={["px-2 text-[13px]", review.status.missing ? "text-status-wanted" : "text-fg-muted"]}
					>
						{review.status.text}
					</span>
				{/if}
				{@render recheckButton()}
				{@render importButton()}
			{/if}
		{/snippet}
	</HoldLayer>

	{#if album && plan.data && shown.album}
		<EditionCompare
			open={!!item && step === "edition"}
			albumId={shown.album.id}
			files={plan.data.files.length}
			downloadName={shown.uploaded ? undefined : shown.title}
			note={i18n.hold_edition_sub()}
			onChanged={() => {
				step = "review";
				plan.refetch();
			}}
			onClose={() => (step = "review")}
		/>
	{/if}
	<RefuseDialog
		open={!!item && step === "refuse"}
		item={shown}
		files={album ? plan.data?.files.length : undefined}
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
		<Button disabled={!canImport || resolve.isPending} onclick={send}>{importLabel}</Button>
	{:else if lost}
		<Button variant="secondary" onclick={onClose}>{i18n.common_close()}</Button>
	{/if}
{/snippet}
