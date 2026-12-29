<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import {
		createQuery,
		createMutation,
		useQueryClient,
	} from "@tanstack/svelte-query";
	import {
		Ban,
		TriangleAlert,
		ChevronDown,
		ChevronUp,
		Download,
		History,
		Info,
		LoaderCircle,
		BookOpen,
		Headphones,
		Music,
		FileText,
	} from "@lucide/svelte";
	import { formatLabel, languageName, releaseFormat, releaseLanguage, releaseTier, tierLabel, type BookFormat } from "@lib/music-books";
	import { twMerge } from "tailwind-merge";
	import { api, errorText } from "@lib/api";
	import { auth } from "@lib/auth.svelte";
	import { toast } from "@lib/toast";
	import { formatBytes } from "@lib/format";
	import { loadPref, savePref } from "@lib/prefs";
	import {
		langOf,
		langLabel,
		langHelp,
		LANG_CHIP,
		qualityWord,
		speedOf,
		speedLabel,
		SPEED_CLASS,
		SPEED_DOT,
		recommendedOf,
		type ExistingFile,
		type LangKind,
	} from "@lib/release-facts";
	import type { Indexer, SearchResult } from "@lib/types";
	import Select from "@components/forms/Select.svelte";
	import Dialog from "@components/modals/Dialog.svelte";
	import SearchNarration from "@components/shared/SearchNarration.svelte";
	import ReleaseFilesPanel from "@components/shared/ReleaseFilesPanel.svelte";
	import { getLocale } from "@lib/paraglide/runtime.js";
	import { m as i18n } from "@lib/paraglide/messages.js";

	type Field =
		| "title"
		| "size"
		| "seeders"
		| "source"
		| "codec"
		| "group"
		| "indexer"
		| "published"
		| "score";
	type Dir = "asc" | "desc";

	let {
		searchPath,
		grabPath,
		queryKey,
		enabled = true,
		existing = null,
		existingCount,
		onGrabbed,
		media = "video",
		missingCount = 0,
		filesPath,
		filesKind: filesKindProp,
	}: {
		// POST endpoint returning ranked SearchResult[] (movie or episode browse).
		searchPath: string;
		// POST endpoint that grabs the chosen release (body is the SearchResult).
		grabPath: string;
		queryKey: readonly unknown[];
		enabled?: boolean;
		// The file a grab would replace, when there is exactly one (a movie, an
		// episode). Shown beside the pick in the confirmation.
		existing?: ExistingFile | null;
		// How many files the scope already has on disk. Defaults to one when
		// `existing` is set; a season or whole-show search passes a count and no
		// file. Anything above zero asks before grabbing, and a confirmed grab
		// carries replace_existing.
		existingCount?: number;
		onGrabbed?: () => void;
		// "books": the friendly cards show format and plain language instead of
		// the dub/subtitle chip and a resolution, with an Ebook/Audiobook filter.
		// "music": the tier and the container (Lossless · FLAC) in their place.
		media?: "video" | "books" | "music";
		// How many items of the scope a grab without replace_existing would
		// fill (an album's missing tracks, a season's wanted aired episodes).
		// With files on disk too, the confirmation offers a grab that
		// fills only those and leaves the rest in place: one without
		// replace_existing.
		missingCount?: number;
		// POST endpoint listing a release's files against the scope before it
		// is grabbed (an album's tracks, a season's or show's episodes). Set, each release can show its files
		// on demand and the confirmation shows them for the pick.
		filesPath?: string;
		// What filesPath answers about; by default an album's tracks for music
		// and a season's or show's episodes otherwise.
		filesKind?: "tracks" | "episodes" | "discography";
	} = $props();
	let books = $derived(media === "books");
	let music = $derived(media === "music");
	let fmtFilter = $state<"all" | BookFormat>("all");
	const fmtOk = (r: SearchResult) => !books || fmtFilter === "all" || (r.slot ?? releaseFormat(r.source)) === fmtFilter;

	// The friendly view is everyone's default; the table is one switch away
	// and the choice sticks per browser.
	const TECH_PREF = "streamline:releases:technical";
	let technical = $state(loadPref(TECH_PREF) === "1");
	function setTechnical(v: boolean) {
		technical = v;
		savePref(TECH_PREF, v ? "1" : "0");
	}

	let sortField = $state<Field>("seeders");
	let sortDir = $state<Dir>("desc");
	// The API already ranks scored results best-first, so a scored search lands
	// on score-descending — but only until the operator picks a column, or the
	// arriving page would keep yanking their sort back.
	let sortPicked = $state(false);
	let groupFilter = $state<string>("");
	let indexerFilter = $state<string>("");
	let errMsg = $state<string | null>(null);
	// Cancelling aborts the request (the query passes its signal to api()), so
	// the server stops querying the indexers too, and leaves a state that says
	// the search was cancelled rather than an empty table.
	let canceled = $state(false);
	const qc = useQueryClient();
	// When the current view asked for its results. Opening the dialog or
	// switching its scope is a fresh search: a cached answer from an earlier
	// view is refetched, and shown as searching until the new one lands rather
	// than passed off as this search's result.
	let askedAt = $state(0);
	$effect(() => {
		JSON.stringify(queryKey);
		// Reopening the dialog is a fresh search, never a cancelled one.
		if (enabled) {
			canceled = false;
			askedAt = Date.now();
		}
	});

	type Results = { items: SearchResult[]; hiddenPacks: number };

	const q = createQuery<Results>(() => ({
		queryKey,
		// Movie search returns a bare array; series episode search returns an
		// { items, hidden_packs } envelope. Normalize both.
		// The signal aborts the request once nothing is waiting on it: a cancel,
		// the dialog closing, or a scope switch remounting the table. The
		// server cancels the indexer queries behind it, which would otherwise
		// run to their timeout for an answer nobody reads.
		queryFn: async ({ signal }) => {
			const raw = await api<
				SearchResult[] | { items?: SearchResult[]; hidden_packs?: number }
			>(searchPath, { method: "POST", signal });
			if (Array.isArray(raw)) return { items: raw, hiddenPacks: 0 };
			return { items: raw.items ?? [], hiddenPacks: raw.hidden_packs ?? 0 };
		},
		enabled: enabled && !canceled,
		// Every view refetches (see askedAt); a refocus must not re-query
		// every indexer behind the operator's back.
		staleTime: 0,
		refetchOnWindowFocus: false,
		// One attempt. A second one fans out to every indexer again and kept
		// the narration up for the length of another search after the first
		// had already failed; the operator has a Retry for that.
		retry: false,
	}));
	// isPending, not isLoading: a pending query that is not fetching (paused
	// offline, or just re-enabled after a cancel) has no answer yet, and
	// falling through read as "no releases found".
	let searching = $derived(
		q.isPending || (q.isFetching && q.dataUpdatedAt < askedAt),
	);

	// Stop waiting. The in-flight fetch is dropped from the cache (reverted to
	// what was there before it), so an answer arriving after the cancel never
	// lands as this view's result.
	function cancel() {
		canceled = true;
		void qc.cancelQueries({ queryKey, exact: true });
	}
	// A retry is a fresh search, like opening the dialog: an answer cached
	// before it is not this search's result.
	function rerun() {
		askedAt = Date.now();
		if (canceled) canceled = false;
		else void q.refetch();
	}

	// Only to name the scope of the wait: "Searching 6 indexers". Admin-only
	// endpoint, so a non-admin gets the countless phrasing rather than a number
	// they could not check. Silent: the global bar belongs to the search.
	const indexersQuery = createQuery<Indexer[]>(() => ({
		queryKey: ["indexers"],
		queryFn: () => api<Indexer[]>("/indexers"),
		enabled:
			enabled && !canceled && searching && auth.user?.role === "admin",
		staleTime: 300_000,
		meta: { silent: true },
	}));
	let indexerCount = $derived(
		indexersQuery.data?.filter((i) => i.enabled).length || undefined,
	);

	let data = $derived(q.data?.items ?? []);
	// Packs the requested scope excluded. Absent on every scope but the episode
	// one, which is why an empty list there is worth explaining.
	let hiddenPacks = $derived(q.data?.hiddenPacks ?? 0);

	function fieldValue(r: SearchResult, f: Field): string | number {
		switch (f) {
			case "title":
				return r.title;
			case "size":
				return r.size;
			case "seeders":
				return r.seeders;
			case "source":
				return r.source ?? "";
			case "codec":
				return r.codec ?? "";
			case "group":
				return r.release_group ?? "";
			case "indexer":
				return r.indexer ?? "";
			case "published":
				return r.published_at ? Date.parse(r.published_at) : 0;
			case "score":
				return r.score ?? 0;
		}
	}

	// Scores are absent wholesale when no quality profile resolves for the item,
	// so one row carrying one is what turns the column on.
	let scored = $derived(data.some((r) => r.score !== undefined));

	$effect(() => {
		if (scored && !sortPicked) {
			sortField = "score";
			sortDir = "desc";
		}
	});

	function scoreClass(n: number): string {
		if (n > 0) return "text-status-available";
		if (n < 0) return "text-status-failed";
		return "text-fg-muted";
	}

	// Distinct values present in the current results, for the filter dropdowns.
	function distinct(pick: (r: SearchResult) => string | undefined): string[] {
		const set = new Set<string>();
		for (const r of data) {
			const v = pick(r);
			if (v) set.add(v);
		}
		return [...set].sort((a, b) => a.localeCompare(b));
	}
	let groups = $derived(distinct((r) => r.release_group));
	let indexers = $derived(distinct((r) => r.indexer));

	let groupOptions = $derived([
		{ value: "", label: i18n.movies_all_groups() },
		...groups.map((g) => ({ value: g, label: g })),
	]);
	let indexerOptions = $derived([
		{ value: "", label: i18n.movies_all_indexers() },
		...indexers.map((ix) => ({ value: ix, label: ix })),
	]);

	let rows = $derived.by(() => {
		const arr = data.filter(
			(r) =>
				(groupFilter === "" || r.release_group === groupFilter) &&
				(indexerFilter === "" || r.indexer === indexerFilter),
		);
		const mul = sortDir === "asc" ? 1 : -1;
		arr.sort((a, b) => {
			const av = fieldValue(a, sortField);
			const bv = fieldValue(b, sortField);
			if (typeof av === "number" && typeof bv === "number")
				return mul * (av - bv);
			return mul * String(av).localeCompare(String(bv));
		});
		return arr;
	});

	// ── friendly view ─────────────────────────────────────────────────────────
	// No sort controls and no filters: best first (score, or seeders when the
	// item has no profile), the recommended one on top, the profile's
	// rejections folded away.
	let recommended = $derived(recommendedOf(data));
	let friendly = $derived.by(() => {
		const key = (r: SearchResult) => (scored ? (r.score ?? 0) : r.seeders);
		const kept = data
			.filter((r) => !r.rejected && fmtOk(r))
			.sort((a, b) => key(b) - key(a) || b.seeders - a.seeders);
		const rec = recommended && fmtOk(recommended) ? recommended : undefined;
		return rec ? [rec, ...kept.filter((r) => r !== rec)] : kept;
	});
	let setAside = $derived(data.filter((r) => r.rejected && fmtOk(r)));
	let showSetAside = $state(false);
	// The language chip explains itself on hover; a tap pins the explanation
	// under the chips, which is the only way a touch screen gets it.
	let langOpen = $state<string | null>(null);

	function lang(r: SearchResult): LangKind {
		return langOf(r.title);
	}

	// ── grab, and the question before replacing ──────────────────────────────
	type GrabVars = { r: SearchResult; replace: boolean };
	const grab = createMutation<unknown, Error, GrabVars>(() => ({
		mutationFn: ({ r, replace }) =>
			api(grabPath, {
				method: "POST",
				body: replace ? { ...r, replace_existing: true } : r,
			}),
		onSuccess: (_d, { r }) => {
			toast.ok(i18n.toast_grabbed({ title: r.title }));
			onGrabbed?.();
		},
		onError: (e) => {
			errMsg = errorText(e, i18n.grab_failed());
			toast.err(errMsg);
		},
	}));

	let replaceCount = $derived(existingCount ?? (existing ? 1 : 0));
	let confirmFor = $state<SearchResult | null>(null);
	// Some files on disk and some missing: the grab may fill the gaps only.
	let canFillGaps = $derived(replaceCount > 0 && missingCount > 0);
	// What the gaps are: an album's tracks, else a season's or show's episodes.
	let gapText = $derived(
		music
			? {
					title: i18n.replace_missing_title,
					one: i18n.replace_missing_body_one,
					other: i18n.replace_missing_body_other,
					action: i18n.replace_missing_action,
				}
			: {
					title: i18n.replace_missing_episodes_title,
					one: i18n.replace_missing_episodes_body_one,
					other: i18n.replace_missing_episodes_body_other,
					action: i18n.replace_missing_episodes_action,
				},
	);

	// The one release whose files are unfolded. Each unfolding is a request
	// to the indexer, so it only happens on a tap.
	let filesFor = $state<string | null>(null);
	let filesKind = $derived(filesKindProp ?? (music ? "tracks" : "episodes"));

	let pendingId = $state<string | null>(null);
	function doGrab(r: SearchResult, replace: boolean) {
		pendingId = r.download_url;
		grab.mutate(
			{ r, replace },
			{
				onSettled: () => {
					pendingId = null;
				},
			},
		);
	}
	function onSelect(r: SearchResult) {
		if (replaceCount > 0) confirmFor = r;
		else doGrab(r, false);
	}

	// Relative age, e.g. "3h", "5d", "2mo" — the at-a-glance recency signal that
	// matters when picking a release. Absolute timestamp lives in the cell title.
	function fmtAge(iso?: string): string {
		if (!iso) return "—";
		const t = Date.parse(iso);
		if (Number.isNaN(t)) return "—";
		const s = Math.max(0, (Date.now() - t) / 1000);
		if (s < 60) return i18n.age_now();
		const m = s / 60;
		if (m < 60) return i18n.age_minutes({ n: Math.floor(m) });
		const h = m / 60;
		if (h < 24) return i18n.age_hours({ n: Math.floor(h) });
		const d = h / 24;
		if (d < 30) return i18n.age_days({ n: Math.floor(d) });
		const mo = d / 30;
		if (mo < 12) return i18n.age_months({ n: Math.floor(mo) });
		return i18n.age_years({ n: Math.floor(d / 365) });
	}

	function fmtDate(iso?: string): string {
		if (!iso) return i18n.unknown_release_date();
		const t = Date.parse(iso);
		if (Number.isNaN(t)) return i18n.unknown_release_date();
		return new Date(t).toLocaleString();
	}

	function fmtDay(iso: string): string {
		const t = Date.parse(iso);
		if (Number.isNaN(t)) return "";
		return new Date(t).toLocaleDateString(getLocale(), {
			day: "numeric",
			month: "short",
		});
	}

	function seederClass(n: number): string {
		if (n >= 50) return "text-status-available";
		if (n >= 10) return "text-status-wanted";
		return "text-status-failed";
	}

	function ariaSort(f: Field): "ascending" | "descending" | "none" {
		if (sortField !== f) return "none";
		return sortDir === "asc" ? "ascending" : "descending";
	}

	function toggle(f: Field) {
		sortPicked = true;
		if (sortField === f) sortDir = sortDir === "asc" ? "desc" : "asc";
		else {
			sortField = f;
			sortDir = f === "title" ? "asc" : "desc";
		}
	}
</script>

{#snippet packsHidden(placement: string)}
	{#if hiddenPacks > 0}
		<p class={twMerge("flex items-start gap-1.5 text-xs text-fg-subtle", placement)}>
			<Info size={13} class="mt-px shrink-0" aria-hidden="true" />
			<span>{i18n.grab_packs_hidden({ count: hiddenPacks })}</span>
		</p>
	{/if}
{/snippet}

{#snippet sortIcon(f: Field)}
	{#if sortField === f}
		{#if sortDir === "asc"}
			<ChevronUp size={12} aria-hidden="true" />
		{:else}
			<ChevronDown size={12} aria-hidden="true" />
		{/if}
	{/if}
{/snippet}

{#snippet langStatic(k: LangKind)}
	<span
		class={twMerge(
			"inline-flex h-6 whitespace-nowrap items-center rounded-sm px-2 text-[12px] font-semibold",
			LANG_CHIP[k],
		)}
	>
		{langLabel(k)}
	</span>
{/snippet}

{#snippet langChip(r: SearchResult)}
	{const k = $derived(lang(r))}
	<span class="group/lang relative inline-flex">
		<button
			type="button"
			onclick={() => (langOpen = langOpen === r.download_url ? null : r.download_url)}
			aria-expanded={langOpen === r.download_url}
			aria-label={`${langLabel(k)} — ${langHelp(k)}`}
			class={twMerge(
				"inline-flex h-6 whitespace-nowrap cursor-help items-center rounded-sm px-2 text-[12px] font-semibold",
				LANG_CHIP[k],
			)}
		>
			{langLabel(k)}
		</button>
		<span
			role="tooltip"
			class="pointer-events-none invisible absolute left-0 top-full z-20 mt-1.5 w-60 rounded-md border border-border-strong bg-bg-card p-2.5 text-[12px] leading-snug text-fg-muted opacity-0 shadow-3 transition-opacity group-hover/lang:visible group-hover/lang:opacity-100"
		>
			<strong class="block font-semibold text-fg">{langLabel(k)}</strong>
			{langHelp(k)}
		</span>
	</span>
{/snippet}

{#snippet blockedChip(iso: string)}
	<span
		class="inline-flex h-6 whitespace-nowrap items-center gap-1 rounded-sm border border-status-wanted/35 bg-status-wanted/10 px-2 text-[12px] font-medium text-status-wanted"
		title={i18n.blocked_mark_help()}
	>
		<Ban size={12} aria-hidden="true" />
		{i18n.blocked_mark_date({ date: fmtDay(iso) })}
	</span>
{/snippet}

{#snippet blockedLine(iso: string)}
	<div
		class="mt-1 flex items-center gap-1 text-[11px] text-status-wanted md:mt-0.5"
		title={i18n.blocked_mark_help()}
	>
		<Ban size={11} aria-hidden="true" />
		{i18n.blocked_mark_date({ date: fmtDay(iso) })}
	</div>
{/snippet}

{#snippet seenChip(iso: string)}
	<span
		class="inline-flex h-6 whitespace-nowrap items-center gap-1 rounded-sm border border-status-completed/35 px-2 text-[12px] text-status-completed"
		title={i18n.releases_seen_help()}
	>
		<History size={12} aria-hidden="true" />
		{i18n.releases_seen({ date: fmtDay(iso) })}
	</span>
{/snippet}

{#snippet filesToggle(r: SearchResult)}
	{#if filesPath}
		{const open = $derived(filesFor === r.download_url)}
		<button
			type="button"
			onclick={() => (filesFor = open ? null : r.download_url)}
			aria-expanded={open}
			class="touch-hit inline-flex items-center gap-1 text-[12px] font-medium text-accent-text transition hover:text-accent-hover"
		>
			<FileText size={12} aria-hidden="true" />
			{open ? i18n.release_files_hide() : i18n.release_files_show()}
		</button>
	{/if}
{/snippet}

{#snippet filesPanel(r: SearchResult, extra = "")}
	{#if filesPath && filesFor === r.download_url}
		<div class={extra}>
			<ReleaseFilesPanel path={filesPath} release={r} kind={filesKind} />
		</div>
	{/if}
{/snippet}

{#snippet selectButton(r: SearchResult, extra = "")}
	{const pending = $derived(pendingId === r.download_url)}
	<Button type="button" onclick={() => onSelect(r)} disabled={pending || grab.isPending} class={["shrink-0", extra]}>
		{#if pending}
			<LoaderCircle size={13} class="animate-spin" aria-hidden="true" />
		{:else}
			<Download size={13} aria-hidden="true" />
		{/if}
		{i18n.releases_select()}
	</Button>
{/snippet}

{#snippet friendlyCard(r: SearchResult, isRec: boolean)}
	{const k = $derived(lang(r))}
	{const quality = $derived(qualityWord(r))}
	{const speed = $derived(speedOf(r.seeders))}
	<!-- One button, two placements: beside the facts from md, at the end of the
	     meta line below it. Grid areas move it rather than a second copy. -->
	<li
		class={twMerge(
			"grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-4 gap-y-2.5 rounded-lg border p-3 [grid-template-areas:'info_info''meta_act'] md:px-3.5 md:[grid-template-areas:'info_act''meta_act']",
			isRec
				? "border-accent-line bg-accent-soft/40"
				: "border-border bg-bg-base",
			r.rejected && "opacity-60",
		)}
	>
		<div class="min-w-0 [grid-area:info]">
			{#if isRec}
				<div class="mb-2 flex flex-wrap items-center gap-x-2 gap-y-1">
					<span
						class="inline-flex h-5 whitespace-nowrap items-center rounded-full bg-accent px-2 text-[11px] font-semibold text-fg-on-accent"
					>
						★ {i18n.releases_recommended()}
					</span>
					<span class="text-[11.5px] text-accent-text">
						{i18n.releases_recommended_why()}
					</span>
				</div>
			{/if}
			<div class="flex flex-wrap items-center gap-1.5">
				{#if books}
					{const f = $derived(r.slot ?? releaseFormat(r.source))}
					{const code = $derived(releaseLanguage(r.title))}
					<span class="inline-flex h-6 whitespace-nowrap items-center gap-1.5 rounded-sm bg-bg-card px-2 text-[12px] font-semibold text-fg">
						{#if f === "audiobook"}<Headphones size={13} aria-hidden="true" />{:else}<BookOpen size={13} aria-hidden="true" />{/if}
						{formatLabel(f)}
						{#if r.source}<span class="font-mono text-[10.5px] font-medium text-fg-subtle">{r.source}</span>{/if}
					</span>
					{#if code}
						<span class="inline-flex h-6 whitespace-nowrap items-center rounded-sm border border-border-strong px-2 text-[12px] font-medium text-fg-muted">
							{languageName(code, true)}
						</span>
					{/if}
				{:else if music}
					<span class="inline-flex h-6 whitespace-nowrap items-center gap-1.5 rounded-sm bg-bg-card px-2 text-[12px] font-semibold text-fg">
						<Music size={13} aria-hidden="true" />
						{tierLabel(r.audio_tier ?? releaseTier(r.source))}
						{#if r.source}<span class="font-mono text-[10.5px] font-medium text-fg-subtle">{r.source}</span>{/if}
					</span>
				{:else}
					{@render langChip(r)}
				{/if}
				{#if quality && !books}
					<span
						class="inline-flex h-6 whitespace-nowrap items-center rounded-sm bg-bg-card px-2 text-[12px] font-medium text-fg-muted"
					>
						{quality}
					</span>
				{/if}
				{#if r.indexer_private === true}
					<span
						class="inline-flex h-6 whitespace-nowrap items-center rounded-sm border border-status-seeding/35 bg-status-seeding/10 px-2 text-[12px] font-medium text-status-seeding"
					>
						{i18n.releases_private()}
					</span>
				{:else if r.indexer_private === false}
					<span
						class="inline-flex h-6 whitespace-nowrap items-center rounded-sm border border-border-strong px-2 text-[12px] font-medium text-fg-subtle"
					>
						{i18n.releases_public()}
					</span>
				{/if}
				{#if r.blocked_at}
					{@render blockedChip(r.blocked_at)}
				{:else if r.previously_grabbed_at}
					{@render seenChip(r.previously_grabbed_at)}
				{/if}
			</div>
			{#if langOpen === r.download_url}
				<p
					class="mt-2 rounded-md bg-bg-card px-2.5 py-2 text-[12px] leading-snug text-fg-muted"
				>
					<strong class="font-semibold text-fg">{langLabel(k)}</strong>
					· {langHelp(k)}
				</p>
			{/if}
			{#if r.rejected}
				<p class="mt-1.5 text-[11.5px] text-status-failed">
					{r.reject_reason ?? i18n.release_rejected()}
				</p>
			{/if}
		</div>
		<div
			class="flex min-w-0 flex-wrap items-center gap-x-3.5 gap-y-1 text-[12px] tabular text-fg-subtle [grid-area:meta] [&>*]:whitespace-nowrap"
		>
			<span class="font-medium text-fg-muted">{formatBytes(r.size)}</span>
			<span
				class={twMerge("inline-flex items-center gap-1.5", SPEED_CLASS[speed])}
				title={i18n.releases_speed_help({ count: r.seeders })}
			>
				<span class={twMerge("h-[7px] w-[7px] rounded-full", SPEED_DOT[speed])} aria-hidden="true"
				></span>
				{speedLabel(speed)}
			</span>
			<span title={fmtDate(r.published_at)}>{fmtAge(r.published_at)}</span>
			{#if r.release_group}
				<span class="font-mono text-[11px] text-fg-subtle">{r.release_group}</span>
			{/if}
			{@render filesToggle(r)}
		</div>
		{@render selectButton(r, "[grid-area:act] self-end md:self-center")}
		{@render filesPanel(r, "col-span-full")}
	</li>
{/snippet}

{#if errMsg}
	<div
		role="alert"
		class="mb-3 flex items-start gap-2 rounded-md border border-status-failed/40 bg-status-failed/10 p-2 text-xs text-status-failed"
	>
		<TriangleAlert class="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
		{errMsg}
	</div>
{/if}

{#if canceled}
	<div
		class="rounded-lg border border-dashed border-border bg-bg-elevated px-5 py-10 text-center"
	>
		<p class="text-sm text-fg-muted">{i18n.search_canceled()}</p>
		<button
			type="button"
			onclick={rerun}
			class="mt-2 text-xs font-medium text-accent transition hover:text-accent-hover"
		>
			{i18n.common_retry()}
		</button>
	</div>
{:else if searching}
	<SearchNarration
		{indexerCount}
		scopePending={indexersQuery.isPending && auth.user?.role === "admin"}
		onCancel={cancel}
	/>
{:else if q.isError}
	<div
		role="alert"
		class="rounded-lg border border-dashed border-status-failed/40 bg-status-failed/5 px-5 py-10 text-center"
	>
		<p class="text-sm text-status-failed">
			{errorText(q.error, i18n.common_search_failed())}
		</p>
		<button
			type="button"
			onclick={rerun}
			class="mt-2 text-xs font-medium text-accent transition hover:text-accent-hover"
		>
			{i18n.common_retry()}
		</button>
	</div>
{:else if data.length === 0}
	<div
		class="rounded-lg border border-dashed border-border bg-bg-elevated px-5 py-10 text-center"
	>
		<p class="text-sm text-fg-muted">{i18n.grab_no_releases()}</p>
		{@render packsHidden("mx-auto mt-3 max-w-md justify-center text-left")}
	</div>
{:else}
	{@render packsHidden("mb-3")}
	<div class="mb-3 flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
		<span class="tabular text-[11px] text-fg-subtle">
			{#if technical}
				{i18n.releases_count_of({ visible: rows.length, total: data.length })}
			{:else}
				{(friendly.length === 1 ? i18n.releases_results_one : i18n.releases_results_other)({
					count: friendly.length,
				})}{#if setAside.length > 0}{" · "}{(setAside.length === 1
						? i18n.releases_set_aside_one
						: i18n.releases_set_aside_other)({ count: setAside.length })}{/if}
			{/if}
		</span>
		<div class="flex flex-wrap items-center gap-2">
			{#if books && !technical}
				<fieldset class="min-w-0 inline-flex rounded-lg border border-border bg-bg-elevated p-0.5" aria-label={i18n.books_format()}>
					{#each [{ key: "all" as const, label: i18n.common_all() }, { key: "ebook" as const, label: formatLabel("ebook") }, { key: "audiobook" as const, label: formatLabel("audiobook") }] as seg (seg.key)}
						<button
							type="button"
							aria-pressed={fmtFilter === seg.key}
							onclick={() => (fmtFilter = seg.key)}
							class={twMerge(
								"inline-flex min-h-11 items-center rounded-md px-3 text-[12.5px] font-medium transition lg:min-h-0 lg:py-1.5",
								fmtFilter === seg.key ? "bg-surface-2 text-fg" : "text-fg-subtle hover:text-fg",
							)}
						>
							{seg.label}
						</button>
					{/each}
				</fieldset>
			{/if}
			{#if technical && groups.length > 0}
				<div class="w-40">
					<Select
						value={groupFilter}
						options={groupOptions}
						onChange={(v) => (groupFilter = v)}
						ariaLabel={i18n.releases_filter_group()}
					/>
				</div>
			{/if}
			{#if technical && indexers.length > 0}
				<div class="w-40">
					<Select
						value={indexerFilter}
						options={indexerOptions}
						onChange={(v) => (indexerFilter = v)}
						ariaLabel={i18n.releases_filter_indexer()}
					/>
				</div>
			{/if}
			<button
				type="button"
				role="switch"
				aria-checked={technical}
				onclick={() => setTechnical(!technical)}
				class="touch-hit inline-flex items-center gap-2 text-[12px] text-fg-muted transition hover:text-fg"
			>
				{i18n.releases_view_technical()}
				<span
					class={twMerge(
						"relative h-[18px] w-[30px] shrink-0 rounded-full border transition",
						technical
							? "border-accent-line bg-accent-soft"
							: "border-border-strong bg-surface-2",
					)}
					aria-hidden="true"
				>
					<span
						class={twMerge(
							"absolute top-[2px] h-3 w-3 rounded-full transition-all",
							technical ? "left-[14px] bg-accent" : "left-[2px] bg-fg-subtle",
						)}
					></span>
				</span>
			</button>
		</div>
	</div>

	{#if !technical}
		<!-- Below md the list scrolls with the modal body: a 60vh box of its
		     own under the toolbar overflows the 85vh dialog, and with
		     overscroll-contain its last cards could never be reached. -->
		<ul class="flex flex-col gap-2 md:max-h-[60vh] md:overflow-y-auto md:overscroll-contain">
			{#each friendly as r (r.download_url)}
				{@render friendlyCard(r, r === recommended)}
			{/each}
			{#if setAside.length > 0}
				<li>
					<button
						type="button"
						onclick={() => (showSetAside = !showSetAside)}
						aria-expanded={showSetAside}
						class="flex min-h-11 w-full items-center justify-between gap-3 rounded-lg border border-dashed border-border-strong px-3.5 text-left text-[12px] text-fg-subtle transition hover:text-fg-muted lg:min-h-10"
					>
						<span>
							{(setAside.length === 1
								? i18n.releases_set_aside_long_one
								: i18n.releases_set_aside_long_other)({ count: setAside.length })}
						</span>
						<span class="shrink-0 text-accent-text">
							{showSetAside ? i18n.releases_fold_hide() : i18n.releases_fold_show()}
						</span>
					</button>
				</li>
				{#if showSetAside}
					{#each setAside as r (r.download_url)}
						{@render friendlyCard(r, false)}
					{/each}
				{/if}
			{/if}
		</ul>
	{:else if rows.length === 0}
		<div
			class="rounded-lg border border-dashed border-border bg-bg-elevated py-10 text-center text-sm text-fg-muted"
		>
			<p>{i18n.grab_no_releases_filtered()}</p>
			<button
				type="button"
				onclick={() => {
					groupFilter = "";
					indexerFilter = "";
				}}
				class="mt-2 text-xs font-medium text-accent transition hover:text-accent-hover"
			>
				{i18n.common_clear_filters()}
			</button>
		</div>
	{:else}
		<!-- Phone: cards. A row has seven columns of which only two fit, and
		     sideways scrolling to compare seeders is not a comparison. -->
		<ul
			class="flex flex-col gap-2 md:hidden"
		>
			{#each rows as r (r.download_url)}
				<li
					class={twMerge(
						"rounded-lg border border-border bg-bg-elevated p-3",
						r.rejected && "opacity-60",
					)}
				>
					<div class="break-all font-mono text-[12px] leading-snug text-fg [text-wrap:pretty]">
						{r.title}
					</div>
					{#if r.rejected}
						<p class="mt-1 text-[11px] text-status-failed">
							{i18n.release_rejected()}{r.reject_reason
								? ` · ${r.reject_reason}`
								: ""}
						</p>
					{/if}
					{#if r.blocked_at}
						{@render blockedLine(r.blocked_at)}
					{:else if r.previously_grabbed_at}
						<p class="mt-1 flex items-center gap-1 text-[11px] text-status-completed">
							<History size={11} aria-hidden="true" />
							{i18n.releases_seen({ date: fmtDay(r.previously_grabbed_at) })}
						</p>
					{/if}
					<div class="mt-1.5 flex flex-wrap gap-1">
						<span class="rounded-sm bg-bg-card px-1.5 py-px font-mono text-[10px] font-semibold text-fg">
							{langLabel(lang(r))}
						</span>
						{#if r.score !== undefined}
							<span
								class={twMerge(
									"rounded-sm bg-bg-card px-1.5 py-px font-mono text-[10px] tabular font-semibold",
									scoreClass(r.score),
								)}
								title={i18n.release_score_help()}
							>
								{i18n.release_score()}
								{r.score}
							</span>
						{/if}
						{#each r.matched_formats ?? [] as f (f)}
							<span
								class="rounded-sm bg-accent-soft px-1.5 py-px font-mono text-[10px] text-accent-text"
							>
								{f}
							</span>
						{/each}
						{#if r.resolution}
							<span class="rounded-sm bg-bg-card px-1.5 py-px font-mono text-[10px] text-fg-muted">
								{r.resolution}
							</span>
						{/if}
						{#if r.source}
							<span class="rounded-sm bg-bg-card px-1.5 py-px font-mono text-[10px] text-fg-muted">
								{r.source}
							</span>
						{/if}
						{#if r.codec}
							<span class="rounded-sm bg-bg-card px-1.5 py-px font-mono text-[10px] text-fg-muted">
								{r.codec}
							</span>
						{/if}
						{#if r.release_group}
							<span class="rounded-sm bg-bg-card px-1.5 py-px font-mono text-[10px] text-fg-muted">
								{r.release_group}
							</span>
						{/if}
					</div>
					<div class="mt-2.5 flex items-center gap-3">
						<span
							class={twMerge(
								"shrink-0 font-mono text-[11.5px] tabular font-medium",
								seederClass(r.seeders),
							)}
							title={r.no_seeders ? i18n.releases_no_seeders() : undefined}
						>
							▲ {r.seeders}
						</span>
						<span class="shrink-0 font-mono text-[11.5px] tabular text-fg-muted">
							{formatBytes(r.size)}
						</span>
						<span
							class="min-w-0 truncate font-mono text-[11.5px] text-fg-subtle"
							title={fmtDate(r.published_at)}
						>
							{fmtAge(r.published_at)} · {r.indexer ?? "—"}
						</span>
						{@render selectButton(r, "ml-auto")}
					</div>
					{#if filesPath}
						<div class="mt-2">{@render filesToggle(r)}</div>
					{/if}
					{@render filesPanel(r, "mt-2")}
				</li>
			{/each}
		</ul>

		<div
			class="hidden max-h-[60vh] overflow-auto rounded-lg border border-border bg-bg-elevated md:block"
		>
			<table
				class={twMerge(
					"w-full table-fixed text-sm",
					scored ? "min-w-[840px]" : "min-w-[760px]",
				)}
			>
				<thead
					class="sticky top-0 z-10 bg-bg-elevated text-[10px] uppercase tracking-[0.12em] text-fg-subtle [&_th]:bg-surface"
				>
					<tr class="border-b border-border">
						<th
							scope="col"
							aria-sort={ariaSort("title")}
							class="px-4 py-2.5 text-left font-medium"
						>
							<button
								type="button"
								onclick={() => toggle("title")}
								class="touch-hit inline-flex min-w-11 items-center justify-center gap-1 uppercase tracking-[0.12em] transition hover:text-fg"
							>
								{i18n.releases_col_result()}
								{@render sortIcon("title")}
							</button>
						</th>
						<th scope="col" class="w-20 px-3 py-2.5 text-left font-medium">
							{i18n.common_language()}
						</th>
						<th
							scope="col"
							aria-sort={ariaSort("group")}
							class="hidden w-24 px-3 py-2.5 text-left font-medium md:table-cell"
						>
							<button
								type="button"
								onclick={() => toggle("group")}
								class="touch-hit inline-flex min-w-11 items-center justify-center gap-1 uppercase tracking-[0.12em] transition hover:text-fg"
							>
								{i18n.file_group()}
								{@render sortIcon("group")}
							</button>
						</th>
						<th
							scope="col"
							aria-sort={ariaSort("indexer")}
							class="hidden w-28 px-3 py-2.5 text-left font-medium lg:table-cell"
						>
							<button
								type="button"
								onclick={() => toggle("indexer")}
								class="touch-hit inline-flex min-w-11 items-center justify-center gap-1 uppercase tracking-[0.12em] transition hover:text-fg"
							>
								{i18n.common_indexer()}
								{@render sortIcon("indexer")}
							</button>
						</th>
						<th
							scope="col"
							aria-sort={ariaSort("published")}
							class="hidden w-20 px-3 py-2.5 text-right font-medium sm:table-cell"
						>
							<button
								type="button"
								onclick={() => toggle("published")}
								class="touch-hit inline-flex min-w-11 items-center justify-center gap-1 uppercase tracking-[0.12em] transition hover:text-fg"
							>
								{i18n.releases_col_released()}
								{@render sortIcon("published")}
							</button>
						</th>
						{#if scored}
							<th
								scope="col"
								aria-sort={ariaSort("score")}
								class="w-20 px-3 py-2.5 text-right font-medium"
							>
								<button
									type="button"
									onclick={() => toggle("score")}
									title={i18n.release_score_help()}
									class="touch-hit inline-flex min-w-11 items-center justify-center gap-1 uppercase tracking-[0.12em] transition hover:text-fg"
								>
									{i18n.release_score()}
									{@render sortIcon("score")}
								</button>
							</th>
						{/if}
						<th
							scope="col"
							aria-sort={ariaSort("size")}
							class="w-24 px-3 py-2.5 text-right font-medium"
						>
							<button
								type="button"
								onclick={() => toggle("size")}
								class="touch-hit inline-flex min-w-11 items-center justify-center gap-1 uppercase tracking-[0.12em] transition hover:text-fg"
							>
								{i18n.common_size()}
								{@render sortIcon("size")}
							</button>
						</th>
						<th
							scope="col"
							aria-sort={ariaSort("seeders")}
							class="w-24 px-3 py-2.5 text-right font-medium"
						>
							<button
								type="button"
								onclick={() => toggle("seeders")}
								class="touch-hit inline-flex min-w-11 items-center justify-center gap-1 uppercase tracking-[0.12em] transition hover:text-fg"
							>
								{i18n.releases_col_seeders()}
								{@render sortIcon("seeders")}
							</button>
						</th>
						<th
							scope="col"
							class="w-28 px-3 py-2.5 text-right font-medium"
						>
							{i18n.common_action()}
						</th>
					</tr>
				</thead>
				<tbody>
					{#each rows as r (r.download_url)}
						{const pending = $derived(pendingId === r.download_url)}
						<tr
							class={twMerge(
								"border-b border-border last:border-b-0 transition hover:bg-surface",
								r.rejected && "opacity-60",
							)}
						>
							<td class="min-w-0 px-4 py-2.5">
								<div
									class="truncate font-mono text-[12px] text-fg"
									title={r.title}
								>
									{r.title}
								</div>
								{#if r.rejected}
									<div
										class="mt-0.5 truncate text-[11px] text-status-failed"
										title={r.reject_reason ?? i18n.release_rejected()}
									>
										{i18n.release_rejected()}{r.reject_reason
											? ` · ${r.reject_reason}`
											: ""}
									</div>
								{/if}
								{#if r.blocked_at}
									{@render blockedLine(r.blocked_at)}
								{:else if r.previously_grabbed_at}
									<div
										class="mt-0.5 flex items-center gap-1 text-[11px] text-status-completed"
										title={i18n.releases_seen_help()}
									>
										<History size={11} aria-hidden="true" />
										{i18n.releases_seen({ date: fmtDay(r.previously_grabbed_at) })}
									</div>
								{/if}
								<div class="mt-1 flex flex-wrap gap-1">
									{#each r.matched_formats ?? [] as f (f)}
										<span
											class="rounded-sm bg-accent-soft px-1.5 py-px font-mono text-[10px] text-accent-text"
										>
											{f}
										</span>
									{/each}
									{#if r.resolution}
										<span class="rounded-sm bg-bg-card px-1.5 py-px font-mono text-[10px] text-fg-muted">
											{r.resolution}
										</span>
									{/if}
									{#if r.source}
										<span class="rounded-sm bg-bg-card px-1.5 py-px font-mono text-[10px] text-fg-muted">
											{r.source}
										</span>
									{/if}
									{#if r.codec}
										<span class="rounded-sm bg-bg-card px-1.5 py-px font-mono text-[10px] text-fg-muted">
											{r.codec}
										</span>
									{/if}
								</div>
								{#if filesPath}
									<div class="mt-1">{@render filesToggle(r)}</div>
								{/if}
							</td>
							<td
								class="truncate px-3 py-2.5 font-mono text-[11.5px] text-fg"
								title={langHelp(lang(r))}
							>
								{langLabel(lang(r))}
							</td>
							<td
								class="hidden truncate px-3 py-2.5 font-mono text-[11.5px] text-fg-muted md:table-cell"
							>
								{r.release_group ?? "—"}
							</td>
							<td
								class="hidden truncate px-3 py-2.5 font-mono text-[11.5px] text-fg-muted lg:table-cell"
							>
								{r.indexer ?? "—"}
							</td>
							<td
								class="hidden whitespace-nowrap px-3 py-2.5 text-right font-mono text-[11.5px] tabular text-fg-muted sm:table-cell"
								title={fmtDate(r.published_at)}
							>
								{fmtAge(r.published_at)}
							</td>
							{#if scored}
								<td
									class={twMerge(
										"whitespace-nowrap px-3 py-2.5 text-right font-mono text-[11.5px] tabular font-medium",
										scoreClass(r.score ?? 0),
									)}
								>
									{r.score ?? 0}
								</td>
							{/if}
							<td
								class="whitespace-nowrap px-3 py-2.5 text-right font-mono text-[11.5px] tabular text-fg-muted"
							>
								{formatBytes(r.size)}
							</td>
							<td
								class={twMerge(
									"whitespace-nowrap px-3 py-2.5 text-right font-mono text-[11.5px] tabular font-medium",
									seederClass(r.seeders),
								)}
								title={r.no_seeders ? i18n.releases_no_seeders() : undefined}
							>
								▲ {r.seeders}
							</td>
							<td class="px-3 py-2.5 text-right">
								<Button
									size="sm"
									class="lg:h-7"
									type="button"
									onclick={() => onSelect(r)}
									disabled={pending || grab.isPending}
								
								>
									{#if pending}
										<LoaderCircle
											size={12}
											class="animate-spin"
											aria-hidden="true"
										/>
									{:else}
										<Download size={12} aria-hidden="true" />
									{/if}
									{i18n.releases_select()}
								</Button>
							</td>
						</tr>
						{#if filesPath && filesFor === r.download_url}
							<tr class="border-b border-border last:border-b-0">
								<td colspan={scored ? 9 : 8} class="px-4 pb-3 pt-0">
									<ReleaseFilesPanel path={filesPath} release={r} kind={filesKind} />
								</td>
							</tr>
						{/if}
					{/each}
				</tbody>
			</table>
		</div>
	{/if}
{/if}

<Dialog
	open={confirmFor !== null}
	size={canFillGaps ? "xl" : "md"}
	title={canFillGaps
		? gapText.title()
		: replaceCount > 1
			? i18n.replace_confirm_title_many()
			: i18n.replace_confirm_title()}
	actions={[
		{ label: i18n.common_cancel(), variant: "ghost" },
		{
			label: i18n.replace_confirm_action(),
			variant: "danger",
			onClick: () => {
				if (confirmFor) doGrab(confirmFor, true);
			},
		},
		// Last, so it is the decisive button: rightmost from sm, on top of the
		// stack below it. Keeping what is there is the safer answer.
		...(canFillGaps
			? [
					{
						label: gapText.action(),
						variant: "primary" as const,
						onClick: () => {
							if (confirmFor) doGrab(confirmFor, false);
						},
					},
				]
			: []),
	]}
	onClose={() => (confirmFor = null)}
>
	<p class="text-sm leading-relaxed text-fg-muted">
		{#if canFillGaps}
			{(missingCount === 1 ? gapText.one : gapText.other)({ count: missingCount })}
		{:else if replaceCount > 1}
			{i18n.replace_confirm_body_many({ count: replaceCount })}
		{:else}
			{i18n.replace_confirm_body()}
		{/if}
	</p>
	{#if existing && replaceCount === 1}
		<div class="mt-3.5 rounded-md border border-border bg-bg-base px-3 py-2.5">
			<div class="eyebrow text-[9.5px] text-fg-subtle">
				{i18n.replace_current_file()}
			</div>
			{#if existing.name}
				<div class="mt-1 break-all font-mono text-[11.5px] text-fg">{existing.name}</div>
			{/if}
			<div class="mt-2 flex flex-wrap gap-1.5">
				{#if existing.lang}
					{@render langStatic(existing.lang)}
				{/if}
				{#if existing.quality}
					<span class="inline-flex h-6 whitespace-nowrap items-center rounded-sm bg-bg-card px-2 text-[12px] font-medium text-fg-muted">
						{existing.quality}
					</span>
				{/if}
				{#if existing.size}
					<span class="inline-flex h-6 whitespace-nowrap items-center rounded-sm bg-bg-card px-2 text-[12px] font-medium text-fg-muted">
						{formatBytes(existing.size)}
					</span>
				{/if}
			</div>
		</div>
	{/if}
	{#if confirmFor}
		{const pickQuality = $derived(qualityWord(confirmFor))}
		<div class="mt-2.5 flex flex-wrap items-center gap-1.5 text-[12px] text-fg-subtle">
			<span class="mr-0.5">{canFillGaps ? i18n.replace_picked() : i18n.replace_replaced_by()}</span>
			{#if music}
				<span class="inline-flex h-6 whitespace-nowrap items-center gap-1.5 rounded-sm bg-bg-card px-2 text-[12px] font-semibold text-fg">
					<Music size={13} aria-hidden="true" />
					{tierLabel(confirmFor.audio_tier ?? releaseTier(confirmFor.source))}
					{#if confirmFor.source}<span class="font-mono text-[10.5px] font-medium text-fg-subtle">{confirmFor.source}</span>{/if}
				</span>
			{:else if books}
				<span class="inline-flex h-6 whitespace-nowrap items-center rounded-sm bg-bg-card px-2 text-[12px] font-semibold text-fg">
					{formatLabel(confirmFor.slot ?? releaseFormat(confirmFor.source))}
				</span>
			{:else}
				{@render langStatic(lang(confirmFor))}
			{/if}
			{#if pickQuality}
				<span class="inline-flex h-6 whitespace-nowrap items-center rounded-sm bg-bg-card px-2 text-[12px] font-medium text-fg-muted">
					{pickQuality}
				</span>
			{/if}
			<span class="inline-flex h-6 whitespace-nowrap items-center rounded-sm bg-bg-card px-2 text-[12px] font-medium text-fg-muted">
				{formatBytes(confirmFor.size)}
			</span>
		</div>
	{/if}
	{#if confirmFor && filesPath}
		<div class="mt-3.5">
			<ReleaseFilesPanel path={filesPath} release={confirmFor} kind={filesKind} />
		</div>
	{/if}
</Dialog>
