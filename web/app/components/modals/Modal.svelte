<script lang="ts">
	import Button from "@components/shared/Button.svelte";
	import { closeOnBack } from "@lib/close-on-back.svelte";
	import type { Snippet } from "svelte";
	import { fromAction } from "svelte/attachments";
	import { tick } from "svelte";
	import { fade } from "svelte/transition";
	import { cubicOut } from "svelte/easing";
	import { X } from "@lucide/svelte";
	import { lockScroll, unlockScroll } from "@lib/scrollLock";
	import {
		initialFocusTarget,
		portal,
		trapFocus,
	} from "@lib/focus-trap";
	import { m as i18n } from "@lib/paraglide/messages.js";

	type Props = {
		open: boolean;
		title: string;
		// What the dialog is about, one muted line under its title.
		subtitle?: string;
		size?: "md" | "lg" | "xl" | "2xl" | "3xl" | "4xl";
		onClose: () => void;
		children: Snippet;
		footer?: Snippet;
		// Below sm the dialog takes the whole screen.
		fullOnPhone?: boolean;
		// The body has no padding and does not scroll: its content lays out
		// scrolling parts of its own, and its height.
		flush?: boolean;
	};

	let { open, title, subtitle, size = "lg", onClose, children, footer, fullOnPhone = false, flush = false }: Props = $props();

	closeOnBack(() => open, () => onClose());

	let modalRoot = $state<HTMLDivElement | null>(null);
	let lastFocused: HTMLElement | null = null;
	let titleId = `modal-title-${Math.random().toString(36).slice(2, 10)}`;

	$effect(() => {
		if (!open) {
			if (lastFocused) {
				lastFocused.focus();
				lastFocused = null;
			}
			return;
		}
		lastFocused = document.activeElement as HTMLElement | null;
		lockScroll();
		tick().then(() => {
			if (!modalRoot) return;
			initialFocusTarget(modalRoot)?.focus();
		});
		return unlockScroll;
	});

	function onRootKeydown(e: KeyboardEvent) {
		if (e.key === "Escape") {
			e.stopPropagation();
			onClose();
		}
	}

	function onBackdropMousedown(e: MouseEvent) {
		// Only close on a click that started AND ended on the backdrop —
		// avoids closing when a drag-select begins inside the dialog and
		// releases on the backdrop.
		if (e.target === e.currentTarget) onClose();
	}

	// Re-home the overlay on <body> so the fixed backdrop is never clipped or
	// neutralised by a transformed / pointer-events-none ancestor (e.g. a card's
	// hover overlay). Lets a dialog be declared anywhere in the tree.
	function modalIn(_node: Element, params: { duration?: number } = {}) {
		const duration = params.duration ?? 180;
		return {
			duration,
			easing: cubicOut,
			css: (t: number) => `
				opacity: ${t};
				transform: translateY(${(1 - t) * 8}px) scale(${0.97 + 0.03 * t});
			`,
		};
	}

	const sizeClass = $derived(
		size === "md"
			? "max-w-md"
			: size === "lg"
				? "max-w-xl"
				: size === "xl"
					? "max-w-2xl"
					: size === "2xl"
						? "max-w-4xl"
						: size === "3xl"
							? "max-w-5xl"
							: "max-w-6xl",
	);
</script>

{#if open}
	<!-- biome-ignore lint/a11y/noStaticElementInteractions: the scrim is the pointer's way out; Escape is the keyboard's -->
	<div
		{@attach fromAction(portal)}
		class={[
			"fixed inset-0 z-50 flex items-center justify-center bg-black/60 px-2 backdrop-blur-sm sm:px-4",
			fullOnPhone && "max-sm:px-0",
		]}
		transition:fade={{ duration: 180 }}
		onmousedown={onBackdropMousedown}
		role="presentation"
	>
		<div
			bind:this={modalRoot}
			{@attach fromAction(trapFocus)}
			role="dialog"
			aria-modal="true"
			aria-labelledby={titleId}
			onkeydown={onRootKeydown}
			tabindex="-1"
			transition:modalIn|global
			class={[
				"w-full overflow-hidden rounded-xl border border-border bg-bg-elevated text-fg shadow-3",
				sizeClass,
				fullOnPhone && "max-sm:h-full max-sm:rounded-none max-sm:border-0",
			]}
		>
			<div class={["flex max-h-[85vh] flex-col", fullOnPhone && "max-sm:h-full max-sm:max-h-none"]}>
				<header
					class={[
						"flex items-center justify-between gap-4 border-b border-border px-5 py-3.5",
						fullOnPhone && "max-sm:pt-[calc(0.875rem+env(safe-area-inset-top))]",
					]}
				>
					<div class="min-w-0">
						<h2
							id={titleId}
							class="text-base font-semibold tracking-tight text-fg"
						>
							{title}
						</h2>
						{#if subtitle}
							<p class="truncate text-[13px] text-fg-subtle">{subtitle}</p>
						{/if}
					</div>
					<Button
						variant="ghost"
						size="icon"
						type="button"
						class="shrink-0"
						onclick={onClose}
						aria-label={i18n.common_close()}
					>
						<X size={16} aria-hidden="true" />
					</Button>
				</header>
				<div class={flush ? "min-h-0 flex-1 overflow-hidden" : "flex-1 overflow-y-auto px-5 py-4"}>
					{@render children()}
				</div>
				{#if footer}
					<footer
						class={[
							"flex flex-wrap items-center justify-end gap-2 border-t border-border px-5 py-3.5 [&_button]:flex-1 [&_button]:justify-center [&_button]:whitespace-nowrap sm:[&_button]:flex-none",
							fullOnPhone && "max-sm:pb-[max(env(safe-area-inset-bottom),0.875rem)]",
						]}
					>
						{@render footer()}
					</footer>
				{/if}
			</div>
		</div>
	</div>
{/if}
