<script>
  import { onMount } from 'svelte';
  import Icon from '../components/Icon.svelte';
  import Badge from '../components/Badge.svelte';
  import Progress from '../components/Progress.svelte';
  import State from '../components/State.svelte';
  import Modal from '../components/Modal.svelte';
  import DiskPicker from '../components/DiskPicker.svelte';
  import PageHeader from '../components/PageHeader.svelte';
  import { api } from '../lib/api.svelte.js';
  import { capacity, tone } from '../lib/format.js';
  import { host, loadHost } from '../lib/host.svelte.js';
  import { showTask } from '../lib/tasks.svelte.js';
  import { toast, confirm } from '../lib/ui.svelte.js';

  let arrays = $state(null);
  let error = $state('');
  let disks = $state([]);
  let installed = $state(false);
  let manageError = $state('');
  let starting = $state(false);

  // Changes run in the agent on the Proxmox host.
  let capable = $derived(!!(host.info?.available && host.info.features?.includes('raid')));
  let editable = $derived(capable && installed && !manageError);

  // Dialog: add, replace, remove, grow, speed, delete, create
  let mode = $state('');
  let open = $state(false);
  let name = $state('');
  let member = $state(null);
  let picked = $state([]);
  let pickOK = $state(true);
  let form = $state({});
  let formError = $state('');
  let current = $derived(arrays?.find((a) => a.name === name));

  const levels = {
    raid1: { min: 2, label: 'RAID 1 – mirror', text: 'All disks hold the same data; one working disk is enough.', size: () => 1 },
    raid5: { min: 3, label: 'RAID 5 – one disk may fail', text: 'Capacity of all disks but one.', size: (n) => n - 1 },
    raid6: { min: 4, label: 'RAID 6 – two disks may fail', text: 'Capacity of all disks but two.', size: (n) => n - 2 },
    raid10: { min: 2, label: 'RAID 10 – fast mirror', text: 'Half of the capacity; at least one disk may fail.', size: (n) => n / 2 },
    raid0: { min: 2, label: 'RAID 0 – no protection', text: 'If one disk fails, all data is lost.', size: (n) => n },
  };
  const redundant = (a) => ['raid1', 'raid4', 'raid5', 'raid6', 'raid10'].includes(a.level);
  const complete = (a) => a.active_disks === a.raid_disks;
  const idle = (a) => !a.sync_action;
  const spares = (a) => a.members.filter((m) => m.state === 'spare');
  const checking = (a) => /^(check|repair)/.test(a.sync_action || '');

  async function load() {
    try {
      if (capable) {
        try {
          const o = await api.get('/api/host/raid');
          arrays = o.arrays;
          disks = o.disks;
          installed = o.installed;
          manageError = '';
          error = '';
          return;
        } catch (e) {
          manageError = e.message;
        }
      }
      arrays = await api.get('/api/raid');
      error = '';
    } catch (e) {
      error = e.message;
    }
  }

  onMount(() => {
    loadHost(true).then(load);
    const t = setInterval(load, 5000);
    return () => clearInterval(t);
  });

  // run starts a change on the host and shows its live output.
  async function run(body) {
    starting = true;
    formError = '';
    try {
      const r = await api.post('/api/host/raid', body);
      open = false;
      showTask(r.task, { base: '/api/host', title: 'RAID', onDone: load });
    } catch (e) {
      if (open) formError = e.message;
      else toast.error(e.message);
      load();
    } finally {
      starting = false;
    }
  }

  function show(m, a = null, mem = null) {
    mode = m;
    name = a?.name ?? '';
    member = mem;
    picked = [];
    pickOK = true;
    formError = '';
    form = {
      raid_devices: a ? a.raid_disks + (spares(a).length || 1) : 0,
      min: a?.speed_min || 0,
      max: a?.speed_max || 0,
      confirm: '',
      level: 'raid1',
      spare: a && m === 'replace' ? (spares(a)[0]?.name ?? '') : '',
      spare_disks: 0,
    };
    open = true;
  }

  async function ask(a, action, title, message, confirmLabel, extra = {}) {
    if (await confirm({ title, message, confirmLabel, danger: ['stop', 'repair'].includes(action) })) run({ action, array: a?.name, ...extra });
  }

  async function installMdadm() {
    try {
      const r = await api.post('/api/host/system/install', { packages: ['mdadm'] });
      showTask(r.task, { base: '/api/host', title: 'Install mdadm', onDone: load });
    } catch (e) {
      toast.error(e.message);
    }
  }

  // Number of data disks in the array, spares not counted.
  let dataDisks = $derived(picked.length - (form.level === 'raid0' ? 0 : Number(form.spare_disks) || 0));
  let newSize = $derived.by(() => {
    const sizes = picked.map((id) => disks.find((d) => d.id === id)?.size_bytes ?? 0);
    if (!form.level || dataDisks < levels[form.level].min) return 0;
    return Math.min(...sizes) * levels[form.level].size(dataDisks);
  });

  let ready = $derived.by(() => {
    if (starting) return false;
    switch (mode) {
      case 'add':
        return picked.length > 0 && pickOK;
      case 'replace':
        return !!form.spare || (picked.length === 1 && pickOK);
      case 'create':
        return pickOK && dataDisks >= levels[form.level].min;
      case 'delete':
        return form.confirm.trim() === name;
      default:
        return true;
    }
  });

  function submit(e) {
    e.preventDefault();
    if (!ready) return;
    const base = { action: mode, array: name };
    switch (mode) {
      case 'add':
        return run({ ...base, disks: picked, erase: true });
      case 'replace':
        return run(form.spare ? { ...base, member: member.name, spare: form.spare } : { ...base, member: member.name, disks: picked, erase: true });
      case 'remove':
        return run({ ...base, member: member.name });
      case 'grow':
        return run({ ...base, raid_devices: Number(form.raid_devices) });
      case 'speed':
        return run({ ...base, speed_min: Math.round(form.min * 1) || 0, speed_max: Math.round(form.max * 1) || 0 });
      case 'delete':
        return run({ ...base, confirm: form.confirm.trim() });
      case 'create':
        return run({ action: 'create', level: form.level, disks: picked, erase: true, spare_disks: form.level === 'raid0' ? 0 : Number(form.spare_disks) || 0 });
    }
  }

  const titles = $derived({
    add: `Add disks to /dev/${name}`,
    replace: `Replace /dev/${member?.name}`,
    remove: `Remove /dev/${member?.name}`,
    grow: `Number of disks in /dev/${name}`,
    speed: `Rebuild speed of /dev/${name}`,
    delete: `Delete /dev/${name}`,
    create: 'Create RAID array',
  });
  const labels = { add: 'Add', replace: 'Replace', remove: 'Remove', grow: 'Change', speed: 'Save', delete: 'Delete array', create: 'Create' };

  // Why an active disk cannot be removed right now ('' = possible).
  function removeBlocked(a, m) {
    if (!redundant(a)) return 'This RAID level has no redundancy';
    if (['active', 'write-mostly'].includes(m.state) && a.redundancy < 1) return 'No redundancy left – removing this disk would destroy the array';
    return '';
  }
  function replaceBlocked(a, m) {
    if (!redundant(a)) return 'This RAID level has no redundancy';
    if (!['active', 'write-mostly'].includes(m.state)) return 'Only active disks can be replaced';
    if (!complete(a) || !idle(a)) return 'Possible once the array is complete and idle';
    return '';
  }

  // Slot display: a slot whose disk is still being rebuilt is not "missing".
  const slotState = (a, i) => (a.status[i] === 'U' ? 'up' : a.members.some((m) => m.slot === i && m.state === 'rebuilding') ? 'rebuilding' : 'missing');
  const slotClass = {
    up: 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-400',
    rebuilding: 'bg-amber-500/15 text-amber-700 dark:text-amber-400',
    missing: 'bg-red-500/15 text-red-700 dark:text-red-400',
  };
</script>

<PageHeader title="RAID" description="Software RAID (mdadm) arrays of the Proxmox host">
  {#snippet actions()}
    <button class="btn btn-secondary" onclick={load}><Icon name="refresh" size={16} />Refresh</button>
    {#if editable}
      <button
        class="btn btn-secondary"
        disabled={starting}
        onclick={() => ask(null, 'assemble', 'Find existing arrays', 'Search all disks of the host for RAID arrays that are not running and start them? No data is changed on the disks.', 'Search')}
        ><Icon name="layers" size={16} />Find arrays</button
      >
      <button class="btn btn-primary" onclick={() => show('create')}><Icon name="plus" size={16} />Create array</button>
    {/if}
  {/snippet}
</PageHeader>

{#if host.info && !editable && arrays !== null}
  <div class="mb-4 flex flex-wrap items-center gap-3 rounded-lg border border-amber-300 bg-amber-50 px-4 py-3 text-sm text-amber-900 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-200">
    <Icon name="alert" size={18} />
    {#if !host.info.available}
      <span class="flex-1"
        >Read only: the Proxmox host is not connected. Run the installer once on the <b>host</b> shell to manage the arrays here – see <a class="underline" href="#/update">Update</a>.</span
      >
    {:else if !capable}
      <span class="flex-1">Read only: the agent on the Proxmox host is too old to manage RAID.</span>
      <a class="btn btn-primary" href="#/update">Update host agent</a>
    {:else if manageError}
      <span class="flex-1">Read only: {manageError}</span>
    {:else}
      <span class="flex-1">Read only: <span class="mono">mdadm</span> is not installed on the Proxmox host.</span>
      <button class="btn btn-primary" onclick={installMdadm}>Install mdadm</button>
    {/if}
  </div>
{/if}

{#if arrays === null || arrays.length === 0}
  <div class="card">
    <State loading={arrays === null && !error} {error} empty="No RAID arrays on this host yet" icon="layers" />
  </div>
{:else}
  <div class="grid items-start gap-4 xl:grid-cols-2">
    {#each arrays as a (a.name)}
      <section class="card overflow-hidden">
        <div class="card-header">
          <div class="flex items-center gap-3">
            <h2 class="mono text-base font-semibold">/dev/{a.name}</h2>
            <Badge tone={tone(a.health)} dot>{a.health}</Badge>
          </div>
          <span class="text-sm text-zinc-500">{a.level || '–'} · {capacity(a.size_bytes)}</span>
        </div>

        <div class="space-y-4 px-4 py-4">
          {#if a.status}
            <div class="flex flex-wrap items-center gap-2" aria-label="Disk slots">
              {#each a.status.split('') as _, i}
                {@const s = slotState(a, i)}
                <div class="flex h-9 w-9 items-center justify-center rounded-md text-xs font-semibold {slotClass[s]}" title="Slot {i}: {s}">
                  {#if s === 'missing'}✕{:else if s === 'rebuilding'}<Icon name="refresh" size={14} />{:else}{i}{/if}
                </div>
              {/each}
              <span class="ml-2 text-sm text-zinc-500">{a.active_disks}/{a.raid_disks} disks active</span>
            </div>
          {/if}

          {#if a.progress >= 0}
            <div>
              <div class="mb-1 flex justify-between text-sm">
                <span class="font-medium capitalize">{a.sync_action}</span>
                <span class="text-zinc-500">{a.progress}%{a.finish ? ` · ${a.finish} left` : ''}{a.speed ? ` · ${a.speed}` : ''}</span>
              </div>
              <Progress value={a.progress} tone="warn" label="{a.sync_action} progress" />
            </div>
          {:else if a.sync_action}
            <p class="text-sm text-zinc-500">Sync: {a.sync_action}</p>
          {/if}

          <dl class="grid grid-cols-2 gap-x-4 gap-y-1 text-sm sm:grid-cols-4">
            <div><dt class="text-xs text-zinc-500">State</dt><dd>{a.state}{a.read_only ? ' (ro)' : ''}</dd></div>
            <div><dt class="text-xs text-zinc-500">Array state</dt><dd>{a.array_state || '–'}</dd></div>
            <div><dt class="text-xs text-zinc-500">Mismatches</dt><dd>{a.mismatch_cnt}</dd></div>
            <div><dt class="text-xs text-zinc-500">Members</dt><dd>{a.members.length}</dd></div>
            {#if editable}
              <div class="col-span-2 sm:col-span-4"><dt class="text-xs text-zinc-500">Used by</dt><dd>{a.in_use || 'nothing'}</dd></div>
            {/if}
          </dl>

          {#if editable}
            <div class="flex flex-wrap gap-2 border-t border-zinc-200 pt-4 dark:border-ink-800">
              {#if a.state !== 'active'}
                <button
                  class="btn btn-primary"
                  disabled={starting}
                  onclick={() => ask(a, 'run', `Start /dev/${a.name}`, 'Start the array with the disks that are present, even if some are missing?', 'Start')}
                  ><Icon name="play" size={16} />Start</button
                >
              {:else}
                {#if redundant(a)}
                  <button class="btn {complete(a) ? 'btn-secondary' : 'btn-primary'}" onclick={() => show('add', a)}><Icon name="plus" size={16} />Add disk</button>
                  {#if checking(a)}
                    <button class="btn btn-secondary" disabled={starting} onclick={() => run({ action: 'idle', array: a.name })}><Icon name="x" size={16} />Stop check</button>
                  {:else}
                    <button class="btn btn-secondary" disabled={starting || !idle(a) || !complete(a)} onclick={() => run({ action: 'check', array: a.name })}
                      ><Icon name="check" size={16} />Check</button
                    >
                    {#if a.mismatch_cnt > 0}
                      <button
                        class="btn btn-secondary"
                        disabled={starting || !idle(a) || !complete(a)}
                        onclick={() => ask(a, 'repair', `Repair /dev/${a.name}`, 'Rewrite all places where the disks do not match? With RAID 1 and 10 it is not known which copy is the right one.', 'Repair')}
                        ><Icon name="shield" size={16} />Repair</button
                      >
                    {/if}
                  {/if}
                  <button class="btn btn-secondary" onclick={() => show('speed', a)}>Rebuild speed</button>
                  <button class="btn btn-secondary" disabled={!idle(a)} onclick={() => show('grow', a)}>Number of disks</button>
                  <button
                    class="btn btn-secondary"
                    disabled={starting || !idle(a) || !complete(a)}
                    onclick={() => ask(a, 'grow-size', `Use full disk size`, 'After replacing all disks with larger ones, the array can use the additional space. Extend it now?', 'Extend')}
                    >Use full disk size</button
                  >
                {/if}
                {#if a.fs_type}
                  <button
                    class="btn btn-secondary"
                    disabled={starting || a.sync_action?.startsWith('reshape')}
                    onclick={() =>
                      ask(a, 'resize-fs', 'Extend file system', `Extend ${a.fs_type === 'LVM2_member' ? 'the LVM volume' : `the ${a.fs_type} file system`} to the full size of /dev/${a.name}? Existing data is kept.`, 'Extend')}
                    >Extend file system</button
                  >
                {/if}
                {#if redundant(a)}
                  <button
                    class="btn btn-secondary"
                    disabled={starting || !idle(a)}
                    onclick={() =>
                      ask(
                        a,
                        'bitmap',
                        a.bitmap ? 'Turn off bitmap' : 'Turn on bitmap',
                        a.bitmap ? 'Without the write-intent bitmap every interruption needs a complete resync. Turn it off?' : 'The write-intent bitmap makes the resync after a crash much shorter. Turn it on?',
                        a.bitmap ? 'Turn off' : 'Turn on',
                        { bitmap: !a.bitmap }
                      )}>Bitmap: {a.bitmap ? 'on' : 'off'}</button
                  >
                {/if}
                {#if a.read_only}
                  <button class="btn btn-secondary" disabled={starting} onclick={() => run({ action: 'readwrite', array: a.name })}>Make writable</button>
                {/if}
              {/if}
              <button
                class="btn btn-secondary"
                disabled={starting || !!a.in_use}
                title={a.in_use}
                onclick={() => ask(a, 'stop', `Stop /dev/${a.name}`, 'Stop the array? The data stays on the disks; "Find arrays" starts it again.', 'Stop')}>Stop</button
              >
              <button class="btn btn-secondary hover:!text-red-600" disabled={!!a.in_use} title={a.in_use} onclick={() => show('delete', a)}><Icon name="trash" size={16} />Delete</button>
            </div>
          {/if}
        </div>

        <div class="overflow-x-auto">
          <table class="table border-t border-zinc-200 dark:border-ink-800">
            <thead><tr><th>Slot</th><th>Device</th><th>State</th>{#if editable}<th class="text-right">Actions</th>{/if}</tr></thead>
            <tbody>
              {#each a.members as m (m.name)}
                {@const d = disks.find((x) => x.name === m.name)}
                <tr>
                  <td class="w-16">{m.slot >= 0 ? m.slot : m.state === 'spare' || m.state === 'faulty' ? '–' : m.index}</td>
                  <td>
                    <span class="mono">/dev/{m.name}</span>
                    {#if d}<span class="block text-xs text-zinc-500">{d.model}{d.serial ? ` · S/N ${d.serial}` : ''}</span>{/if}
                  </td>
                  <td><Badge tone={m.state === 'active' ? 'ok' : tone(m.state)}>{m.state}</Badge></td>
                  {#if editable}
                    {@const noReplace = replaceBlocked(a, m)}
                    {@const noRemove = removeBlocked(a, m)}
                    <td class="text-right whitespace-nowrap">
                      <button class="btn-icon disabled:opacity-30" disabled={!!noReplace || a.state !== 'active'} title={noReplace || 'Replace'} aria-label="Replace /dev/{m.name}" onclick={() => show('replace', a, m)}
                        ><Icon name="refresh" size={16} /></button
                      >
                      <button
                        class="btn-icon hover:!text-red-600 disabled:opacity-30"
                        disabled={!!noRemove || a.state !== 'active'}
                        title={noRemove || 'Remove'}
                        aria-label="Remove /dev/{m.name}"
                        onclick={() => show('remove', a, m)}><Icon name="trash" size={16} /></button
                      >
                    </td>
                  {/if}
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </section>
    {/each}
  </div>
{/if}

<Modal title={titles[mode] ?? ''} bind:open wide={['add', 'replace', 'create'].includes(mode)}>
  <form id="raid-form" class="space-y-4 text-sm" onsubmit={submit}>
    {#if mode === 'create'}
      <div>
        <label class="label" for="r-level">RAID level</label>
        <select id="r-level" class="input" bind:value={form.level}>
          {#each Object.entries(levels) as [v, l]}<option value={v}>{l.label}</option>{/each}
        </select>
        <p class="hint">{levels[form.level].text} At least {levels[form.level].min} disks.</p>
      </div>
      <DiskPicker {disks} bind:selected={picked} bind:confirmed={pickOK} />
      {#if form.level !== 'raid0'}
        <div>
          <label class="label" for="r-spares">Of these as spare</label>
          <input id="r-spares" class="input" type="number" min="0" max={Math.max(0, picked.length - levels[form.level].min)} bind:value={form.spare_disks} />
          <p class="hint">Spare disks take over automatically when a disk fails.</p>
        </div>
      {/if}
      <p>Usable capacity: <b>{newSize ? capacity(newSize) : '–'}</b></p>
      <p class="text-zinc-500">The array is created without a file system. Format and mount it on the host afterwards.</p>
    {:else if mode === 'add' && current}
      <p class="text-zinc-600 dark:text-zinc-300">
        {complete(current)
          ? 'The array is complete, so the disk becomes a spare. It takes over when a disk fails, or extends the array with "Number of disks".'
          : 'The disk fills a missing slot and the array is rebuilt. If a rebuild is already running, the disk waits for its turn.'}
      </p>
      <DiskPicker {disks} array={name} minBytes={current.min_disk_bytes} bind:selected={picked} bind:confirmed={pickOK} />
    {:else if mode === 'replace' && current}
      <p class="text-zinc-600 dark:text-zinc-300">
        The data is copied to the new disk while <span class="mono">/dev/{member.name}</span> stays in use, so the redundancy is kept. Remove the old disk when it is marked faulty.
      </p>
      {#if spares(current).length}
        <div>
          <label class="label" for="r-with">New disk</label>
          <select id="r-with" class="input" bind:value={form.spare}>
            {#each spares(current) as s}<option value={s.name}>Spare /dev/{s.name}</option>{/each}
            <option value="">Another disk…</option>
          </select>
        </div>
      {/if}
      {#if !form.spare}
        <DiskPicker {disks} array={name} single minBytes={current.min_disk_bytes} bind:selected={picked} bind:confirmed={pickOK} />
      {/if}
    {:else if mode === 'remove' && current}
      {#if ['active', 'write-mostly'].includes(member.state)}
        <p>
          <span class="mono">/dev/{member.name}</span> is in use. Without it the array keeps working, but only
          <b>{current.redundancy - 1}</b> more disk(s) may fail.{spares(current).length ? ' A spare disk takes over.' : ''}
        </p>
        <p class="text-zinc-500">To swap a disk, <b>Replace</b> is safer.</p>
      {:else if member.state === 'rebuilding'}
        <p>The rebuild onto <span class="mono">/dev/{member.name}</span> is stopped and the disk is removed.</p>
      {:else}
        <p>Remove <span class="mono">/dev/{member.name}</span> ({member.state}) from the array?</p>
      {/if}
    {:else if mode === 'grow' && current}
      <div>
        <label class="label" for="r-n">Disks in the array</label>
        <input id="r-n" class="input" type="number" min="2" max="256" bind:value={form.raid_devices} required />
        <p class="hint">Now {current.raid_disks}, plus {spares(current).length} spare. Add new disks as spares first.</p>
      </div>
      <p class="text-zinc-600 dark:text-zinc-300">
        The data is redistributed, which can take days with large disks. Have a backup, and do not turn off the host at the beginning. Afterwards use <b>Extend file system</b>.
      </p>
    {:else if mode === 'speed'}
      <div class="grid gap-4 sm:grid-cols-2">
        <div>
          <label class="label" for="r-min">Minimum (KiB/s)</label>
          <input id="r-min" class="input" type="number" min="0" bind:value={form.min} />
        </div>
        <div>
          <label class="label" for="r-max">Maximum (KiB/s)</label>
          <input id="r-max" class="input" type="number" min="0" bind:value={form.max} />
        </div>
      </div>
      <p class="hint">
        A higher minimum makes the rebuild faster while the array is in use, but slows down access to the files. 0 = system default. Applies until the host reboots.
      </p>
    {:else if mode === 'delete'}
      <p>
        <b class="text-red-600 dark:text-red-400">All data on the array is lost.</b> The array is stopped and its RAID information is removed from all member disks.
      </p>
      <div>
        <label class="label" for="r-confirm">Type <span class="mono">{name}</span> to confirm</label>
        <input id="r-confirm" class="input mono" bind:value={form.confirm} autocomplete="off" />
      </div>
    {/if}
    {#if formError}<p class="flex items-center gap-1.5 text-red-600 dark:text-red-400"><Icon name="alert" size={16} />{formError}</p>{/if}
  </form>
  {#snippet footer()}
    <button class="btn btn-secondary" onclick={() => (open = false)}>Cancel</button>
    <button class="btn {['remove', 'delete'].includes(mode) ? 'btn-danger' : 'btn-primary'}" form="raid-form" disabled={!ready}>{starting ? 'Starting…' : labels[mode]}</button>
  {/snippet}
</Modal>
