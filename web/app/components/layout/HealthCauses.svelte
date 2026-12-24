<script lang="ts">
	import { ArrowRight, CircleCheck, LoaderCircle, TriangleAlert } from "@lucide/svelte";
	import { twMerge } from "tailwind-merge";
	import {
		HEALTH_TONE,
		LEVEL_LABELS,
		type HealthCause,
		type HealthLevel,
		type SystemHealth,
	} from "@lib/system-health.svelte";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// The health panel's body: the causes grouped by level, the most serious
	// first, or one line saying there is none, or that nothing was read.
	// `onNavigate` closes the panel, since a link to the page already open
	// changes no route.
	type Props = { health: SystemHealth; touch?: boolean; onNavigate: () => void };
	let { health, touch = false, onNavigate }: Props = $props();

	const uid = $props.id();

	let groups = $derived(
		(["action", "attention", "info"] as const)
			.map((level: HealthLevel) => ({
				level,
				causes: health.causes.filter((c) => c.level === level),
			}))
			.filter((g) => g.causes.length > 0),
	);

	function follow(cause: HealthCause) {
		if (cause.focusField) sessionStorage.setItem("streamline:focus-field", cause.focusField);
		onNavigate();
	}
</script>

{#snippet notice(Icon: typeof CircleCheck, tone: string, title: string, body: string, spin = false)}
	<div class={twMerge("flex gap-3 py-4", touch ? "px-5" : "px-4")}>
		<span class="mt-px" style:color={tone}>
			<Icon
				size={20}
				aria-hidden="true"
				class={spin ? "animate-spin motion-reduce:animate-none" : ""}
			/>
		</span>
		<div class="min-w-0">
			<p class={twMerge("font-semibold text-fg", touch ? "text-[15px]" : "text-[13.5px]")}>{title}</p>
			{#if body}
				<p class={twMerge("mt-1 leading-[1.5] text-fg-muted", touch ? "text-[13.5px]" : "text-[12.5px]")}>
					{body}
				</p>
			{/if}
		</div>
	</div>
{/snippet}

{#if !health.info}
	{#if health.failed}
		{@render notice(
			TriangleAlert,
			HEALTH_TONE.unknown,
			i18n.health_unreadable(),
			i18n.health_unreadable_help(),
		)}
	{:else}
		{@render notice(LoaderCircle, HEALTH_TONE.unknown, i18n.health_checking(), "", true)}
	{/if}
{:else if !groups.length}
	{@render notice(
		CircleCheck,
		HEALTH_TONE.ok,
		i18n.health_all_clear(),
		i18n.health_all_clear_help(),
	)}
{:else}
	{#each groups as g, i (g.level)}
		{#if i > 0}
			<hr class="border-0 border-t border-border" />
		{/if}
		<h3
			id="{uid}-{g.level}"
			class={twMerge("eyebrow pt-3 text-[10.5px]", touch ? "px-5" : "px-4")}
			style:color={HEALTH_TONE[g.level]}
		>
			{LEVEL_LABELS[g.level]()}
		</h3>
		<ul aria-labelledby="{uid}-{g.level}">
			{#each g.causes as c (c.id)}
				<li class={twMerge("flex gap-3", touch ? "px-5 py-4" : "px-4 py-3.5")}>
					<span
						class="tile grid h-8 w-8 shrink-0 place-items-center rounded-md"
						style:--tone={HEALTH_TONE[c.level]}
					>
						<c.icon size={16} aria-hidden="true" />
					</span>
					<div class="min-w-0 flex-1">
						<p
							id="{uid}-{c.id}"
							class={twMerge(
								"font-semibold leading-[1.35] text-fg",
								touch ? "text-[15px]" : "text-[13.5px]",
							)}
						>
							{c.title}
						</p>
						<p
							class={twMerge(
								"mt-1 break-words leading-[1.5] text-fg-muted",
								touch ? "text-[13.5px]" : "text-[12.5px]",
							)}
						>
							{c.body}
						</p>
						<!-- Two causes can point at one page: the cause's title tells
						     the links apart when they are read on their own. -->
						<a
							href={c.href}
							onclick={() => follow(c)}
							aria-describedby="{uid}-{c.id}"
							class={twMerge(
								"inline-flex items-center gap-1 font-semibold text-accent-text hover:underline",
								touch ? "-mb-2 min-h-11 text-[14px]" : "mt-1.5 text-[12.5px]",
							)}
						>
							{i18n.health_fix({ page: c.page })}
							<ArrowRight size={14} aria-hidden="true" />
						</a>
					</div>
				</li>
			{/each}
		</ul>
	{/each}
{/if}

<style>
	.tile {
		color: var(--tone);
		background-color: color-mix(in srgb, var(--tone) 14%, transparent);
	}
</style>
