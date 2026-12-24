<script lang="ts">
	import { TriangleAlert } from "@lucide/svelte";
	import BottomSheet from "@components/shared/BottomSheet.svelte";
	import SaveWarningBody from "./SaveWarningBody.svelte";
	import { saveWarningTitle } from "@lib/save-warning";
	import type { DownloadClientSaveWarning } from "@lib/types";

	type Props = { warning: DownloadClientSaveWarning; onClose: () => void };
	let { warning, onClose }: Props = $props();
	let title = $derived(saveWarningTitle(warning));
</script>

<BottomSheet
	label={title}
	{onClose}
	hideFrom="md"
	headerClass="items-start pt-5.5"
	bodyClass="pt-1 pb-[max(env(safe-area-inset-bottom),28px)]"
>
	{#snippet header()}
		<TriangleAlert
			size={18}
			class="mt-[3px] shrink-0 text-status-wanted"
			aria-hidden="true"
		/>
		<h2
			class="min-w-0 flex-1 text-[17px] font-semibold leading-6 tracking-tight text-fg"
		>
			{title}
		</h2>
	{/snippet}
	<SaveWarningBody {warning} layout="sheet" />
</BottomSheet>
