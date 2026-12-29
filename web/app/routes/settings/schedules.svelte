<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import { onMount } from "svelte";
	import SkeletonList from "@components/shared/SkeletonList.svelte";
	import {
		createQuery,
		createMutation,
		useQueryClient,
	} from "@tanstack/svelte-query";
	import { createForm } from "@tanstack/svelte-form";
	import * as v from "valibot";
	import { api, errorText } from "@lib/api";
	import { config } from "@lib/config.svelte";
	import { toast } from "@lib/toast";
	import { scheduleInterval } from "@lib/schemas";
	import type { Schedule, ScheduleList } from "@lib/types";
	import Modal from "@components/modals/Modal.svelte";
	import ScheduleRow from "@components/settings/ScheduleRow.svelte";
	import ScheduleTouchList from "@components/settings/ScheduleTouchList.svelte";
	import ScheduleActionSheet from "@components/settings/ScheduleActionSheet.svelte";
	import TextField from "@components/forms/TextField.svelte";
	import ReadOnlyFieldset from "@components/settings/ReadOnlyFieldset.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	const JOB_DESCRIPTIONS: Record<string, string> = {
		"movie-rss-sync": i18n.schedule_rss_movies(),
		"tv-rss-sync": i18n.schedule_rss_series(),
		"movie-missing-search":
			i18n.schedule_search_movies(),
		"tv-missing-search":
			i18n.schedule_search_series(),
		"movie-metadata-refresh": i18n.schedule_refresh_movies(),
		"tv-metadata-refresh": i18n.schedule_refresh_series(),
		"music-missing-search": i18n.schedule_search_music(),
		"music-metadata-refresh": i18n.schedule_refresh_music(),
		"book-missing-search": i18n.schedule_search_books(),
		"book-metadata-refresh": i18n.schedule_refresh_books(),
		"movie-orphan-scan":
			i18n.schedule_scan_movies(),
		"tv-orphan-scan":
			i18n.schedule_scan_series(),
		"download-monitor":
			i18n.schedule_track_torrents(),
		"import-scan": i18n.schedule_import_walk(),
		"media-probe": i18n.schedule_media_probe(),
		cleanup: i18n.schedule_purge_downloads(),
		"purge-sessions": i18n.schedule_purge_sessions(),
		"purge-api-keys": i18n.schedule_purge_api_keys(),
		"purge-oauth-grants": i18n.schedule_purge_oauth_grants(),
		"purge-uploads": i18n.schedule_purge_uploads(),
		"title-removals": i18n.schedule_title_removals(),
		"extension-cache-sweep": i18n.schedule_extension_cache_sweep(),
		"drift-check":
			i18n.schedule_verify_files(),
		"file-selection": i18n.schedule_file_selection(),
		"music-tag-sync": i18n.schedule_music_tag_sync(),
		"database-backup": i18n.schedule_database_backup(),
		"cardigann-update": i18n.schedule_cardigann_update(),
	};

	const qc = useQueryClient();

	// The event stream writes every frame into the same cache entry the poll
	// fills, so nothing downstream knows which one delivered it. The poll only
	// ticks while the stream is down: the first paint before it connects, and
	// the gap while EventSource reconnects after a drop.
	let streaming = $state(false);

	const list = createQuery<ScheduleList>(() => ({
		queryKey: ["schedules"],
		queryFn: () => api<ScheduleList>("/schedules"),
		refetchInterval: streaming ? false : 10_000,
	}));

	onMount(() => {
		const events = new EventSource("/api/v1/schedules/events");
		events.addEventListener("schedules", (e) => {
			streaming = true;
			qc.setQueryData(["schedules"], JSON.parse(e.data) as ScheduleList);
		});
		events.onerror = () => {
			streaming = false;
		};
		return () => events.close();
	});

	let editing = $state<Schedule | null>(null);
	let modalOpen = $state(false);
	// Touch: the row's trailing ⋯ opens this instead of carrying three 28px
	// buttons. See ScheduleActionSheet.
	let menuJob = $state<Schedule | null>(null);

	const save = createMutation<Schedule, Error, { interval: string }>(() => ({
		mutationFn: (body) => {
			if (!editing) throw new Error("no row selected");
			return api<Schedule>(
				`/schedules/${encodeURIComponent(editing.name)}`,
				{ method: "PATCH", body },
			);
		},
		onSuccess: (resp) => {
			qc.setQueryData(
				["schedules"],
				(prev: ScheduleList | undefined) => ({
					items: (prev?.items ?? []).map((s) =>
						s.name === resp.name ? resp : s,
					),
				}),
			);
			toast.ok(i18n.schedule_updated());
			modalOpen = false;
			editing = null;
		},
		onError: (err) => toast.err(errorText(err)),
	}));

	const form = createForm(() => ({
		defaultValues: { interval: "" },
		validators: { onChange: v.object({ interval: scheduleInterval }) },
		onSubmit: ({ value }) => save.mutate(value),
	}));

	function openEdit(s: Schedule) {
		editing = s;
		form.reset({ interval: s.interval });
		modalOpen = true;
	}

	let items = $derived(list.data?.items ?? []);
	let userItems = $derived(items.filter((s) => !s.system));
	let systemItems = $derived(items.filter((s) => s.system));
	// At startup the server refuses a run of any job until the once jobs have
	// ended (409 scheduler_starting), so every Run control is disabled, not
	// only the running job's. The list carries no startup flag: a once job
	// seen running stands for it, which also covers one run again by hand.
	let runBlocked = $derived(items.some((s) => s.once && s.running));

	// The jobs sorted by name interleave the libraries — movie-rss-sync
	// sits between movie-orphan-scan and tv-metadata-refresh, so reading "what
	// runs for my series" means scanning the whole table. The name prefix is the
	// grouping the jobs already have; this just shows it.
	const JOB_GROUPS: { key: string; label: string; match: (n: string) => boolean }[] =
		[
			{
				key: "movies",
				label: i18n.movies_label(),
				match: (n) => n.startsWith("movie-"),
			},
			{
				key: "series",
				label: i18n.settings_series(),
				match: (n) => n.startsWith("tv-"),
			},
			{
				key: "music",
				label: i18n.music_label(),
				match: (n) => n.startsWith("music-"),
			},
			{
				key: "books",
				label: i18n.books_label(),
				match: (n) => n.startsWith("book-"),
			},
			{
				key: "downloads",
				label: i18n.schedules_group_downloads(),
				match: (n) => n === "download-monitor" || n === "import-scan",
			},
			{
				key: "maintenance",
				label: i18n.schedules_group_maintenance(),
				match: () => true,
			},
		];

	function groupSchedules(rows: Schedule[]) {
		return JOB_GROUPS.map((g, i) => ({
			...g,
			rows: rows.filter(
				(s) => JOB_GROUPS.findIndex((c) => c.match(s.name)) === i,
			),
		})).filter((g) => g.rows.length > 0);
	}

	let userGroups = $derived(groupSchedules(userItems));
</script>

<div>
	<header>
		<p class="text-sm text-fg-muted">
			{i18n.schedules_intro()}
		</p>
	</header>

	{#if list.isPending}
		<div class="mt-6 space-y-3"><SkeletonList variant="row" count={5} /></div>
	{:else if list.isError}
		<p class="mt-6 text-sm text-status-failed">
			{i18n.err_load_failed_detail({ reason: errorText(list.error) })}
		</p>
	{:else if items.length === 0}
		<p class="mt-6 text-sm text-fg-muted">{i18n.schedule_none()}</p>
	{:else}
		<ScheduleTouchList
			{items}
			descriptions={JOB_DESCRIPTIONS}
			onMenu={(s) => (menuJob = s)}
		/>

		<!-- The six-column table needs ~680px; below lg the settings content column
		     never has it (at 834 a sidebar from md would leave 430px), so it does
		     not try. -->
		<div class="hidden lg:block">
		<div
			class="mt-6 overflow-x-auto rounded-lg border border-border bg-bg-elevated"
		>
			<table class="w-full text-sm">
				<thead
					class="bg-surface text-left text-xs uppercase tracking-wider text-fg-muted"
				>
					<tr>
						<th class="px-4 py-2.5 font-semibold">{i18n.schedule_job()}</th>
						<th class="px-4 py-2.5 font-semibold">{i18n.field_interval()}</th>
						<th class="px-4 py-2.5 font-semibold">{i18n.schedule_last_run()}</th>
						<th class="px-4 py-2.5 font-semibold">{i18n.common_status()}</th>
						<th class="px-4 py-2.5 font-semibold">{i18n.schedule_next_run()}</th>
						<th class="px-4 py-2.5 text-right font-semibold">{i18n.common_actions()}</th>
					</tr>
				</thead>
				{#each userGroups as g (g.key)}
					<tbody class="divide-y divide-border border-t border-border">
						<tr class="bg-surface/50">
							<th
								colspan="6"
								scope="colgroup"
								class="px-4 py-1.5 text-left eyebrow text-[10px] text-fg-subtle"
							>
								{g.label}
							</th>
						</tr>
						{#each g.rows as s (s.name)}
							<ScheduleRow
								row={s}
								description={JOB_DESCRIPTIONS[s.name]}
								{runBlocked}
								onEdit={openEdit}
							/>
						{/each}
					</tbody>
				{/each}
			</table>
		</div>

		{#if systemItems.length > 0}
			<div
				class="my-4 flex items-center gap-3"
				aria-hidden="true"
			>
				<span
					class="eyebrow text-[10px] text-fg-subtle"
				>
					{i18n.settings_system()}
				</span>
				<div class="h-px flex-1 bg-border"></div>
				<span
					class="eyebrow text-[10px] text-fg-subtle"
				>
					{i18n.schedules_predefined()}
				</span>
			</div>

			<div
				class="overflow-x-auto rounded-lg border border-border bg-bg-elevated/60"
			>
				<table class="w-full text-sm">
					<thead
						class="bg-surface text-left text-xs uppercase tracking-wider text-fg-muted"
					>
						<tr>
							<th class="px-4 py-2.5 font-semibold">{i18n.schedule_job()}</th>
							<th class="px-4 py-2.5 font-semibold">{i18n.field_interval()}</th>
							<th class="px-4 py-2.5 font-semibold">{i18n.schedule_last_run()}</th>
							<th class="px-4 py-2.5 font-semibold">{i18n.common_status()}</th>
							<th class="px-4 py-2.5 font-semibold">{i18n.schedule_next_run()}</th>
							<th class="px-4 py-2.5 text-right font-semibold"></th>
						</tr>
					</thead>
					<tbody class="divide-y divide-border">
						{#each systemItems as s (s.name)}
							<ScheduleRow
								row={s}
								description={JOB_DESCRIPTIONS[s.name]}
								{runBlocked}
								onEdit={openEdit}
							/>
						{/each}
					</tbody>
				</table>
			</div>
		{/if}
		</div>
	{/if}

	<p class="mt-3 text-xs text-fg-subtle">
		{i18n.schedule_tip_prefix()}
		<code class="rounded bg-bg-card px-1.5 py-0.5 font-mono text-fg-muted"
			>15m</code
		>,
		<code class="rounded bg-bg-card px-1.5 py-0.5 font-mono text-fg-muted"
			>24h</code
		>,
		<code class="rounded bg-bg-card px-1.5 py-0.5 font-mono text-fg-muted"
			>30s</code
		>{i18n.schedule_tip_suffix()}
	</p>
</div>

<ScheduleActionSheet
	job={menuJob}
	{runBlocked}
	onClose={() => (menuJob = null)}
	onEditInterval={openEdit}
/>

<Modal
	open={modalOpen}
	title={editing ? i18n.schedule_edit_interval_for({ name: editing.name }) : i18n.schedule_edit_interval()}
	size="md"
	onClose={() => (modalOpen = false)}
>
	<form
		id="schedule-form"
		onsubmit={(e) => {
			e.preventDefault();
			form.handleSubmit();
		}}
	>
		<ReadOnlyFieldset>
			<form.Field name="interval">
				{#snippet children(field)}
					<TextField
						{field}
						label={i18n.field_interval()}
						placeholder="15m"
						help={i18n.schedule_interval_help()}
					/>
				{/snippet}
			</form.Field>
		</ReadOnlyFieldset>
	</form>

	{#snippet footer()}
		<Button
			variant="secondary"
			type="button"
			onclick={() => (modalOpen = false)}
		
		>
			{i18n.common_cancel()}
		</Button>
		<Button
			type="submit"
			form="schedule-form"
			disabled={config.readOnly || !form.state.canSubmit || form.state.isSubmitting}
		>
			{form.state.isSubmitting ? i18n.common_saving() : i18n.common_save()}
		</Button>
	{/snippet}
</Modal>
