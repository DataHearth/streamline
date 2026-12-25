<script lang="ts" module>
	export type DownloadConfirm = "cancel" | "retry" | "remove" | "block" | "replace";
</script>

<script lang="ts">
	import { untrack } from "svelte";
	import { parts } from "@lib/message-parts";
	import Checkbox from "@components/forms/Checkbox.svelte";
	import Dialog from "@components/modals/Dialog.svelte";
	import type { HistoryEntry, QueueEntry } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// The questions a download record asks before a verb that cannot be taken
	// back, shared by the expanded row, the detail sheet's buttons and the
	// touch row's swipes so all ask in the same words.
	const cancelBody = parts(i18n.activity_cancel_body, ["title", "status"]);
	const retryBody = parts(i18n.activity_retry_body, ["title"]);
	const deleteEntryBody = parts(i18n.activity_delete_entry_body, ["title"]);
	const blockBody = parts(i18n.block_release_body, ["title"]);
	const replaceBody = parts(i18n.replace_body, ["title"]);

	let {
		kind,
		item,
		onClose,
		onConfirm,
	}: {
		// null keeps the dialog closed.
		kind: DownloadConfirm | null;
		item: QueueEntry | HistoryEntry | null;
		onClose: () => void;
		// blocklist is read on a cancel only: keep the release blocked.
		onConfirm: (kind: DownloadConfirm, id: number, blocklist: boolean) => void;
	} = $props();

	// Set afresh as each question opens, and never while it is on screen: the
	// queue refetches every 2 s, and a new object must not undo a tick. A
	// stalled download is ticked, or the next search picks it straight back.
	let blocklist = $state(false);
	$effect(() => {
		if (kind === "cancel") untrack(() => (blocklist = item?.status === "stalled"));
	});
	let blocked = $derived(!!(item as HistoryEntry | null)?.blocked_at);

	function confirm(k: DownloadConfirm) {
		if (item) onConfirm(k, item.id, blocklist);
	}
</script>

<Dialog
	open={kind === "cancel" && item !== null}
	title={i18n.activity_cancel_confirm()}
	inlineActions
	{onClose}
	actions={[
		{ label: i18n.common_keep(), variant: "ghost", autofocus: true },
		{
			label: i18n.action_cancel_download(),
			variant: "danger",
			onClick: () => confirm("cancel"),
		},
	]}
>
	<p class="text-sm text-fg-muted">
		{#each cancelBody as p}{#if p.slot === "title"}<span class="font-medium text-fg">{item?.title}</span>{:else if p.slot === "status"}<em>{i18n.lc_wanted()}</em>{:else}{p.text}{/if}{/each}
	</p>
	<!-- An upload has no release to block. -->
	{#if !item?.uploaded}
		<Checkbox
			checked={blocklist}
			onChange={(v) => (blocklist = v)}
			class="mt-4 rounded-md border border-border bg-bg-card p-3"
		>
			<span class="text-sm text-fg-muted">{i18n.torrent_blocklist_release()}</span>
		</Checkbox>
	{/if}
</Dialog>

<Dialog
	open={kind === "retry" && item !== null}
	title={i18n.activity_retry_import_confirm()}
	inlineActions
	{onClose}
	actions={[
		{ label: i18n.common_cancel(), variant: "ghost", autofocus: true },
		{
			label: i18n.activity_retry_import(),
			variant: "primary",
			onClick: () => confirm("retry"),
		},
	]}
>
	<p class="text-sm text-fg-muted">
		{#each retryBody as p}{#if p.slot === "title"}<span class="font-medium text-fg">{item?.title}</span>{:else}{p.text}{/if}{/each}
	</p>
</Dialog>

<Dialog
	open={kind === "remove" && item !== null}
	title={i18n.activity_remove_record_confirm()}
	inlineActions
	{onClose}
	actions={[
		{ label: i18n.common_cancel(), variant: "ghost", autofocus: true },
		{
			label: i18n.common_remove(),
			variant: "danger",
			onClick: () => confirm("remove"),
		},
	]}
>
	<p class="text-sm text-fg-muted">
		{#each deleteEntryBody as p}{#if p.slot === "title"}<span class="font-medium text-fg">{item?.title}</span>{:else}{p.text}{/if}{/each}
	</p>
	{#if blocked}
		<p class="mt-2 text-sm text-fg-muted">{i18n.activity_delete_entry_blocked()}</p>
	{/if}
</Dialog>

<Dialog
	open={kind === "block" && item !== null}
	title={i18n.block_release_confirm()}
	inlineActions
	{onClose}
	actions={[
		{ label: i18n.common_cancel(), variant: "ghost", autofocus: true },
		{
			label: i18n.action_block_release(),
			variant: "danger",
			onClick: () => confirm("block"),
		},
	]}
>
	<p class="text-sm leading-relaxed text-fg-muted">
		{#each blockBody as p}{#if p.slot === "title"}<span class="break-words font-medium text-fg">{item?.title}</span>{:else}{p.text}{/if}{/each}
	</p>
</Dialog>

<Dialog
	open={kind === "replace" && item !== null}
	title={i18n.replace_confirm()}
	inlineActions
	{onClose}
	actions={[
		{ label: i18n.common_cancel(), variant: "ghost", autofocus: true },
		{
			label: i18n.action_replace(),
			variant: "primary",
			onClick: () => confirm("replace"),
		},
	]}
>
	<p class="text-sm leading-relaxed text-fg-muted">
		{#each replaceBody as p}{#if p.slot === "title"}<span class="break-words font-medium text-fg">{item?.title}</span>{:else}{p.text}{/if}{/each}
	</p>
</Dialog>
