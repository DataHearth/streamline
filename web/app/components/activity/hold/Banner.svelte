<script lang="ts">
	import { CircleAlert, CircleCheck, CircleX } from "@lucide/svelte";
	import Button from "@components/shared/Button.svelte";

	let {
		title,
		body,
		failed = false,
		ok = false,
		action,
	}: {
		title: string;
		body: string;
		failed?: boolean;
		ok?: boolean;
		action?: { label: string; run: () => void; busy?: boolean };
	} = $props();
</script>

<div
	role={failed ? "alert" : "status"}
	class={[
		"mb-5 flex flex-wrap items-center gap-x-4 gap-y-3 rounded-lg px-4 py-3.5",
		failed ? "bg-status-failed/10" : ok ? "bg-status-available/10" : "bg-status-wanted/10",
	]}
>
	<div class="flex min-w-0 flex-[1_1_240px] gap-3">
		{#if failed}
			<CircleX size={20} class="shrink-0 text-status-failed" aria-hidden="true" />
		{:else if ok}
			<CircleCheck size={20} class="shrink-0 text-status-available" aria-hidden="true" />
		{:else}
			<CircleAlert size={20} class="shrink-0 text-status-wanted" aria-hidden="true" />
		{/if}
		<div class="min-w-0">
			<p class="text-sm font-semibold text-fg">{title}</p>
			<p class="text-[13px] text-fg-muted [overflow-wrap:anywhere]">{body}</p>
		</div>
	</div>
	{#if action}
		<Button variant="secondary" disabled={action.busy} onclick={action.run}>{action.label}</Button>
	{/if}
</div>
