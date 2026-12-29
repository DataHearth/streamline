<script lang="ts">
	import ChangeBanners from "@components/changes/ChangeBanners.svelte";
	import SearchButtons from "@components/shared/SearchButtons.svelte";
	import SearchOutcome from "@components/shared/SearchOutcome.svelte";
	import { createAutoSearch } from "@lib/auto-search.svelte";
	import { createQuery } from "@tanstack/svelte-query";
	import { params, goto } from "@roxi/routify";
	import { onMount } from "svelte";
	import { fromAction } from "svelte/attachments";
	import { oneOf, param, setParam, syncRouteQuery } from "@lib/url-state.svelte";
	import { api, errorText } from "@lib/api";
	import { auth } from "@lib/auth.svelte";
	import { createAction, deleteFailed, monitorToast, MOVIES, refreshFailed, updateFailed } from "@lib/actions";
	import { twMerge } from "tailwind-merge";
	import type { Movie, QualityProfile } from "@lib/types";
	import MovieDetailHero from "@components/movies/MovieDetailHero.svelte";
	import MonitorToggle from "@components/shared/MonitorToggle.svelte";
	import DetailAbout from "@components/shared/DetailAbout.svelte";
	import MovieDetailInfo from "@components/movies/MovieDetailInfo.svelte";
	import DetailHistory, {
		HISTORY_KINDS,
		type HistoryKind,
	} from "@components/shared/DetailHistory.svelte";
	import { swipeTabs } from "@lib/swipe-tabs";
	import DetailCast from "@components/shared/DetailCast.svelte";
	import MovieDetailSimilar from "@components/movies/MovieDetailSimilar.svelte";
	import PhoneActionBar from "@components/shared/PhoneActionBar.svelte";
	import PlayOnMenu from "@components/shared/PlayOnMenu.svelte";
	import MovieKebabMenu from "@components/movies/MovieKebabMenu.svelte";
	import ManualSearchModal from "@components/movies/ManualSearchModal.svelte";
	import { existingFromMediaFile } from "@lib/release-facts";
	import { defaultProfileName } from "@lib/quality-profiles";
	import QualityProfileModal from "@components/shared/QualityProfileModal.svelte";
	import RenameMoviePreviewModal from "@components/movies/RenameMoviePreviewModal.svelte";
	import DeleteTitleDialog from "@components/shared/DeleteTitleDialog.svelte";
	import ReidentifyDialog from "@components/shared/ReidentifyDialog.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import { documentTitle } from "@lib/page-title.svelte";

	type Tab = "overview" | "history" | "cast";
	const TABS: { key: Tab; label: string }[] = [
		{ key: "overview", label: i18n.common_overview() },
		{ key: "history", label: i18n.common_history() },
		{ key: "cast", label: i18n.detail_cast() },
	];
	const TAB_KEYS = TABS.map((t) => t.key);

	let routeParams = $state<Record<string, string>>({});
	let navigate = $state<(path: string) => void>(() => {});
	onMount(() => {
		const u1 = params.subscribe((p) => (routeParams = p));
		const u2 = goto.subscribe((fn) => (navigate = fn));
		return () => {
			u1();
			u2();
		};
	});
	const movieId = $derived(Number(routeParams.id));

	let tab = $state<Tab>("overview");
	let tabTrack = $state<HTMLElement | null>(null);
	let historyKind = $state<HistoryKind>("all");

	syncRouteQuery(
		/^\/movies\/\d+$/,
		(p) => {
			tab = oneOf(param(p, "tab"), TAB_KEYS, "overview");
			historyKind = oneOf(param(p, "events"), HISTORY_KINDS, "all");
		},
		() => {
			const p = new URLSearchParams();
			setParam(p, "tab", tab, "overview");
			if (tab === "history") setParam(p, "events", historyKind, "all");
			return p;
		},
	);

	const movieQuery = createQuery<Movie>(() => ({
		queryKey: ["movie", movieId],
		queryFn: () => api<Movie>(`/movies/${movieId}`),
		enabled: Number.isFinite(movieId) && movieId > 0,
	}));
	const qpQuery = createQuery<QualityProfile[]>(() => ({
		queryKey: ["quality-profiles"],
		queryFn: () => api<QualityProfile[]>("/quality-profiles"),
	}));

	let movie = $derived(movieQuery.data);
	$effect(() => documentTitle.claim(`/movies/${movieId}`, [movie?.title]));
	let hasFiles = $derived((movie?.media_files?.length ?? 0) > 0);
	let defaultQpName = $derived(
		defaultProfileName(qpQuery.data, "movie"),
	);
	let qpName = $derived(
		movie?.quality_profile || defaultQpName || i18n.quality_server_default(),
	);

	let searchOpen = $state(false);
	let qpOpen = $state(false);
	let renameOpen = $state(false);
	let deleteOpen = $state(false);
	let reidentifyOpen = $state(false);

	const refresh = createAction(() => ({
		run: () => api<Movie>(`/movies/${movieId}/refresh-metadata`, { method: "POST" }),
		refresh: MOVIES,
		failed: refreshFailed,
		succeeded: () => i18n.movie_refresh_requested(),
	}));

	const autoSearch = createAutoSearch();
	let searchKey = $derived(`movie:${movieId}`);
	let search = $derived(autoSearch.state(searchKey));
	const searchNow = () =>
		void autoSearch.run(searchKey, {
			path: `/movies/${movieId}/search-now`,
			owner: `movie_id=${movieId}`,
			failed: i18n.search_no_indexer_answered,
			refresh: MOVIES,
		});
	// Missing: no file on disk and nothing on its way to be one.
	let missing = $derived(
		!!movie &&
			(movie.status === "wanted" || movie.status === "failed" || movie.status === "available") &&
			!movie.media_files?.some((f) => !f.missing_from_disk),
	);
	const openManual = () => (searchOpen = true);

	const monitor = createAction<boolean>(() => ({
		run: (next) => api<Movie>(`/movies/${movieId}`, { method: "PATCH", body: { monitored: next } }),
		refresh: MOVIES,
		failed: updateFailed,
		succeeded: (next) => monitorToast(next),
	}));

	const saveProfile = createAction<string>(() => ({
		run: (profile) => api<Movie>(`/movies/${movieId}`, { method: "PATCH", body: { quality_profile: profile } }),
		refresh: MOVIES,
		failed: updateFailed,
		succeeded: () => i18n.movie_quality_updated(),
		after: () => (qpOpen = false),
	}));

	// Only the list is re-read: the detail is gone, and re-reading it would
	// flash a 404 before the navigation lands.
	const del = createAction<boolean>(() => ({
		run: (withFiles) => api(`/movies/${movieId}?delete_files=${withFiles}`, { method: "DELETE" }),
		refresh: [["movies"]],
		failed: deleteFailed,
		succeeded: () => i18n.movie_deleted(),
		after: () => navigate("/movies"),
	}));

	function onKebabPick(a: string) {
		if (a === "quality") qpOpen = true;
		else if (a === "rename") renameOpen = true;
		else if (a === "refresh") refresh.mutate();
		else if (a === "reidentify") reidentifyOpen = true;
		else if (a === "delete") deleteOpen = true;
	}
</script>

{#if movieQuery.isLoading}
	<section class="relative overflow-hidden bg-bg-deep">
		<div
			class="flex w-full items-stretch gap-10 px-4 py-16 md:px-8"
		>
			<div
				class="aspect-[2/3] w-[200px] animate-pulse rounded-lg bg-bg-card/60 motion-reduce:animate-none"
			></div>
			<div class="flex flex-1 flex-col gap-3">
				<div
					class="h-8 w-2/3 animate-pulse rounded bg-bg-card/60 motion-reduce:animate-none"
				></div>
				<div
					class="h-5 w-1/3 animate-pulse rounded bg-bg-card/60 motion-reduce:animate-none"
				></div>
				<div
					class="mt-auto h-24 w-full animate-pulse rounded bg-bg-card/60 motion-reduce:animate-none"
				></div>
			</div>
		</div>
	</section>
{:else if movieQuery.isError}
	<div
		class="mx-4 mt-4 rounded-lg border border-dashed border-status-failed/40 bg-status-failed/5 py-12 text-center md:mx-8"
	>
		<p class="text-sm font-semibold text-status-failed">
			{i18n.movies_load_failed()}
		</p>
		<p class="mt-1 text-xs text-fg-subtle">
			{errorText(movieQuery.error, i18n.common_unknown_error())}
		</p>
	</div>
{:else if movie}
	<MovieDetailHero {movie}>
		{#snippet actions()}
			<!-- No "Downloading…" chip: the hero's status pill already says it. -->
			{#if auth.canAddDirectly}
				<MonitorToggle monitored={movie.monitored ?? false} onToggle={() => monitor.mutate(!(movie.monitored ?? false))} pending={monitor.isPending} size="md" backdrop />

				<PlayOnMenu
					path={`/movies/${movie.id}/play-on`}
					queryKey={["movie", movie.id, "play-on"]}
					disabled={!hasFiles}
					disabledTitle={i18n.movies_available_after_import()}
				/>

				<SearchButtons size="row" labelFrom={720} onAuto={missing ? searchNow : undefined} {search} onManual={openManual} />

				<MovieKebabMenu onPick={onKebabPick} disabledActions={hasFiles ? [] : ["rename"]} />
			{/if}
		{/snippet}
		{#snippet outcome()}
			<SearchOutcome {search} onRetry={searchNow} onManual={openManual} class="mt-3" />
		{/snippet}
	</MovieDetailHero>

	<ChangeBanners type="movie" id={movie.id} class="px-4 pt-4 md:px-8" />

	<nav
		aria-label={i18n.movies_sections()}
		class="sticky top-(--top-bar-height) z-10 border-b border-border bg-bg-deep/70 px-4 backdrop-blur-md saturate-150 md:px-8"
	>
		<div bind:this={tabTrack} class="tabs-track flex w-full gap-0.5">
			{#each TABS as t (t.key)}
				{const active = $derived(tab === t.key)}
				<button
					type="button"
					onclick={() => (tab = t.key)}
					aria-current={active ? "page" : undefined}
					class={twMerge(
						"relative -mb-px shrink-0 px-4 py-3.5 text-[13px] font-medium transition",
						active ? "text-fg" : "text-fg-subtle hover:text-fg",
					)}
				>
					<span>{t.label}</span>
					{#if active}
						<span
							aria-hidden="true"
							class="absolute inset-x-3 -bottom-px h-0.5 rounded-t-sm bg-accent"
						></span>
					{/if}
				</button>
			{/each}
		</div>
	</nav>

	<div
		{@attach fromAction(swipeTabs<Tab>, () => ({ keys: TABS.map((t) => t.key), current: tab, onChange: (k) => (tab = k), track: tabTrack }))}
		class={twMerge(
			"min-h-[60dvh] w-full px-4 pt-6 md:px-8 md:pb-6",
			auth.canAddDirectly ? "pb-24" : "pb-6",
		)}
	>
		{#if tab === "overview"}
			<div
				class="grid grid-cols-1 gap-6 md:grid-cols-[1fr_260px] md:grid-rows-[auto_1fr] md:items-start md:gap-7 lg:grid-cols-[1fr_320px] lg:gap-10"
			>
				<DetailAbout
					overview={movie.overview}
					cast={movie.cast ?? []}
					onViewAllCast={() => (tab = "cast")}
				/>
				<MovieDetailInfo {movie} qualityProfileName={qpName} />
				<!-- Similar is the left column's second row, and the aside spans both:
				     the overview's left content is short enough that one row left ~330px
				     of the 320px column's height with nothing beside it. DOM order stays
				     About → Info → Similar so the one-column phone layout is unchanged;
				     the placement only applies from md. -->
				<div class="min-w-0 md:col-start-1 md:row-start-2">
					<MovieDetailSimilar movieId={movie.id} />
				</div>
			</div>
		{:else if tab === "history"}
			<DetailHistory movieId={movie.id} bind:kind={historyKind} />
		{:else if tab === "cast"}
			<DetailCast cast={movie.cast ?? []} />
			{#if movie.crew?.length}
				<h3 class="mb-3 mt-8 eyebrow text-[11px] text-fg-subtle">{i18n.cast_crew()}</h3>
				<DetailCast cast={movie.crew} />
			{/if}
		{/if}
	</div>

	{#if auth.canAddDirectly}
		<!-- Phone: the action row the hero gives up, pinned above the bottom nav so
		     playing and searching are in reach from anywhere in the page. Its main
		     button is what the movie needs: the automatic search while its file is
		     missing, then Play on. -->
		<PhoneActionBar label={i18n.movies_actions()}>
			{#snippet above()}
				<SearchOutcome {search} onRetry={searchNow} onManual={openManual} onDismiss={() => autoSearch.dismiss(searchKey)} />
			{/snippet}
			{#if !missing && search.phase !== "running"}
				<PlayOnMenu
					primary
					path={`/movies/${movie.id}/play-on`}
					queryKey={["movie", movie.id, "play-on"]}
					disabled={!hasFiles}
					disabledTitle={i18n.movies_available_after_import()}
				/>
				<SearchButtons bar beside onManual={openManual} />
			{:else}
				<SearchButtons bar onAuto={searchNow} {search} onManual={openManual} />
			{/if}

			<MonitorToggle monitored={movie.monitored ?? false} onToggle={() => monitor.mutate(!(movie.monitored ?? false))} pending={monitor.isPending} class="rounded-md" />

			<MovieKebabMenu onPick={onKebabPick} disabledActions={hasFiles ? [] : ["rename"]} />
		</PhoneActionBar>
	{/if}

	<ManualSearchModal
		open={searchOpen}
		movieId={movie.id}
		scopeLabel={movie.year ? `${movie.title} (${movie.year})` : movie.title}
		existing={movie.media_files?.[0] ? existingFromMediaFile(movie.media_files[0]) : null}
		onClose={() => (searchOpen = false)}
	/>
	<QualityProfileModal
		open={qpOpen}
		current={movie.quality_profile}
		profiles={qpQuery.data ?? []}
		saving={saveProfile.isPending}
		onClose={() => (qpOpen = false)}
		onSave={(p) => saveProfile.mutate(p)}
	/>
	<RenameMoviePreviewModal
		open={renameOpen}
		movieId={movie.id}
		onClose={() => (renameOpen = false)}
	/>
	<ReidentifyDialog
		open={reidentifyOpen}
		kind="movie"
		id={movie.id}
		currentTitle={movie.title}
		onClose={() => (reidentifyOpen = false)}
	/>

	<DeleteTitleDialog
		open={deleteOpen}
		title={i18n.movie_remove_title({ title: movie.title })}
		body={i18n.movie_remove_body()}
		filesLabel={i18n.movie_delete_files_label()}
		filesNote={i18n.common_cannot_undo()}
		canDeleteFiles={hasFiles}
		pending={del.isPending}
		onClose={() => (deleteOpen = false)}
		onConfirm={(withFiles) => del.mutate(withFiles)}
	/>
{/if}

<style>
	.tabs-track {
		overflow-x: auto;
		overflow-y: hidden;
		scrollbar-width: none;
	}
	.tabs-track::-webkit-scrollbar {
		display: none;
	}
</style>
