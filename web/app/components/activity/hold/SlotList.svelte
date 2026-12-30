<script lang="ts">
	import { Check } from "@lucide/svelte";
	import type { HoldReview } from "@lib/hold-review.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import SlotRow from "./SlotRow.svelte";

	// Every track, by disc once there are several: a disc with nothing to look
	// at starts folded. A discography's second section is the artist's albums the
	// download was not for.
	let { review, compact }: { review: HoldReview; compact: boolean } = $props();

	let toggled = $state<Record<number, boolean>>({});
	const heads = $derived(review.folders ? (key: number) => key === 1 : () => review.multiDisc);
</script>

{#each review.sections as s (s.key)}
	{const head = $derived(heads(s.key))}
	{const open = $derived(!head || (toggled[s.key] ?? !(s.sure || (review.folders && s.filled === 0))))}
	{#if head}
		<h3>
			<button
				type="button"
				aria-expanded={open}
				onclick={() => (toggled[s.key] = !open)}
				class="flex min-h-12 w-full items-center gap-2.5 border-b border-border text-left text-sm font-semibold text-fg"
			>
				{#if s.sure}
					<Check size={18} class="shrink-0 text-status-available" aria-hidden="true" />
				{/if}
				<span class="flex-1">
					{review.folders ? i18n.hold_albums_others() : i18n.hold_disc({ number: s.key })}
					<span class="ml-1 font-normal text-fg-subtle">
						{i18n.hold_of({ count: s.filled, total: s.rows.length })}
					</span>
				</span>
				<span class="font-normal text-fg-subtle">{open ? i18n.common_hide() : i18n.common_show()}</span>
			</button>
		</h3>
	{/if}
	{#if open}
		<ul>
			{#each s.rows as row (row.slot.id)}
				<SlotRow {review} {row} {compact} />
			{/each}
		</ul>
	{/if}
{/each}
