<script lang="ts">
	import { saveWarningText, type SaveWarningPart } from "@lib/save-warning";
	import type { DownloadClientSaveWarning } from "@lib/types";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// The reason, the three paths and the fix. "panel" sits under the title in
	// the amber box of a form, "sheet" fills the phone's bottom sheet.
	type Props = {
		warning: DownloadClientSaveWarning;
		layout: "panel" | "sheet";
	};
	let { warning, layout }: Props = $props();

	let sheet = $derived(layout === "sheet");
	let text = $derived(saveWarningText(warning));
	let rows = $derived([
		{ label: i18n.save_warning_client_path(), path: warning.client_path },
		{
			label: i18n.save_warning_mapped_path(),
			path: warning.mapped_path,
			note:
				warning.mapped_path === warning.client_path
					? i18n.save_warning_no_mapping()
					: undefined,
		},
		{ label: i18n.hold_location_expected(), path: warning.download_path },
	]);
</script>

{#snippet sentence(parts: SaveWarningPart[])}
	<p
		class={sheet
			? "text-sm leading-[21px] text-fg-muted"
			: "text-[12.5px] leading-[19px] text-fg-muted"}
	>
		{#each parts as p}{#if p.slot?.mono}<code
					class="font-mono text-[0.95em] text-fg [overflow-wrap:anywhere]"
					>{p.slot.text}</code
				>{:else if p.slot}<strong class="font-semibold text-fg"
					>{p.slot.text}</strong
				>{:else}{p.text}{/if}{/each}
	</p>
{/snippet}

{@render sentence(text.reason)}
<dl
	class={sheet
		? "my-4 space-y-3 rounded-xl border border-border bg-bg-card p-3.5"
		: "my-2.5 space-y-1 border-y border-status-wanted/20 py-2.5"}
>
	{#each rows as r (r.label)}
		<div
			class={sheet
				? "space-y-0.5"
				: "grid items-baseline gap-x-3 sm:grid-cols-[13.5rem_minmax(0,1fr)]"}
		>
			<dt class="text-xs leading-[18px] text-fg-muted">{r.label}</dt>
			<dd
				class={sheet ? "text-[13.5px] leading-5" : "text-[12.5px] leading-[18px]"}
			>
				<code class="font-mono text-[0.95em] text-fg [overflow-wrap:anywhere]"
					>{r.path}</code
				>
				{#if r.note}
					<span class="text-xs text-fg-muted">{r.note}</span>
				{/if}
			</dd>
		</div>
	{/each}
</dl>
{@render sentence(text.fix)}
