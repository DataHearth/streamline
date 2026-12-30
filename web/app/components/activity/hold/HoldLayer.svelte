<script lang="ts">
	import type { Snippet } from "svelte";
	import BottomSheet from "@components/shared/BottomSheet.svelte";
	import Modal from "@components/modals/Modal.svelte";
	import { BELOW_MD, createMediaQuery } from "@lib/viewport.svelte";

	// A dialog from md, a bottom sheet under it. The footer is told which, since
	// a sheet stacks its buttons with the first one on top.
	let {
		open,
		title,
		subtitle,
		size = "lg",
		onClose,
		children,
		footer,
	}: {
		open: boolean;
		title: string;
		subtitle?: string;
		size?: "md" | "lg";
		onClose: () => void;
		children: Snippet;
		footer: Snippet<[boolean]>;
	} = $props();

	const belowMd = createMediaQuery(BELOW_MD);
</script>

{#if belowMd()}
	{#if open}
		<BottomSheet {onClose} label={title} hideFrom="md">
			{#snippet header()}
				<div class="min-w-0">
					<h2 class="text-base font-semibold tracking-tight text-fg">{title}</h2>
					{#if subtitle}<p class="truncate text-[13px] text-fg-subtle">{subtitle}</p>{/if}
				</div>
			{/snippet}
			<div class="pb-2 pt-1">{@render children()}</div>
			{#snippet footer()}
				<div class="flex w-full flex-col gap-2">{@render stack()}</div>
			{/snippet}
		</BottomSheet>
	{/if}
{:else}
	<Modal {open} {title} {subtitle} {size} {onClose}>
		{@render children()}
		{#snippet footer()}
			{@render row()}
		{/snippet}
	</Modal>
{/if}

{#snippet stack()}{@render footer(true)}{/snippet}
{#snippet row()}{@render footer(false)}{/snippet}
