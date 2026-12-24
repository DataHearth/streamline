<script lang="ts">
	import { TriangleAlert } from "@lucide/svelte";
	import SaveWarningBody from "./SaveWarningBody.svelte";
	import { saveWarningTitle } from "@lib/save-warning";
	import type { DownloadClientSaveWarning } from "@lib/types";

	let { warning }: { warning: DownloadClientSaveWarning } = $props();
</script>

<div
	role="status"
	class="flex gap-2.5 rounded-lg border border-status-wanted/35 bg-status-wanted/[0.07] px-3.5 py-3"
>
	<TriangleAlert
		size={16}
		class="mt-0.5 shrink-0 text-status-wanted"
		aria-hidden="true"
	/>
	<div class="min-w-0 flex-1">
		<p class="mb-1 text-[13px] font-semibold leading-5 text-status-wanted">
			{saveWarningTitle(warning)}
		</p>
		<SaveWarningBody {warning} layout="panel" />
	</div>
</div>
