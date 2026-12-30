<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import type { HoldReview } from "@lib/hold-review.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// The files no track took: those another file beat to one, then the rest,
	// each a button that picks it up for the reviewer to place.
	let { review }: { review: HoldReview } = $props();
</script>

{#each review.groups as g (g.key)}
	<section class="mb-6">
		<h2 class="text-base font-semibold text-fg">{g.title}</h2>
		<p class="mb-3 mt-1 text-[13px] text-fg-subtle" aria-live="polite">{g.hint}</p>
		<ul class="flex flex-col gap-1.5">
			{#each g.files as f (f.piece.id)}
				<li data-hold-aside={f.piece.name}>
					{#if f.twinOf}
						{const slot = $derived(f.twinOf)}
						<div class="rounded-md border border-border px-3.5 py-3">
							<p class="truncate font-mono text-[13px] text-fg" title={f.piece.id}>{f.piece.name}</p>
							<p class="truncate text-xs text-status-wanted" title={f.note}>{f.note}</p>
							<div class="mt-2 flex items-center justify-between gap-3">
								<span class="font-mono text-xs text-fg-subtle">
									{[f.piece.quality, f.piece.size].filter(Boolean).join(" · ")}
								</span>
								<Button
									variant="secondary"
									class="h-9 px-3 text-[13px]"
									aria-label={i18n.hold_take_file({ file: f.piece.name, title: slot.title })}
									onclick={() => review.place(f.piece.id, slot.id)}
								>
									{i18n.hold_take()}
								</Button>
							</div>
						</div>
					{:else}
						{const on = $derived(review.picked === f.piece.id)}
						<button
							type="button"
							aria-pressed={on}
							onclick={() => (review.picked = on ? null : f.piece.id)}
							class={[
								"flex min-h-12 w-full items-center gap-3 rounded-md border px-3.5 py-1.5 text-left transition",
								on ? "border-accent bg-accent-soft" : "border-border hover:border-border-strong hover:bg-surface",
							]}
						>
							<span class="min-w-0 flex-1">
								<span class="block truncate font-mono text-[13px] text-fg" title={f.piece.id}>{f.piece.name}</span>
								{#if f.note}
									<span class="block truncate text-xs text-fg-subtle" title={f.note}>{f.note}</span>
								{/if}
							</span>
							<span class="whitespace-nowrap font-mono text-xs text-fg-subtle">{f.piece.size}</span>
						</button>
					{/if}
				</li>
			{/each}
		</ul>
	</section>
{:else}
	<h2 class="text-base font-semibold text-fg">{i18n.hold_none_aside()}</h2>
	<p class="mt-1 text-[13px] text-fg-subtle">
		{review.folders ? i18n.hold_none_aside_folders() : i18n.hold_none_aside_files()}
	</p>
{/each}
