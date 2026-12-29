<script lang="ts">
	let { label, expected, actual }: { label: string; expected: string; actual: string } = $props();
</script>

<li class="flex min-h-12 items-center gap-4 border-t border-white/[0.06] py-1.5 text-sm text-fg first:border-t-0">
	<span class="min-w-0 flex-1 [overflow-wrap:anywhere]">{label}</span>
	<span class="max-w-[60%] text-right text-[13px] [overflow-wrap:anywhere]">
		<span class="text-fg-subtle">{expected}</span>
		<span class="font-medium text-status-wanted">{actual}</span>
	</span>
</li>
