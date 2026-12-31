<script>
  import { onMount } from 'svelte';
  import Badge from '../components/Badge.svelte';
  import Icon from '../components/Icon.svelte';
  import PageHeader from '../components/PageHeader.svelte';
  import State from '../components/State.svelte';
  import { api } from '../lib/api.svelte.js';
  import { dateTime, healthTitle } from '../lib/format.js';
  import { toast } from '../lib/ui.svelte.js';

  let report = $state(null);
  let error = $state('');
  let checking = $state(false);

  const states = {
    critical: { tone: 'bad', label: 'critical', icon: 'alert', color: 'text-red-600 dark:text-red-400', rank: 0 },
    warning: { tone: 'warn', label: 'warning', icon: 'alert', color: 'text-amber-600 dark:text-amber-400', rank: 1 },
    unknown: { tone: 'muted', label: 'not checked', icon: 'help', color: 'text-zinc-500', rank: 2 },
    info: { tone: 'info', label: 'info', icon: 'info', color: 'text-sky-600 dark:text-sky-400', rank: 3 },
    ok: { tone: 'ok', label: 'ok', icon: 'check', color: 'text-emerald-600 dark:text-emerald-400', rank: 4 },
  };

  // Groups in the order of the server, problems first within a group.
  let groups = $derived.by(() => {
    const m = new Map();
    for (const c of report?.checks ?? []) {
      if (!m.has(c.group)) m.set(c.group, []);
      m.get(c.group).push(c);
    }
    return [...m].map(([name, checks]) => ({
      name,
      checks: checks.toSorted((a, b) => states[a.status].rank - states[b.status].rank),
    }));
  });

  async function load(manual = false) {
    if (checking) return;
    checking = true;
    try {
      report = await api.get('/api/health' + (manual ? '?refresh=1' : ''));
      error = '';
    } catch (e) {
      error = e.message;
      if (manual && report) toast.error(e.message);
    } finally {
      checking = false;
    }
  }

  onMount(() => {
    load();
    const t = setInterval(() => load(), 60000);
    return () => clearInterval(t);
  });
</script>

<PageHeader title="Health" description="Checks storage, shares, services and the Proxmox host">
  {#snippet actions()}
    <button class="btn btn-secondary" onclick={() => load(true)} disabled={checking}>
      <Icon name="refresh" size={16} class={checking ? 'animate-spin' : ''} />{checking ? 'Checking…' : 'Check now'}
    </button>
  {/snippet}
</PageHeader>

{#if !report}
  <div class="card"><State loading={!error} {error} /></div>
{:else}
  {@const s = states[report.status]}
  <section class="card flex flex-wrap items-center gap-x-4 gap-y-3 px-4 py-4" aria-live="polite">
    <Icon name={s.icon} size={32} class={s.color} />
    <div class="min-w-0 flex-1">
      <h2 class="text-lg leading-tight font-semibold">{healthTitle(report)}</h2>
      <p class="mt-0.5 text-xs text-zinc-500">
        {report.checks.length} checks · {dateTime(report.checked_at)}
        {#if error}<span class="text-red-600 dark:text-red-400">· last refresh failed: {error}</span>{/if}
      </p>
    </div>
    <div class="flex flex-wrap gap-2">
      {#each Object.entries(states) as [key, st]}
        {#if report.counts[key]}<Badge tone={st.tone} dot>{report.counts[key]} {st.label}</Badge>{/if}
      {/each}
    </div>
  </section>

  {#each groups as g (g.name)}
    <section class="card mt-4">
      <div class="card-header"><h2 class="card-title">{g.name}</h2></div>
      <ul class="divide-y divide-zinc-100 dark:divide-ink-800">
        {#each g.checks as c}
          {@const st = states[c.status]}
          <li>
            <a href="#{c.link}" class="flex items-start gap-3 px-4 py-3 text-sm hover:bg-zinc-50 dark:hover:bg-ink-850">
              <Icon name={st.icon} size={18} class="mt-0.5 {st.color}" />
              <div class="min-w-0 flex-1">
                <p class="font-medium">{c.name}</p>
                <p class="break-words text-zinc-500 dark:text-zinc-400">{c.detail}</p>
                {#if c.hint}<p class="mt-1 break-words text-zinc-700 dark:text-zinc-200">{c.hint}</p>{/if}
              </div>
              <Badge tone={st.tone}>{st.label}</Badge>
            </a>
          </li>
        {/each}
      </ul>
    </section>
  {/each}
{/if}
