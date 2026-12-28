<script>
  // Selects disks of the host for a RAID array. Old content must be
  // confirmed by typing, because it is erased.
  import Badge from './Badge.svelte';
  import { capacity } from '../lib/format.js';

  // array: name of the array the disks are for ('' = new array)
  let { disks, selected = $bindable([]), confirmed = $bindable(true), array = '', minBytes = 0, single = false } = $props();

  let showUsed = $state(false);
  let typed = $state('');

  const free = $derived(disks.filter((d) => d.free));
  const used = $derived(disks.filter((d) => !d.free && !d.partition));
  const chosen = $derived(selected.map((id) => disks.find((d) => d.id === id)).filter(Boolean));
  const erase = $derived(chosen.filter((d) => d.content && !(array && d.array === array)));

  $effect(() => {
    confirmed = erase.length === 0 || typed.trim().toUpperCase() === 'ERASE';
  });

  function toggle(id) {
    if (single) selected = [id];
    else selected = selected.includes(id) ? selected.filter((x) => x !== id) : [...selected, id];
    typed = '';
  }
</script>

{#snippet info(d)}
  <span class="min-w-0 flex-1">
    <span class="mono font-medium">/dev/{d.name}</span>
    <span class="text-zinc-500">· {capacity(d.size_bytes)}{d.partition ? ' · partition' : ''}{d.ssd ? ' · SSD' : ''}{d.transport ? ` · ${d.transport.toUpperCase()}` : ''}</span>
    <span class="block truncate text-xs text-zinc-500">{d.model || 'unknown model'}{d.serial ? ` · S/N ${d.serial}` : ''}</span>
    {#if d.free && array && d.array === array}
      <span class="block text-xs text-sky-600 dark:text-sky-400">was a member of this array before</span>
    {:else if d.free && d.content}
      <span class="block text-xs text-amber-700 dark:text-amber-400">contains: {d.content}</span>
    {:else if !d.free}
      <span class="block text-xs text-zinc-500">{d.reason}</span>
    {/if}
  </span>
{/snippet}

<div class="space-y-3">
  {#if free.length === 0}
    <p class="rounded-lg border border-zinc-200 px-3 py-3 text-sm text-zinc-500 dark:border-ink-800">
      No free disk found on the host. Connect a disk – the list updates by itself.
    </p>
  {:else}
    <div class="max-h-72 divide-y divide-zinc-200 overflow-y-auto rounded-lg border border-zinc-200 dark:divide-ink-800 dark:border-ink-800">
      {#each free as d (d.id)}
        {@const small = d.size_bytes < minBytes}
        <label class="flex items-center gap-3 px-3 py-2 text-sm {small ? 'opacity-50' : 'cursor-pointer hover:bg-zinc-50 dark:hover:bg-ink-850'}">
          <input
            type={single ? 'radio' : 'checkbox'}
            name="raid-disk"
            class="accent-brand-500"
            checked={selected.includes(d.id)}
            disabled={small}
            onchange={() => toggle(d.id)}
          />
          {@render info(d)}
          {#if small}<Badge>too small</Badge>{:else if !d.content}<Badge tone="ok">empty</Badge>{/if}
        </label>
      {/each}
    </div>
  {/if}

  {#if used.length}
    <button type="button" class="text-xs text-zinc-500 underline" onclick={() => (showUsed = !showUsed)}>
      {showUsed ? 'Hide' : 'Show'} {used.length} disks in use
    </button>
    {#if showUsed}
      <ul class="space-y-2 text-sm">
        {#each used as d}<li class="flex px-3">{@render info(d)}</li>{/each}
      </ul>
    {/if}
  {/if}

  {#if erase.length}
    <div class="rounded-lg border border-red-300 bg-red-50 px-3 py-3 text-sm text-red-800 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300">
      <label for="erase-confirm">
        <b>All data on {erase.map((d) => '/dev/' + d.name).join(', ')} will be lost.</b> Type <b class="mono">ERASE</b> to confirm:
      </label>
      <input id="erase-confirm" class="input mono mt-2" bind:value={typed} autocomplete="off" />
    </div>
  {/if}
</div>
