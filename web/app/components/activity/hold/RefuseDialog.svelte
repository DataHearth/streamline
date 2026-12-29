<script lang="ts">
	import { Trash2 } from "@lucide/svelte";
	import Button from "@components/shared/Button.svelte";
	import { entryHeading } from "@lib/activity-touch";
	import { formatBytes } from "@lib/format";
	import type { QueueEntry } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import HoldLayer from "./HoldLayer.svelte";

	// Refusing deletes the files either way; what is asked is whether another
	// release is looked for. A replacement is the default on every open: after a
	// bad download it is almost always what is wanted, and the less final of the
	// two.
	let {
		open,
		item,
		files,
		busy,
		onRefuse,
		onClose,
	}: {
		open: boolean;
		item: QueueEntry;
		// How many files the download holds, when they were read.
		files?: number;
		busy: boolean;
		onRefuse: (action: "regrab" | "delete") => void;
		onClose: () => void;
	} = $props();

	let search = $state(true);
	$effect(() => {
		if (open) search = true;
	});

	const size = $derived(formatBytes(item.size));
	const what = $derived.by(() => {
		if (item.uploaded) return i18n.hold_refuse_uploaded({ size });
		if (files === undefined) return i18n.hold_refuse_client({ size });
		return files === 1 ? i18n.hold_refuse_client_one({ size }) : i18n.hold_refuse_client_other({ count: files, size });
	});
	const album = $derived(!!item.album && !item.artist);
	const choices = $derived([
		{
			value: true,
			label: i18n.hold_refuse_search(),
			hint: album ? i18n.hold_refuse_search_album() : i18n.hold_refuse_search_hint(),
		},
		{
			value: false,
			label: i18n.hold_refuse_stop(),
			hint: album ? i18n.hold_refuse_stop_album() : i18n.hold_refuse_stop_hint(),
		},
	]);
</script>

<HoldLayer {open} title={i18n.hold_refuse_title()} subtitle={entryHeading(item)} {onClose}>
	<p class="text-sm text-fg-muted">
		{what}
		{#if !item.uploaded}{i18n.hold_refuse_never()}{/if}
	</p>
	<fieldset class="mt-4 flex flex-col gap-2">
		<legend class="sr-only">{i18n.hold_refuse_after()}</legend>
		{#each choices as c (c.value)}
			<label
				class="flex cursor-pointer gap-3 rounded-md border border-border p-3.5 transition hover:border-border-strong has-[:checked]:border-accent has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-accent"
			>
				<input
					type="radio"
					name="hold-refuse"
					checked={search === c.value}
					onchange={() => (search = c.value)}
					class="peer sr-only"
				/>
				<span
					aria-hidden="true"
					class="mt-px grid size-[18px] shrink-0 place-items-center rounded-full border-2 border-border-strong peer-checked:border-accent [&>span]:opacity-0 peer-checked:[&>span]:opacity-100"
				>
					<span class="size-2 rounded-full bg-accent"></span>
				</span>
				<span class="min-w-0">
					<span class="block text-sm font-medium text-fg">{c.label}</span>
					<span class="block text-[13px] text-fg-subtle">{c.hint}</span>
				</span>
			</label>
		{/each}
	</fieldset>
	{#snippet footer(stacked: boolean)}
		{#if !stacked}
			<Button variant="ghost" onclick={onClose}>{i18n.common_cancel()}</Button>
		{/if}
		<Button
			variant="ghost"
			class="bg-status-failed/15 text-status-failed hover:bg-status-failed/25 hover:text-status-failed"
			disabled={busy}
			onclick={() => onRefuse(search ? "regrab" : "delete")}
		>
			<Trash2 size={16} aria-hidden="true" />
			{search ? i18n.hold_delete_and_search() : i18n.common_delete()}
		</Button>
		{#if stacked}
			<Button variant="ghost" onclick={onClose}>{i18n.common_cancel()}</Button>
		{/if}
	{/snippet}
</HoldLayer>
