<script lang="ts">
	import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
	import Button from "@components/shared/Button.svelte";
	import Skeleton from "@components/shared/Skeleton.svelte";
	import { api, errorText } from "@lib/api";
	import { NOUN_FILE } from "@lib/nouns";
	import { getLocale } from "@lib/paraglide/runtime.js";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import { toast } from "@lib/toast";
	import type { MusicAlbumEdition, MusicAlbumEditions } from "@lib/types";
	import HoldLayer from "./HoldLayer.svelte";

	// Which release the album's tracks come from. Listing them asks MusicBrainz,
	// so it waits for the dialog. The one with as many tracks as the download
	// holds files comes first and starts picked.
	let {
		open,
		albumId,
		files,
		onChanged,
		onClose,
	}: {
		open: boolean;
		albumId: number;
		files: number;
		onChanged: () => void;
		onClose: () => void;
	} = $props();

	const qc = useQueryClient();
	const editions = createQuery<MusicAlbumEditions>(() => ({
		queryKey: ["album-editions", albumId],
		queryFn: () => api<MusicAlbumEditions>(`/music/albums/${albumId}/editions`),
		enabled: open,
		retry: false,
		refetchOnWindowFocus: false,
	}));

	const current = $derived(editions.data?.current ?? "");
	const rank = (e: MusicAlbumEdition) => (e.tracks === files ? 0 : 2) + (e.mbid === current ? 0 : 1);
	const list = $derived((editions.data?.editions ?? []).toSorted((a, b) => rank(a) - rank(b)));
	const automatic = $derived(!!editions.data?.chosen);

	// What a person picked, until then the best match.
	let chosen = $state<string | null>(null);
	$effect(() => {
		if (open) chosen = null;
	});
	const picked = $derived(chosen ?? list[0]?.mbid ?? "");
	const unchanged = $derived(chosen !== "" && picked === current);

	const choose = createMutation<unknown, Error, string>(() => ({
		mutationFn: (release_mbid) =>
			api(`/music/albums/${albumId}/editions`, { method: "PUT", body: { release_mbid } }),
		onSuccess: () => {
			qc.invalidateQueries({ queryKey: ["music"] });
			qc.invalidateQueries({ queryKey: ["album-editions", albumId] });
			qc.invalidateQueries({ queryKey: ["artist-track-credits"] });
			toast.ok(i18n.music_edition_changed());
			onChanged();
		},
		onError: (e) => toast.err(errorText(e)),
	}));

	const regions = new Intl.DisplayNames([getLocale()], { type: "region", fallback: "code" });
	const country = (code: string) => {
		if (code === "XW") return i18n.music_editions_worldwide();
		if (code === "XE") return i18n.music_editions_europe();
		return /^[A-Z]{2}$/.test(code) ? regions.of(code) : code;
	};
	const formats = (e: MusicAlbumEdition) => {
		const [only, ...more] = e.formats;
		return only && more.length === 0 && e.discs > 1 ? `${e.discs} ${only}` : e.formats.join(" + ");
	};
	const facts = (e: MusicAlbumEdition) =>
		[e.date.slice(0, 4), country(e.country), formats(e), e.disambiguation].filter(Boolean).join(" · ");
	const tracks = (n: number) =>
		n === 1 ? i18n.music_edition_tracks_one() : i18n.music_edition_tracks_other({ count: n });
	const badge = (e: MusicAlbumEdition) =>
		e.mbid === current ? i18n.hold_edition_current() : e.tracks === files ? i18n.hold_edition_same() : "";
</script>

{#snippet option(value: string, title: string, hint: string, count: string, tag: string)}
	<label
		class="flex min-h-[60px] cursor-pointer items-center gap-3 rounded-md border border-border px-3.5 py-2 transition hover:border-border-strong has-[:checked]:border-accent has-[:checked]:bg-accent-soft has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-accent"
	>
		<input
			type="radio"
			name="hold-edition"
			{value}
			checked={picked === value}
			onchange={() => (chosen = value)}
			class="sr-only"
		/>
		<span class="min-w-0 flex-1">
			<span class="block truncate text-sm font-medium text-fg" {title}>{title}</span>
			<span class="block text-[13px] text-fg-subtle">{hint}</span>
		</span>
		<span class="whitespace-nowrap text-right text-[13px] text-fg">
			<span class="block">{count}</span>
			<span class={["block text-xs", tag === i18n.hold_edition_same() ? "text-accent-text" : "text-fg-subtle"]}>{tag}</span>
		</span>
	</label>
{/snippet}

<HoldLayer {open} title={i18n.music_edition_change()} {onClose}>
	<p class="mb-4 text-[13px] text-fg-subtle">{i18n.hold_edition_sub({ files: NOUN_FILE.count(files) })}</p>
	{#if editions.data}
		<fieldset class="flex flex-col gap-1.5">
			<legend class="sr-only">{i18n.music_edition_label()}</legend>
			{#each list as e (e.mbid)}
				{@render option(e.mbid, e.title, facts(e), tracks(e.tracks), badge(e))}
			{/each}
			{#if automatic}
				{@render option("", i18n.hold_edition_auto(), i18n.hold_edition_auto_hint(), "", "")}
			{/if}
		</fieldset>
	{:else if editions.isError}
		<p class="text-sm text-status-wanted">{errorText(editions.error)}</p>
	{:else}
		<div class="flex flex-col gap-1.5">
			{#each [0, 1, 2] as i (i)}<Skeleton h={60} round="md" />{/each}
		</div>
	{/if}
	{#snippet footer(stacked: boolean)}
		{#if !stacked}
			<Button variant="ghost" onclick={onClose}>{i18n.common_cancel()}</Button>
		{/if}
		{#if editions.isError}
			<Button variant="secondary" onclick={() => editions.refetch()}>{i18n.common_retry()}</Button>
		{:else}
			<Button
				disabled={!editions.data || unchanged || choose.isPending}
				onclick={() => choose.mutate(picked)}
			>
				{i18n.hold_edition_use()}
			</Button>
		{/if}
		{#if stacked}
			<Button variant="ghost" onclick={onClose}>{i18n.common_cancel()}</Button>
		{/if}
	{/snippet}
</HoldLayer>
