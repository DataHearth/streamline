<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import KebabMenu from "@components/shared/KebabMenu.svelte";
	import BottomSheet from "@components/shared/BottomSheet.svelte";
	import Dialog from "@components/modals/Dialog.svelte";
	import Modal from "@components/modals/Modal.svelte";
	import SkeletonList from "@components/shared/SkeletonList.svelte";
	import { createQuery, createMutation, useQueryClient } from "@tanstack/svelte-query";
	import { onMount } from "svelte";
	import { Check, Copy, DatabaseBackup, Download, Ellipsis, ExternalLink, Info, Loader, Puzzle, RotateCcw, Trash2, TriangleAlert } from "@lucide/svelte";
	import { api, errorText } from "@lib/api";
	import { EXTENSIONS_KEY, EXTENSIONS_PATH, type ExtensionList } from "@lib/extensions";
	import { toast } from "@lib/toast";
	import { formatBytes } from "@lib/format";
	import { formatDate, formatDateTime, formatRelative } from "@lib/dates";
	import type { Backup, BackupKind, BackupList, BackupRun } from "@lib/types";
	import { createMediaQuery, FROM_LG } from "@lib/viewport.svelte";
	import { getLocale } from "@lib/paraglide/runtime.js";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// Nothing here writes the configuration, so the page does not call
	// markConfigForm() and stays usable on a read-only instance.

	const KIND: Record<BackupKind, { label: string; help: string }> = {
		scheduled: { label: i18n.backups_kind_scheduled(), help: i18n.backups_kind_scheduled_help() },
		"pre-migration": { label: i18n.backups_kind_pre_migration(), help: i18n.backups_kind_pre_migration_help() },
		manual: { label: i18n.backups_kind_manual(), help: i18n.backups_kind_manual_help() },
		"pre-restore": { label: i18n.backups_kind_pre_restore(), help: i18n.backups_kind_pre_restore_help() },
	};
	const GUIDE = "https://github.com/DataHearth/streamline/wiki/GitOps-and-Kubernetes#backups";
	const KEY = ["backups"];

	const qc = useQueryClient();
	const desktop = createMediaQuery(FROM_LG);

	const list = createQuery<BackupList>(() => ({
		queryKey: KEY,
		queryFn: () => api<BackupList>("/backups"),
		refetchInterval: (q) => (q.state.data?.run?.state === "running" ? 1000 : false),
	}));
	const exts = createQuery<ExtensionList>(() => ({
		queryKey: EXTENSIONS_KEY,
		queryFn: () => api<ExtensionList>(EXTENSIONS_PATH),
	}));

	let items = $derived(list.data?.items ?? []);
	let run = $derived(list.data?.run);
	let running = $derived(run?.state === "running");
	let pct = $derived(run?.total_bytes ? Math.min(100, Math.round((run.written_bytes / run.total_bytes) * 100)) : 0);
	let manual = $derived(items.filter((b) => b.kind === "manual"));
	let keep = $derived(list.data?.retention.manual ?? 0);

	let menu = $state<Backup | null>(null);
	let deleting = $state<Backup | null>(null);
	let restoring = $state<string | null>(null);
	let copied = $state(false);

	let rotateNote = $derived.by(() => {
		if (keep === 0 || manual.length < keep) return "";
		const count = manual.length - keep + 1;
		if (count > 1) return i18n.backups_rotate_note_many({ keep, count });
		const date = formatDate(manual.at(-1)?.created_at);
		return keep === 1 ? i18n.backups_rotate_note_one({ date }) : i18n.backups_rotate_note({ keep, date });
	});

	// A run this page saw in progress says how it ended; one that was over
	// before the page opened does not. Plain `let`: the effect depends on the
	// run alone.
	let watched = "";
	$effect(() => {
		if (!run) return;
		if (run.state === "running") {
			watched = run.started_at;
		} else if (watched === run.started_at) {
			watched = "";
			if (run.state === "succeeded") announce(run);
		}
	});

	function announce(r: BackupRun) {
		const removed = r.removed ?? [];
		const description =
			removed.length === 0
				? undefined
				: removed.length === 1
					? i18n.backups_done_removed({ date: formatDate(removed[0]?.created_at) })
					: i18n.backups_done_removed_many({ count: removed.length });
		toast.ok(i18n.backups_done(), { description });
	}

	const start = createMutation<BackupRun, Error, void>(() => ({
		mutationFn: () => api<BackupRun>("/backups", { method: "POST" }),
		// Seen as running at once: a small database is copied before the first
		// poll.
		onSuccess: (r) => qc.setQueryData<BackupList>(KEY, (prev) => prev && { ...prev, run: r }),
		onError: (err) => toast.err(errorText(err)),
		// Not awaited, and also after a refusal: another admin's run then shows.
		onSettled: () => void qc.invalidateQueries({ queryKey: KEY }),
	}));

	const remove = createMutation<unknown, Error, Backup>(() => ({
		mutationFn: (b) => api(`/backups/${encodeURIComponent(b.name)}`, { method: "DELETE" }),
		onSuccess: () => toast.ok(i18n.backups_deleted()),
		onError: (err) => toast.err(errorText(err)),
		onSettled: () => {
			deleting = null;
			void qc.invalidateQueries({ queryKey: KEY });
		},
	}));

	// The browser downloads the file itself, on the session cookie. It reports a
	// 404 as a failed download with no reason, so the list is read again first.
	async function download(b: Backup) {
		menu = null;
		const fresh = await list.refetch();
		if (fresh.data && !fresh.data.items.some((x) => x.name === b.name)) {
			toast.err(i18n.backups_gone());
			return;
		}
		if (fresh.isError) {
			toast.err(errorText(fresh.error));
			return;
		}
		const a = document.createElement("a");
		a.href = `/api/v1/backups/${encodeURIComponent(b.name)}`;
		a.download = b.name;
		document.body.append(a);
		a.click();
		a.remove();
		toast.info(i18n.backups_download_started(), { description: i18n.backups_download_care(), duration: 8000 });
	}

	function restore(b: Backup | null) {
		menu = null;
		copied = false;
		restoring = b?.name ?? items[0]?.name ?? "<file>";
	}

	function confirmDelete(b: Backup) {
		menu = null;
		deleting = b;
	}

	let command = $derived(`streamline --config config.yaml restore ${restoring ?? ""}`);
	let copyTimer: ReturnType<typeof setTimeout> | undefined;
	onMount(() => () => clearTimeout(copyTimer));
	async function copy() {
		try {
			await navigator.clipboard.writeText(command);
			copied = true;
			toast.ok(i18n.common_copied());
			clearTimeout(copyTimer);
			copyTimer = setTimeout(() => (copied = false), 1500);
		} catch {
			toast.err(i18n.common_clipboard_unavailable());
		}
	}

	function kept(count: number) {
		if (count === 0) return i18n.backups_keep_all();
		return count === 1 ? i18n.backups_keep_last_one() : i18n.backups_keep_last({ count });
	}

	// Whole megabytes, the need rounded up and what is free rounded down: the
	// two are compared, and must never read as equal or the wrong way round.
	const MB = 1024 * 1024;
	const mb = (n: number) => `${n.toLocaleString(getLocale())} MB`;
	let failure = $derived.by(() => {
		if (run?.error !== "no_space") return i18n.backups_failed_other();
		if (run.needed_bytes === undefined) return i18n.backups_failed_full();
		return i18n.backups_failed_space({
			needed: mb(Math.ceil(run.needed_bytes / MB)),
			free: mb(Math.floor((run.free_bytes ?? 0) / MB)),
		});
	});

	const item = "flex w-full items-center gap-3.5 rounded-xl px-2 py-3 text-left transition active:bg-bg-hover";
</script>

<div class="mx-auto max-w-4xl">
	<header class="flex flex-wrap items-start justify-between gap-3">
		<p class="max-w-xl text-sm text-fg-muted">{i18n.backups_intro()}</p>
		<Button type="button" class="max-sm:w-full" disabled={running || start.isPending || !list.data} onclick={() => start.mutate()}>
			<DatabaseBackup size={16} aria-hidden="true" />
			{i18n.backups_now()}
		</Button>
	</header>

	{#if rotateNote && !running}
		<p class="mt-3 flex items-start gap-1.5 text-xs text-fg-muted">
			<Info size={12} class="mt-0.5 shrink-0" aria-hidden="true" />
			{rotateNote}
		</p>
	{/if}

	{#if run?.state === "running"}
		<div class="mt-4 rounded-lg border border-border bg-bg-card p-4" aria-live="polite">
			<div class="flex items-center justify-between gap-2">
				<p class="flex items-center gap-1.5 text-sm font-medium text-fg">
					<Loader size={13} class="animate-spin text-fg-muted" aria-hidden="true" />
					{i18n.backups_running()}
				</p>
				{#if run.total_bytes > 0}
					<span class="font-mono text-xs text-fg-muted">{formatBytes(run.written_bytes, "0 MB")} / {formatBytes(run.total_bytes)}</span>
				{/if}
			</div>
			<div class="mt-2 h-1.5 overflow-hidden rounded-full bg-surface" role="progressbar" aria-valuenow={pct} aria-valuemin={0} aria-valuemax={100} aria-label={i18n.backups_running()}>
				<div class="h-full rounded-full bg-accent transition-[width] duration-300" style:width="{pct}%"></div>
			</div>
			<p class="mt-2 text-xs text-fg-muted">{i18n.backups_running_help()}</p>
		</div>
	{:else if run?.state === "failed"}
		<div class="mt-4 flex gap-2.5 rounded-lg border border-status-failed/35 bg-status-failed/[0.07] p-4" role="alert">
			<TriangleAlert size={15} class="mt-0.5 shrink-0 text-status-failed" aria-hidden="true" />
			<div class="min-w-0">
				<p class="text-sm font-medium text-status-failed">{i18n.backups_failed_title()}</p>
				<p class="mt-1 text-xs leading-relaxed text-fg-muted">
					{failure}
				</p>
			</div>
		</div>
	{/if}

	{#if list.isPending}
		<div class="mt-6 space-y-3"><SkeletonList variant="row" count={4} /></div>
	{:else if list.isError}
		<p class="mt-6 text-sm text-status-failed">{i18n.err_load_failed_detail({ reason: errorText(list.error) })}</p>
	{:else if items.length === 0}
		<div class="mt-6 rounded-lg border border-dashed border-border bg-bg-deep/40 p-8 text-center">
			<DatabaseBackup size={24} class="mx-auto text-fg-faint" aria-hidden="true" />
			<p class="mt-3 text-sm text-fg">{i18n.backups_none()}</p>
			<p class="mx-auto mt-1 max-w-md text-xs leading-relaxed text-fg-muted">{i18n.backups_none_help()}</p>
		</div>
	{:else if desktop()}
		<div class="mt-6 overflow-hidden rounded-lg border border-border bg-bg-elevated">
			<table class="w-full text-sm">
				<thead class="bg-surface text-left text-xs uppercase tracking-wider text-fg-muted">
					<tr>
						<th class="px-4 py-2.5 font-semibold">{i18n.backups_col_date()}</th>
						<th class="px-4 py-2.5 font-semibold">{i18n.backups_col_kind()}</th>
						<th class="px-4 py-2.5 text-right font-semibold">{i18n.backups_col_size()}</th>
						<th class="px-4 py-2.5 text-right font-semibold">{i18n.common_actions()}</th>
					</tr>
				</thead>
				<tbody class="divide-y divide-border border-t border-border">
					{#each items as b (b.name)}
						<tr>
							<td class="px-4 py-2.5">
								<div class="text-fg">{formatDateTime(b.created_at)}</div>
								<div class="mt-0.5 text-[11.5px] text-fg-muted">{formatRelative(b.created_at)}</div>
							</td>
							<td class="px-4 py-2.5">
								<div class="text-fg">{KIND[b.kind].label}</div>
								<div class="mt-0.5 text-[11.5px] text-fg-muted">{KIND[b.kind].help}</div>
							</td>
							<td class="whitespace-nowrap px-4 py-2.5 text-right font-mono text-[12.5px] text-fg">{formatBytes(b.size_bytes)}</td>
							<td class="px-4 py-2.5">
								<div class="flex items-center justify-end gap-1.5">
									<Button variant="secondary" size="sm" type="button" onclick={() => download(b)}>
										<Download size={14} aria-hidden="true" />{i18n.backups_download()}
									</Button>
									<KebabMenu
										variant="row"
										items={[
											{ key: "restore", label: i18n.backups_restore_how(), icon: RotateCcw, onSelect: () => restore(b) },
											{ key: "delete", label: i18n.common_delete(), icon: Trash2, danger: true, dividerBefore: true, onSelect: () => confirmDelete(b) },
										]}
									/>
								</div>
							</td>
						</tr>
					{/each}
				</tbody>
			</table>
		</div>
	{:else}
		<ul class="-mx-4 mt-5 divide-y divide-border border-y border-border bg-bg-elevated sm:mx-0 sm:overflow-hidden sm:rounded-lg sm:border">
			{#each items as b (b.name)}
				<li class="flex min-h-[64px] items-center gap-3 px-4 py-2.5">
					<div class="min-w-0 flex-1">
						<div class="truncate text-[14px] text-fg">{formatDateTime(b.created_at)}</div>
						<div class="mt-0.5 truncate text-xs text-fg-muted">{KIND[b.kind].label}</div>
					</div>
					<span class="shrink-0 font-mono text-xs text-fg-muted">{formatBytes(b.size_bytes)}</span>
					<Button variant="ghost" size="icon" class="shrink-0" type="button" onclick={() => (menu = b)} aria-label={i18n.backups_actions_for({ date: formatDateTime(b.created_at) })}>
						<Ellipsis size={18} aria-hidden="true" />
					</Button>
				</li>
			{/each}
		</ul>
	{/if}

	{#if (exts.data?.items.length ?? 0) > 0 && list.data}
		<p class="mt-3 flex items-start gap-1.5 text-xs leading-relaxed text-fg-muted">
			<Puzzle size={12} class="mt-0.5 shrink-0" aria-hidden="true" />
			{i18n.backups_ext_note()}
		</p>
	{/if}

	{#if list.data}
		<section class="mt-6 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border bg-bg-elevated px-5 py-4">
			<div class="min-w-0 flex-1 basis-64">
				<h2 class="text-sm font-semibold text-fg">{i18n.backups_restore_title()}</h2>
				<p class="mt-1 text-xs leading-relaxed text-fg-muted">{i18n.backups_restore_card()}</p>
			</div>
			<Button variant="secondary" type="button" class="max-sm:w-full" onclick={() => restore(null)}>{i18n.backups_restore_steps()}</Button>
		</section>

		<section class="mt-4 overflow-hidden rounded-lg border border-border bg-bg-elevated">
			<header class="border-b border-border px-5 py-4">
				<h2 class="text-sm font-semibold text-fg">{i18n.backups_keep_title()}</h2>
				<p class="mt-1 text-xs leading-relaxed text-fg-muted">{i18n.backups_keep_help()}</p>
			</header>
			<dl class="divide-y divide-border text-sm">
				{@render kv(KIND.scheduled.label, kept(list.data.retention.scheduled))}
				{@render kv(KIND["pre-migration"].label, list.data.pre_migration ? kept(list.data.retention.pre_migration) : i18n.backups_keep_off())}
				{@render kv(KIND.manual.label, kept(list.data.retention.manual))}
				{@render kv(KIND["pre-restore"].label, i18n.backups_keep_all())}
			</dl>
		</section>
	{/if}
</div>

{#snippet kv(k: string, v: string)}
	<div class="grid grid-cols-[9.5rem_1fr] items-center gap-4 px-5 py-3">
		<dt class="text-xs font-medium text-fg-muted">{k}</dt>
		<dd class="text-sm text-fg">{v}</dd>
	</div>
{/snippet}

{#snippet steps()}
	<ol class="list-decimal space-y-3 pl-5 text-sm text-fg marker:text-fg-subtle">
		<li>{i18n.backups_restore_s1()}</li>
		<li>
			{i18n.backups_restore_s2()}
			<div class="mt-2 flex items-start gap-2 rounded-md border border-border bg-bg-deep p-3">
				<code class="min-w-0 flex-1 break-all font-mono text-xs leading-relaxed text-fg">{command}</code>
				<button type="button" onclick={copy} class="touch-hit shrink-0 text-fg-muted hover:text-fg" aria-label={i18n.common_copy_clipboard()}>
					{#if copied}<Check size={14} class="text-status-available" aria-hidden="true" />{:else}<Copy size={14} aria-hidden="true" />{/if}
				</button>
			</div>
		</li>
		<li>{i18n.backups_restore_s3()}</li>
	</ol>
	<p class="mt-4 text-xs leading-relaxed text-fg-muted">{i18n.backups_restore_safe()}</p>
	<a href={GUIDE} target="_blank" rel="noopener noreferrer" class="touch-hit mt-3 inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:underline">
		{i18n.backups_restore_guide()}<ExternalLink size={12} aria-hidden="true" />
	</a>
{/snippet}

{#if desktop()}
	<Modal open={restoring !== null} title={i18n.backups_restore_title()} size="lg" onClose={() => (restoring = null)}>{@render steps()}</Modal>
{:else if restoring !== null}
	<BottomSheet label={i18n.backups_restore_title()} title={i18n.backups_restore_title()} onClose={() => (restoring = null)} bodyClass="pt-1 pb-6">{@render steps()}</BottomSheet>
{/if}

{#if menu}
	{const b = $derived(menu)}
	<BottomSheet label={i18n.backups_actions_for({ date: formatDateTime(b.created_at) })} onClose={() => (menu = null)} bodyClass="pt-1 pb-[max(env(safe-area-inset-bottom),18px)]">
		{#snippet header()}
			<div class="min-w-0">
				<h2 class="truncate text-[16px] font-semibold text-fg">{formatDateTime(b.created_at)}</h2>
				<p class="mt-0.5 text-xs text-fg-muted">{KIND[b.kind].label} · {KIND[b.kind].help}</p>
			</div>
		{/snippet}
		<dl class="mb-2 grid grid-cols-[auto_1fr] gap-x-5 gap-y-1.5 rounded-lg border border-border bg-bg-card px-3.5 py-3 text-xs">
			<dt class="text-fg-muted">{i18n.backups_col_size()}</dt><dd class="font-mono text-fg">{formatBytes(b.size_bytes)}</dd>
			<dt class="text-fg-muted">{i18n.backups_db_version()}</dt><dd class="font-mono text-fg">{b.schema_version}</dd>
			<dt class="text-fg-muted">{i18n.backups_file()}</dt><dd class="break-all font-mono text-fg">{b.name}</dd>
		</dl>
		<button type="button" class={item} onclick={() => download(b)}><Download size={18} class="shrink-0 text-accent-text" aria-hidden="true" /><span class="text-[15px] font-medium text-fg">{i18n.backups_download()}</span></button>
		<button type="button" class={item} onclick={() => restore(b)}><RotateCcw size={18} class="shrink-0 text-fg-muted" aria-hidden="true" /><span class="text-[15px] font-medium text-fg">{i18n.backups_restore_how()}</span></button>
		<button type="button" class={item} onclick={() => confirmDelete(b)}><Trash2 size={18} class="shrink-0 text-status-failed" aria-hidden="true" /><span class="text-[15px] font-medium text-status-failed">{i18n.common_delete()}</span></button>
	</BottomSheet>
{/if}

<Dialog
	open={deleting !== null}
	title={i18n.backups_delete_title()}
	onClose={() => (deleting = null)}
	actions={[
		{ label: i18n.common_cancel(), variant: "ghost" },
		{
			label: i18n.common_delete(),
			variant: "danger",
			dismiss: false,
			pending: remove.isPending,
			onClick: () => deleting && remove.mutate(deleting),
		},
	]}
>
	{#if deleting}
		<p class="text-sm leading-relaxed text-fg-muted">
			{i18n.backups_delete_body({ kind: KIND[deleting.kind].label, date: formatDateTime(deleting.created_at), size: formatBytes(deleting.size_bytes) })}
		</p>
		{#if deleting.kind === "pre-migration" || deleting.kind === "pre-restore"}
			<p class="mt-2 text-sm leading-relaxed text-fg">
				{deleting.kind === "pre-migration" ? i18n.backups_delete_pre_migration() : i18n.backups_delete_pre_restore()}
			</p>
		{/if}
	{/if}
</Dialog>
