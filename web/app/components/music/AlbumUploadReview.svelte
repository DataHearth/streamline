<script lang="ts">
	import { Check, CircleAlert } from "@lucide/svelte";
	import Select from "@components/forms/Select.svelte";
	import { formatBytes } from "@lib/format";
	import type { ReleaseTrack } from "@lib/music-books";
	import { trackNumber, type AlbumReview, type Doubt } from "@lib/upload-review";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// An album upload before it is sent: what needs an answer first, the rest
	// folded behind its count.
	let {
		review,
		tracks,
		disabled = false,
		onPick,
	}: {
		review: AlbumReview;
		tracks: ReleaseTrack[];
		disabled?: boolean;
		// The track chosen for a file, 0 to leave the file out.
		onPick: (path: string, track: number) => void;
	} = $props();

	let open = $state(false);
	const asked = $derived(review.files.length + review.tagged.reduce((n, t) => n + t.count, 0));
	const count = $derived(review.recognised.length);
	const baseName = (path: string) => path.split("/").pop() || path;

	function explain(d: Doubt): string {
		switch (d.kind) {
			case "album":
				return i18n.upload_doubt_album({ album: d.album });
			case "near":
				return d.onlyEmpty ? i18n.upload_doubt_near_only() : i18n.upload_doubt_near();
			case "none":
				return i18n.upload_doubt_none();
			case "crowded":
				return i18n.upload_doubt_crowded({ track: trackNumber(d.track, tracks), file: d.by });
			case "title":
				return i18n.upload_doubt_title({ title: d.title, track: d.track });
		}
	}
</script>

{#if asked > 0}
	<section class="flex flex-col gap-3">
		<h3 class="flex items-center gap-2 text-base font-semibold text-status-wanted">
			<CircleAlert size={18} class="shrink-0" aria-hidden="true" />
			{(asked === 1 ? i18n.upload_confirm_one : i18n.upload_confirm_other)({ count: asked })}
		</h3>
		{#each review.tagged as t (t.album)}
			<div class="rounded-lg border border-border bg-bg-base p-4 text-[13px]">
				<p class="text-fg">{i18n.upload_tagged_group({ count: t.count, album: t.album })}</p>
				<p class="mt-1 text-fg-subtle">{i18n.upload_tagged_group_hint()}</p>
			</div>
		{/each}
		{#each review.files as f (f.path)}
			<div class="flex flex-col gap-2.5 rounded-lg border border-border bg-bg-base p-4" data-upload-doubt>
				<div class="flex items-baseline gap-3">
					<span class="min-w-0 flex-1 font-mono text-[13px] text-fg [overflow-wrap:anywhere]" title={f.path}>{baseName(f.path)}</span>
					<span class="shrink-0 font-mono text-xs tabular text-fg-subtle">{formatBytes(f.size)}</span>
				</div>
				{#if f.options.length > 0}
					<div class="flex flex-col gap-1.5">
						<span class="text-[13px] text-fg-muted">{i18n.upload_place_on()}</span>
						<Select
							ariaLabel={i18n.upload_place_file({ file: baseName(f.path) })}
							value={f.track ? String(f.track.id) : ""}
							options={[
								...f.options.map((t) => ({ value: String(t.id), label: `${trackNumber(t, tracks)} · ${t.title}` })),
								{ value: "", label: i18n.upload_leave_out() },
							]}
							onChange={(v) => onPick(f.path, Number(v))}
							searchable={f.options.length > 10}
							maxHeight={280}
							{disabled}
						/>
					</div>
				{:else}
					<p class="text-[13px] text-fg-muted">{i18n.upload_left_out()}</p>
				{/if}
				{#each f.doubts as d, i (i)}
					<p class="text-[13px] text-fg-subtle [overflow-wrap:anywhere]">{explain(d)}</p>
				{/each}
			</div>
		{/each}
	</section>
{/if}

{#if count > 0 || review.kept > 0}
	<div>
		{#if count > 0}
			<button
				type="button"
				aria-expanded={open}
				onclick={() => (open = !open)}
				class="flex min-h-11 w-full items-center gap-2 rounded-md text-left text-sm font-medium text-fg focus-visible:outline-2 focus-visible:outline-accent"
			>
				<Check size={18} class="shrink-0 text-status-available" aria-hidden="true" />
				<span class="flex-1">{(count === 1 ? i18n.upload_recognised_one : i18n.upload_recognised_other)({ count })}</span>
				<span class="font-normal text-fg-subtle">{open ? i18n.common_hide() : i18n.common_show()}</span>
			</button>
			{#if open}
				<ul class="pt-1">
					{#each review.recognised as r (r.path)}
						<li class="flex min-h-9 items-center gap-3 text-sm" title={r.path}>
							<Check size={16} class="shrink-0 text-status-available" aria-hidden="true" />
							<span class="shrink-0 font-mono text-xs tabular text-fg-subtle">{trackNumber(r.track, tracks)}</span>
							<span class="min-w-0 flex-1 truncate text-fg">{r.track.title}</span>
							<span class="shrink-0 font-mono text-xs tabular text-fg-subtle">{formatBytes(r.size)}</span>
						</li>
					{/each}
				</ul>
			{/if}
		{/if}
		{#if review.kept > 0}
			<p class="text-[13px] text-fg-subtle">
				{(review.kept === 1 ? i18n.upload_kept_one : i18n.upload_kept_other)({ count: review.kept })}
			</p>
		{/if}
	</div>
{/if}

{#if review.alwaysAsk}
	<p class="text-[13px] text-fg-subtle">{i18n.upload_always_ask()}</p>
{/if}
