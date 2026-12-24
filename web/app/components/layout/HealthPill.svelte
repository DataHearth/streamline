<script lang="ts">
	import { fly } from "svelte/transition";
	import { cubicOut } from "svelte/easing";
	import { closeOnBack } from "@lib/close-on-back.svelte";
	import { createSystemHealth } from "@lib/system-health.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";
	import HealthCauses from "./HealthCauses.svelte";
	import HealthHeading from "./HealthHeading.svelte";

	// The top bar's health pill and the panel it opens, admin-only and from md.
	// A phone reads the same state in the bottom nav's More menu.
	const health = createSystemHealth();

	let open = $state(false);
	let root = $state<HTMLDivElement | null>(null);
	let trigger = $state<HTMLButtonElement | null>(null);
	let panel = $state<HTMLDivElement | null>(null);

	function close() {
		open = false;
	}
	closeOnBack(() => open, close);

	$effect(() => {
		if (!open) return;
		panel?.focus();
		const onDown = (e: MouseEvent) => {
			if (!root?.contains(e.target as Node)) close();
		};
		const onKey = (e: KeyboardEvent) => {
			if (e.key !== "Escape") return;
			e.preventDefault();
			close();
			trigger?.focus();
		};
		document.addEventListener("mousedown", onDown);
		document.addEventListener("keydown", onKey);
		return () => {
			document.removeEventListener("mousedown", onDown);
			document.removeEventListener("keydown", onKey);
		};
	});

	// The panel covers the page's own controls, so it goes once the keyboard
	// has walked out of it. A press on nothing focusable has no new target.
	function onFocusOut(e: FocusEvent) {
		const to = e.relatedTarget as Node | null;
		if (to && !root?.contains(to)) close();
	}
</script>

<!-- In place rather than portalled to the body: Tab goes from the pill into its
     panel and on to the page. -->
<div bind:this={root} onfocusout={onFocusOut} class="relative hidden md:block">
	<button
		bind:this={trigger}
		type="button"
		onclick={() => (open = !open)}
		aria-haspopup="dialog"
		aria-expanded={open}
		aria-label={i18n.health_pill_label({ state: health.summary })}
		class={`health-pill health-${health.state} inline-flex h-9 items-center gap-2 whitespace-nowrap rounded-full px-3 font-mono text-[11px] uppercase tracking-[0.08em] transition-colors`}
	>
		<span aria-hidden="true" class="health-dot h-1.5 w-1.5 rounded-full"></span>
		{health.label}
		{#if health.count > 1}<span>· {health.count}</span>{/if}
	</button>

	{#if open}
		<div
			bind:this={panel}
			role="dialog"
			aria-label={i18n.health_title()}
			tabindex="-1"
			transition:fly={{ duration: 160, y: -4, easing: cubicOut }}
			class="health-panel absolute right-0 z-50 flex w-[400px] flex-col overflow-hidden rounded-lg border border-border-strong bg-bg-elevated text-fg shadow-4 focus:outline-none"
		>
			<div class="flex shrink-0 items-center gap-3 border-b border-border px-4 py-3">
				<HealthHeading {health} />
			</div>
			<div class="min-h-0 flex-1 overflow-y-auto overscroll-contain">
				<HealthCauses {health} onNavigate={close} />
			</div>
		</div>
	{/if}
</div>

<style>
	.health-pill {
		--tone: var(--status-paused);
		--fill: 10%;
		--line: 22%;
		background-color: color-mix(in srgb, var(--tone) var(--fill), transparent);
		border: 1px solid color-mix(in srgb, var(--tone) var(--line), transparent);
		color: var(--tone);
	}
	.health-pill.health-ok {
		--tone: var(--status-available);
	}
	.health-pill.health-attention {
		--tone: var(--status-wanted);
	}
	.health-pill.health-action {
		--tone: var(--status-failed);
	}
	/* No hue of its own: the paused grey of the status palette, and text one
	   grey up since it sits on a translucent fill. */
	.health-pill.health-unknown {
		--fill: 15%;
		--line: 35%;
		color: var(--fg-muted);
	}
	.health-pill:hover,
	.health-pill[aria-expanded="true"] {
		--line: 60%;
	}
	.health-dot {
		background-color: var(--tone);
	}
	.health-ok .health-dot {
		animation: health-pulse 2s var(--ease) infinite;
	}
	.health-panel {
		--gap: 10px;
		top: calc(100% + var(--gap));
		max-width: calc(100vw - 16px);
		/* The bar's height covers the pill and the gap under it; 16px stay free
		   below. */
		max-height: calc(100dvh - var(--top-bar-height) - env(safe-area-inset-top) - 16px);
	}
	@keyframes health-pulse {
		0% {
			box-shadow: 0 0 0 0 color-mix(in srgb, var(--status-available) 40%, transparent);
		}
		70% {
			box-shadow: 0 0 0 6px transparent;
		}
		100% {
			box-shadow: 0 0 0 0 transparent;
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.health-ok .health-dot {
			animation: none;
		}
	}
</style>
