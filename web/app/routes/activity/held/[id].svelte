<script lang="ts">
	import { onMount } from "svelte";
	import { fromAction } from "svelte/attachments";
	import { createQuery } from "@tanstack/svelte-query";
	import { goto, params } from "@roxi/routify";
	import { ArrowLeft, CircleAlert, CircleCheck, Folder, Layers, RotateCw } from "@lucide/svelte";
	import AsideList from "@components/activity/hold/AsideList.svelte";
	import Banner from "@components/activity/hold/Banner.svelte";
	import EditionCompare from "@components/music/EditionCompare.svelte";
	import FileSheet from "@components/activity/hold/FileSheet.svelte";
	import HoldLayer from "@components/activity/hold/HoldLayer.svelte";
	import RefuseDialog from "@components/activity/hold/RefuseDialog.svelte";
	import SlotList from "@components/activity/hold/SlotList.svelte";
	import SlotSheet from "@components/activity/hold/SlotSheet.svelte";
	import Button from "@components/shared/Button.svelte";
	import Skeleton from "@components/shared/Skeleton.svelte";
	import { mediaHref } from "@lib/activity-touch";
	import { ApiError, api, errorText } from "@lib/api";
	import {
		holdHref,
		holdNeedsPage,
		holdOfFolders,
		holdRechecks,
		resolveHold,
	} from "@lib/hold-resolve";
	import { HoldReview } from "@lib/hold-review.svelte";
	import { guardLeave } from "@lib/leave-guard";
	import { documentTitle } from "@lib/page-title.svelte";
	import { swipeTabs } from "@lib/swipe-tabs";
	import type { DownloadQueue, FolderPlan, TrackPlan } from "@lib/types";
	import { oneOf, param, setParam, syncRouteQuery } from "@lib/url-state.svelte";
	import { createMediaQuery, FROM_LG } from "@lib/viewport.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// A held music download, file by file: the album and what fills it on the
	// left, what no track took on the right, the two as tabs under lg.

	type Tab = "album" | "aside";
	const TABS: readonly Tab[] = ["album", "aside"];

	let routeParams = $state<Record<string, string>>({});
	let navigate = $state<(path: string, params?: object, options?: { mode: string }) => void>(() => {});
	onMount(() => {
		const u1 = params.subscribe((p) => (routeParams = p));
		const u2 = goto.subscribe((fn) => (navigate = fn as typeof navigate));
		return () => {
			u1();
			u2();
		};
	});
	const id = $derived(Number(routeParams.id));

	let tab = $state<Tab>("album");
	syncRouteQuery(
		/^\/activity\/held\/\d+$/,
		(p) => (tab = oneOf(param(p, "tab"), TABS, "album")),
		() => {
			const p = new URLSearchParams();
			setParam(p, "tab", tab, "album");
			return p;
		},
	);

	const fromLg = createMediaQuery(FROM_LG);
	const compact = $derived(!fromLg());

	const queue = createQuery<DownloadQueue>(() => ({
		queryKey: ["activity", "queue"],
		queryFn: () => api<DownloadQueue>("/activity/queue"),
		refetchInterval: 5000,
	}));
	const live = $derived(queue.data?.items.find((q) => q.id === id && q.status === "held"));
	// The download as last seen, so the page keeps its heading once it is settled.
	let seen = $state.raw<typeof live>(undefined);
	$effect(() => {
		if (live) seen = live;
	});
	const item = $derived(live ?? seen);

	// The page only lays out albums and folders; any other hold has its window.
	const folders = $derived(!!item && holdOfFolders(item));
	const reviewable = $derived(!!item && holdNeedsPage(item));
	$effect(() => {
		if (live && !reviewable) navigate("/activity", {}, { mode: "replace" });
	});

	const plan = createQuery<{ tracks?: TrackPlan; folders?: FolderPlan }>(() => ({
		queryKey: ["hold-plan", id, folders],
		queryFn: async () =>
			folders
				? { folders: await api<FolderPlan>(`/downloads/${id}/folder-plan`) }
				: { tracks: await api<TrackPlan>(`/downloads/${id}/track-plan`) },
		enabled: !!live && reviewable,
		retry: false,
		gcTime: 0,
		staleTime: Number.POSITIVE_INFINITY,
		refetchOnWindowFocus: false,
		refetchOnReconnect: false,
	}));
	// Only an answer read on this page says the download is not waiting: the
	// cached queue may predate the hold. The plan says it first when the
	// download moved since the queue was read.
	const settled = $derived(
		(!live && queue.isFetchedAfterMount && !queue.isFetching && !!queue.data) ||
			(plan.error instanceof ApiError && [404, 409].includes(plan.error.status)),
	);
	const artist = $derived(item?.artist?.name ?? item?.album?.artist_name ?? "");
	// One review per plan read: another edition, or a second read, starts over.
	let review = $state.raw<HoldReview | null>(null);
	$effect(() => {
		const { data, dataUpdatedAt, isFetching } = plan;
		void dataUpdatedAt;
		if (isFetching || !data) review = null;
		else if (data.folders) review = HoldReview.ofFolders(data.folders, artist);
		else if (data.tracks) review = HoldReview.ofTracks(data.tracks);
	});
	const choosing = $derived(review?.slots.find((s) => s.id === review?.choosing));
	// Held for approval alone: the list has nothing to look for.
	const clean = $derived(
		!!item?.hold_reasons?.every((r) => r.check === "always_ask") &&
			!!review?.rows.every((r) => ["sure", "cut", "kept"].includes(r.state)),
	);
	const loading = $derived(!settled && !plan.isError && !review);

	const title = $derived(
		item?.artist
			? [artist, i18n.music_discography()].join(" · ")
			: [artist, item?.album?.title].filter(Boolean).join(" · "),
	);
	const shortTitle = $derived(item?.album?.title ?? title);
	$effect(() => {
		if (!item) return;
		return documentTitle.claim(holdHref(id), [i18n.hold_title(), shortTitle]);
	});

	const tracks = $derived(plan.data?.tracks);
	const edition = $derived.by(() => {
		if (folders) {
			const n = plan.data?.folders?.folders.length;
			if (n === undefined) return "";
			return (n === 1 ? i18n.hold_folders_one : i18n.hold_folders_other)({ count: n });
		}
		if (!tracks) return "";
		const discs = new Set(tracks.tracks.map((t) => t.disc)).size;
		const n = tracks.tracks.length;
		return [
			tracks.edition_date
				? i18n.hold_edition({ year: tracks.edition_date.slice(0, 4) })
				: i18n.hold_edition_undated(),
			discs > 1 ? i18n.hold_discs({ count: discs }) : "",
			n === 1 ? i18n.music_edition_tracks_one() : i18n.music_edition_tracks_other({ count: n }),
		]
			.filter(Boolean)
			.join(" · ");
	});
	const filled = $derived.by(() => {
		if (!review) return "";
		const n = { count: review.filled, total: review.total };
		if (folders) return (review.filled === 1 ? i18n.hold_filled_albums_one : i18n.hold_filled_albums_other)(n);
		return (review.filled === 1 ? i18n.hold_filled_tracks_one : i18n.hold_filled_tracks_other)(n);
	});

	let dialog = $state<"edition" | "refuse" | "leave" | "recheck" | null>(null);
	let leave = $state.raw<() => void>(() => {});
	const release = guardLeave(
		() => !!review?.changed && !settled,
		(go) => {
			leave = go;
			dialog = "leave";
		},
	);

	const resolve = resolveHold(
		() => id,
		() => {
			release();
			navigate("/activity", {}, { mode: "replace" });
		},
	);
	function send() {
		if (!review || review.importing === 0) return;
		const n = { count: review.importing, title: shortTitle };
		const started = folders
			? (n.count === 1 ? i18n.hold_started_folders_one : i18n.hold_started_folders_other)({ ...n, title: artist })
			: (n.count === 1 ? i18n.hold_started_files_one : i18n.hold_started_files_other)(n);
		resolve.mutate({ action: "import", assignments: review.assignments(), started });
	}
	function recheck() {
		if (review?.changed && dialog !== "recheck") dialog = "recheck";
		else resolve.mutate({ action: "reverify" });
	}
	const canRecheck = $derived(!!item && holdRechecks(item));
	const lost = $derived.by(() => {
		const n = review?.placedByHand ?? 0;
		if (n === 0) return i18n.hold_leave_changed();
		if (folders) return (n === 1 ? i18n.hold_leave_placed_folders_one : i18n.hold_leave_placed_folders_other)({ count: n });
		return (n === 1 ? i18n.hold_leave_placed_one : i18n.hold_leave_placed_other)({ count: n });
	});

	// Escape puts a picked file back.
	function onKey(e: KeyboardEvent) {
		if (e.key === "Escape" && review?.picked && !dialog && !compact) review.picked = null;
	}
</script>

<svelte:window onkeydown={onKey} />

<div class="flex h-full flex-col bg-bg-deep">
	<header
		class="flex items-center gap-2 border-border px-4 pb-2.5 pt-[calc(0.625rem+env(safe-area-inset-top))] lg:gap-4 lg:border-b lg:px-8 lg:py-3.5"
	>
		<Button variant="ghost" size="icon" href="/activity" aria-label={i18n.hold_back()} class="-ml-2.5 size-11 shrink-0 lg:-ml-3">
			<ArrowLeft size={20} aria-hidden="true" />
		</Button>
		<div class="min-w-0 flex-1">
			<h1 class="text-base font-semibold leading-snug tracking-tight text-fg lg:text-xl">{i18n.hold_title()}</h1>
			{#if item}
				<p class="truncate text-[13px] text-fg-subtle" {title}>
					<span class="max-md:hidden">{title}</span><span class="md:hidden">{shortTitle}</span>
				</p>
			{/if}
		</div>
		{#if !settled}
			{#if edition}
				<div class="hidden items-center gap-3 text-[13px] text-fg-subtle lg:flex">
					{#if folders}<Folder size={18} aria-hidden="true" />{:else}<Layers size={18} aria-hidden="true" />{/if}
					<span>{edition}</span>
					{#if !folders}
						<Button variant="secondary" disabled={resolve.isPending} onclick={() => (dialog = "edition")}>
							{i18n.music_edition_change()}
						</Button>
					{/if}
				</div>
			{/if}
			{#if canRecheck}
				<button
					type="button"
					aria-label={i18n.hold_reverify()}
					title={i18n.hold_reverify()}
					disabled={resolve.isPending || loading}
					onclick={recheck}
					class="-mr-2.5 grid size-11 shrink-0 place-items-center rounded-full text-fg-muted transition active:bg-surface disabled:opacity-40 lg:hidden"
				>
					<RotateCw size={20} aria-hidden="true" />
				</button>
			{/if}
		{/if}
	</header>

	{#if settled}
		<div class="flex flex-1 items-center justify-center border-t border-border px-6 text-center lg:border-0">
			<div class="flex max-w-[440px] flex-col items-center gap-2">
				<CircleCheck size={32} class="text-status-available" aria-hidden="true" />
				<h2 class="mt-2 text-xl font-semibold text-fg">{i18n.hold_settled()}</h2>
				<p class="mb-3 text-sm text-fg-muted">{i18n.hold_settled_body()}</p>
				<div class="flex flex-wrap justify-center gap-2">
					<Button variant={item ? "secondary" : "primary"} href="/activity">{i18n.hold_back()}</Button>
					{#if item && mediaHref(item)}
						<Button href={mediaHref(item)}>
							{item.album ? i18n.hold_see_album() : i18n.hold_see_artist()}
						</Button>
					{/if}
				</div>
			</div>
		</div>
	{:else if plan.isError && !plan.isFetching}
		<div class="flex flex-1 items-center justify-center border-t border-border px-6 text-center lg:border-0">
			<div class="flex max-w-[440px] flex-col items-center gap-2">
				<CircleAlert size={32} class="text-status-wanted" aria-hidden="true" />
				<h2 class="mt-2 text-xl font-semibold text-fg">{i18n.hold_unreadable()}</h2>
				<p class="mb-3 text-sm text-fg-muted">{i18n.hold_unreadable_body()}</p>
				<Button variant="secondary" onclick={() => plan.refetch()}>
					<RotateCw size={16} aria-hidden="true" />
					{i18n.common_retry()}
				</Button>
			</div>
		</div>
	{:else if compact}
		<div role="tablist" aria-label={i18n.hold_title()} class="flex border-b border-border px-4">
			{#each TABS as t (t)}
				<button
					type="button"
					role="tab"
					id={`hold-tab-${t}`}
					aria-selected={tab === t}
					aria-controls="hold-panel"
					onclick={() => (tab = t)}
					class={[
						"min-h-11 flex-1 border-b-2 text-sm font-medium transition",
						tab === t ? "border-accent text-fg" : "border-transparent text-fg-subtle",
					]}
				>
					{#if t === "aside"}
						{i18n.hold_tab_aside({ count: review ? String(review.asideCount) : "" })}
					{:else}
						{(folders ? i18n.hold_tab_albums : i18n.hold_tab_album)({
							count: review ? String(review.filled) : "–",
							total: review ? String(review.total) : "–",
						})}
					{/if}
				</button>
			{/each}
		</div>
		<div
			id="hold-panel"
			role="tabpanel"
			aria-labelledby={`hold-tab-${tab}`}
			class="min-h-0 flex-1 overflow-y-auto overscroll-contain px-4 py-2"
			{@attach fromAction(swipeTabs<Tab>, () => ({ keys: TABS, current: tab, onChange: (k) => (tab = k) }))}
		>
			{#if tab === "album"}
				<div class="flex min-h-11 items-center justify-between gap-3 text-[13px] text-fg-subtle">
					<span>{edition}</span>
					{#if !folders && tracks}
						<button
							type="button"
							disabled={resolve.isPending}
							onclick={() => (dialog = "edition")}
							class="min-h-11 shrink-0 font-semibold text-accent-text"
						>
							{i18n.music_edition_change()}
						</button>
					{/if}
				</div>
				{@render banners()}
				{#if review}<SlotList {review} compact />{:else}{@render slotsLoading()}{/if}
			{:else}
				<div class="pt-3">
					{#if review}<AsideList {review} />{:else}{@render asideLoading()}{/if}
				</div>
			{/if}
		</div>
	{:else}
		<div class="flex min-h-0 flex-1">
			<div class="min-w-0 flex-1 overflow-y-auto px-8 py-5" data-hold-album>
				{@render banners()}
				<div class="mb-2 flex items-baseline gap-3">
					<h2 class="text-base font-semibold text-fg">{folders ? i18n.hold_albums() : i18n.hold_album()}</h2>
					<span class="text-[13px] text-fg-subtle">{filled}</span>
				</div>
				{#if review}<SlotList {review} compact={false} />{:else}{@render slotsLoading()}{/if}
			</div>
			<div class="w-[340px] shrink-0 overflow-y-auto border-l border-border bg-bg-base py-5 pl-6 pr-8 xl:w-[420px]" data-hold-left>
				{#if review}<AsideList {review} />{:else}{@render asideLoading()}{/if}
			</div>
		</div>
	{/if}

	{#if !settled}
		<footer
			class="border-t border-border bg-bg-elevated px-4 pb-[max(env(safe-area-inset-bottom),20px)] pt-3 lg:flex lg:items-center lg:gap-4 lg:px-8 lg:py-3.5"
		>
			<Button variant="ghost" class="-ml-3 px-3 text-status-failed hover:bg-status-failed/10 hover:text-status-failed max-lg:hidden" disabled={resolve.isPending || !item} onclick={() => (dialog = "refuse")}>
				{i18n.hold_refuse_open()}
			</Button>
			<p
				aria-live="polite"
				class={[
					"text-[13px] max-lg:mb-2.5 lg:ml-auto lg:text-sm",
					review?.status.missing ? "text-status-wanted" : "text-fg-muted",
				]}
			>
				{review?.status.text ?? ""}
			</p>
			{#if canRecheck}
				<Button variant="ghost" class="px-3 max-lg:hidden" disabled={resolve.isPending || loading} onclick={recheck}>
					{i18n.hold_reverify()}
				</Button>
			{/if}
			<div class="flex gap-2">
				<Button variant="ghost" class="px-3 text-status-failed hover:text-status-failed lg:hidden" disabled={resolve.isPending || !item} onclick={() => (dialog = "refuse")}>
					{i18n.hold_refuse_short()}
				</Button>
				<Button class="max-lg:flex-1" disabled={!review || review.importing === 0 || resolve.isPending} onclick={send}>
					{review?.importLabel ?? i18n.hold_import()}
				</Button>
			</div>
		</footer>
	{/if}
</div>

{#snippet banners()}
	{#if resolve.isError}
		<Banner
			failed
			title={i18n.hold_failed()}
			body={`${errorText(resolve.error)} ${i18n.hold_failed_kept()}`}
			action={{ label: i18n.common_retry(), run: send, busy: resolve.isPending }}
		/>
	{/if}
	{#if clean}<Banner ok title={i18n.hold_nothing()} body={i18n.hold_nothing_body()} />{/if}
	{#each review?.banners ?? [] as b (b.title)}
		<Banner
			title={b.title}
			body={b.body}
			action={b.order ? { label: i18n.hold_in_order(), run: () => review?.placeInOrder() } : undefined}
		/>
	{/each}
{/snippet}

{#snippet slotsLoading()}
	<div aria-hidden="true">
		{#each Array.from({ length: 9 }, (_, i) => i) as i (i)}
			<div class="flex min-h-[52px] items-center gap-4 border-b border-white/[0.06]">
				<Skeleton w="20px" />
				<Skeleton w={`${120 + ((i * 41) % 90)}px`} />
				<Skeleton class="lg:ml-8" w={`${100 + ((i * 37) % 120)}px`} />
			</div>
		{/each}
	</div>
{/snippet}

{#snippet asideLoading()}
	<h2 class="text-base font-semibold text-fg">{i18n.hold_reading()}</h2>
	<p class="mb-3 mt-1 text-[13px] text-fg-subtle" role="status">
		{folders ? i18n.hold_reading_folders_body() : i18n.hold_reading_body()}
	</p>
	<div class="flex flex-col gap-1.5">
		{#each [0, 1, 2, 3, 4, 5] as i (i)}<Skeleton h={48} round="md" />{/each}
	</div>
{/snippet}

{#if review?.picked && compact}
	<SlotSheet {review} file={review.picked} />
{/if}
{#if review && choosing && compact}
	<FileSheet {review} slot={choosing} />
{/if}
{#if item?.album && tracks}
	<EditionCompare
		open={dialog === "edition"}
		albumId={item.album.id}
		files={tracks.files.length}
		note={i18n.hold_edition_sub()}
		onChanged={() => {
			dialog = null;
			plan.refetch();
		}}
		onClose={() => (dialog = null)}
	/>
{/if}
{#if item}
	<RefuseDialog
		open={dialog === "refuse"}
		{item}
		files={tracks?.files.length}
		busy={resolve.isPending}
		onRefuse={(action) => {
			dialog = null;
			resolve.mutate({ action });
		}}
		onClose={() => (dialog = null)}
	/>
{/if}
<HoldLayer
	open={dialog === "leave" || dialog === "recheck"}
	title={dialog === "recheck" ? i18n.hold_leave_recheck() : i18n.hold_leave_title()}
	subtitle={title}
	onClose={() => (dialog = null)}
>
	<p class="text-sm text-fg-muted">
		{lost}
		{#if dialog === "leave"}{i18n.hold_leave_waits()}{/if}
	</p>
	{#snippet footer(stacked: boolean)}
		{#if stacked}
			<Button onclick={() => (dialog = null)}>{i18n.hold_leave_stay()}</Button>
		{/if}
		<Button
			variant="ghost"
			disabled={resolve.isPending}
			onclick={() => {
				const go = dialog === "recheck" ? recheck : leave;
				go();
				dialog = null;
			}}
		>
			{dialog === "recheck" ? i18n.hold_reverify() : i18n.hold_leave()}
		</Button>
		{#if !stacked}
			<Button onclick={() => (dialog = null)}>{i18n.hold_leave_stay()}</Button>
		{/if}
	{/snippet}
</HoldLayer>
