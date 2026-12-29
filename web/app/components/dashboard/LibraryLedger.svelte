<script lang="ts">
	import { ChevronRight } from "@lucide/svelte";
	import type { LedgerEntry, LedgerRow } from "@lib/dashboard";
	import { m as i18n } from "@lib/paraglide/messages.js";

	// The four libraries on the same columns: what each holds, what it still
	// wants, what is on its way — each in the unit that medium is counted in.
	// A row opens its library. Phone stacks each row; from md it is a table.
	// The four lines are there from the first paint, in one order: until the
	// figures are read each holds its place with a skeleton, and when they
	// cannot be each says so and offers to ask again.
	let {
		entries,
		free,
	}: {
		entries: LedgerEntry[];
		// Admin only: system info is.
		free?: string;
	} = $props();

	const pct = (v: number, of: number) => (of > 0 ? Math.min(100, (v / of) * 100) : 0);
</script>

{#snippet bar(r: LedgerRow)}
	<div class="flex h-[3px] w-full overflow-hidden rounded-full bg-white/[0.08]" aria-hidden="true">
		<div class="bg-status-available" style:width="{pct(r.have, r.total)}%"></div>
		<div class="bg-status-downloading" style:width="{pct(r.moving, r.total)}%"></div>
		<div class="bg-status-wanted" style:width="{pct(r.wanted, r.total)}%"></div>
	</div>
{/snippet}

{#snippet figure(v: number, unit: string, token: string, label: string)}
	{#if v > 0}
		<span class="whitespace-nowrap">
			<span class="font-semibold tabular" style:color="var(--status-{token})">{v.toLocaleString()}</span>
			<span class="text-fg-subtle">{unit}</span>
			<span class="sr-only">{label}</span>
		</span>
	{:else}
		<span class="text-fg-faint" aria-hidden="true">—</span><span class="sr-only">0 {label}</span>
	{/if}
{/snippet}

<section aria-labelledby="ledger-title">
	<header class="mb-3 flex items-baseline justify-between gap-3">
		<h2 id="ledger-title" class="text-base font-semibold tracking-tight text-fg">{i18n.nav_library()}</h2>
		{#if free}
			<span class="font-mono text-[11.5px] text-fg-subtle">{i18n.dash_disk_free({ size: free })}</span>
		{/if}
	</header>

	<div class="overflow-hidden rounded-lg border border-border bg-bg-elevated">
		<div class="ledger-grid hidden border-b border-border px-5 py-2.5 md:grid" aria-hidden="true">
			<span></span>
			<span class="eyebrow text-[10px] text-fg-subtle">{i18n.dash_col_library()}</span>
			<span class="eyebrow text-[10px] text-fg-subtle">{i18n.status_wanted()}</span>
			<span class="eyebrow text-[10px] text-fg-subtle">{i18n.dash_col_queue()}</span>
			<span></span>
		</div>

		<ul>
			{#each entries as e, i (e.key)}
				<li class={i > 0 ? "border-t border-border" : ""} data-testid="ledger-{e.key}" data-state={e.state}>
					{#if e.state === "loading"}
						<div class="flex flex-col gap-3 px-4 py-4 md:px-5" aria-busy="true">
							<span class="sr-only">{e.label} · {i18n.common_loading()}</span>
							<div class="h-3 w-40 rounded bg-bg-hover motion-safe:animate-pulse" aria-hidden="true"></div>
							<div class="h-[3px] w-full rounded bg-bg-hover motion-safe:animate-pulse" aria-hidden="true"></div>
						</div>
					{:else if e.state === "error"}
						<!-- A flex line on a phone; from md the table's own columns, the
						     retry taking the two figure columns and the chevron's. -->
						<div role="alert" class="ledger-grid flex items-center px-4 py-2 md:grid md:px-5 md:py-3">
							<div class="flex min-w-0 shrink-0 items-center gap-2.5">
								<span class="h-2 w-2 shrink-0 rounded-full opacity-50" style:background="var(--kind-{e.token})"></span>
								<span class="truncate text-[14px] font-semibold text-fg-muted">{e.label}</span>
							</div>
							<span class="ml-2.5 min-w-0 flex-1 text-xs text-status-failed md:ml-0">{i18n.dash_ledger_load_failed()}</span>
							<button
								type="button"
								onclick={e.retry}
								aria-label={i18n.dash_ledger_retry({ name: e.label })}
								class="ml-2.5 inline-flex h-11 shrink-0 items-center rounded-md border border-border bg-bg-elevated px-3 text-xs text-fg-muted transition hover:text-fg focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring md:col-span-3 md:ml-0 md:justify-self-end lg:h-8"
							>
								{i18n.common_retry()}
							</button>
						</div>
					{:else}
						{const r = $derived(e.row)}
						<a
							href={r.href}
							aria-label="{i18n.dash_open_library({ name: r.label })} · {r.count}"
							class="block px-4 py-3.5 transition hover:bg-surface focus:outline-none focus-visible:bg-surface md:px-5 md:py-4"
						>
							<!-- Phone -->
							<div class="md:hidden">
								<div class="flex items-center gap-2.5">
									<span class="h-2 w-2 shrink-0 rounded-full" style:background="var(--kind-{r.token})"></span>
									<span class="text-[14px] font-semibold text-fg">{r.label}</span>
									<span class="ml-auto truncate font-mono text-[12px] text-fg-muted">{r.count}</span>
									<ChevronRight size={16} class="shrink-0 text-fg-faint" aria-hidden="true" />
								</div>
								<div class="mt-2.5">{@render bar(r)}</div>
								<div class="mt-2 flex flex-wrap items-baseline gap-x-3 gap-y-0.5 font-mono text-[11px]">
									<!-- No column heads here, so the figures carry their own word;
									     the unit is the row's count above. -->
									{#if r.wanted > 0}
										<span class="whitespace-nowrap"><span class="font-semibold tabular text-status-wanted">{r.wanted.toLocaleString()}</span> <span class="text-fg-subtle">{i18n.lc_wanted()}</span></span>
									{/if}
									{#if r.moving > 0}
										<span class="whitespace-nowrap"><span class="font-semibold tabular text-status-downloading">{r.moving.toLocaleString()}</span> <span class="text-fg-subtle">{i18n.lc_queued()}</span></span>
									{/if}
									<span class="ml-auto truncate text-fg-subtle">{r.detail}</span>
								</div>
							</div>
							<!-- md and up -->
							<div class="ledger-grid hidden items-center md:grid">
								<div class="flex min-w-0 items-center gap-2.5">
									<span class="h-2 w-2 shrink-0 rounded-full" style:background="var(--kind-{r.token})"></span>
									<span class="truncate text-[14px] font-semibold text-fg">{r.label}</span>
								</div>
								<div class="min-w-0">
									<div class="flex min-w-0 items-baseline gap-2.5">
										<span class="whitespace-nowrap text-[13px] text-fg">{r.count}</span>
										<span class="truncate font-mono text-[11px] text-fg-subtle">{r.detail}</span>
									</div>
									<div class="mt-2">{@render bar(r)}</div>
								</div>
								<div class="font-mono text-[12px]">{@render figure(r.wanted, r.wantedUnit, "wanted", i18n.status_wanted())}</div>
								<div class="font-mono text-[12px]">{@render figure(r.moving, r.movingUnit, "downloading", i18n.dash_col_queue())}</div>
								<ChevronRight size={14} class="text-fg-faint" aria-hidden="true" />
							</div>
						</a>
					{/if}
				</li>
			{/each}
		</ul>
	</div>
</section>

<style>
	/* The tablet band is 698px of content once the rail and the gutters are
	   paid for: 112px figure columns leave the library column ~220px, enough
	   for "8 series" and its episode count side by side. Only from md, where
	   the rows are a grid: the error line is a flex line below it and keeps
	   its own gaps. */
	@media (min-width: 768px) {
		.ledger-grid {
			grid-template-columns: 112px minmax(0, 1fr) 112px 112px 14px;
			column-gap: 20px;
		}
	}
	@media (min-width: 1024px) {
		.ledger-grid {
			grid-template-columns: 150px minmax(0, 1fr) 132px 132px 14px;
			column-gap: 24px;
		}
	}
</style>
