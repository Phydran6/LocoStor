<script>
  import { onMount, onDestroy } from 'svelte';
  import Icon from './Icon.svelte';
  import Badge from './Badge.svelte';
  import Modal from './Modal.svelte';
  import MicrosoftLogo from './MicrosoftLogo.svelte';
  import { api, session } from '../lib/api.svelte.js';
  import { toast, confirm } from '../lib/ui.svelte.js';
  import { dateTime } from '../lib/format.js';

  const callback = '/api/auth/sso/callback';
  const origin = location.origin;
  const host = location.hostname;
  const secureOrigin = location.protocol === 'https:' || host === 'localhost' || host === '127.0.0.1';

  let cfg = $state(null);
  let open = $state(false);
  let st = $state({ status: 'none', steps: [] });
  let busy = $state(false);
  let err = $state('');
  let timer = null;

  async function load() {
    try {
      const r = await api.get('/api/auth/sso');
      cfg = r.config;
      return r;
    } catch (e) {
      toast.error(e.message);
    }
  }
  onMount(async () => {
    const r = await load();
    // A setup that is still running (page reloaded): show it again.
    if (r && (r.setup.status === 'signin' || r.setup.status === 'working')) {
      st = r.setup;
      open = true;
      poll();
    }
  });
  onDestroy(stop);

  function stop() {
    clearInterval(timer);
    timer = null;
  }
  function poll() {
    stop();
    timer = setInterval(async () => {
      const s = await api.get('/api/auth/sso/setup').catch(() => null);
      if (!s) return;
      st = s;
      if (s.status === 'ok' || s.status === 'error' || s.status === 'none') {
        stop();
        if (s.status === 'ok') {
          toast.success('Sign-in with Microsoft is set up');
          session.sso = true;
          load();
        }
      }
    }, 1500);
  }

  function openAssistant() {
    st = { status: 'none', steps: [] };
    err = '';
    open = true;
  }

  async function start() {
    busy = true;
    err = '';
    try {
      st = await api.post('/api/auth/sso/setup');
      poll();
    } catch (e) {
      err = e.message;
    } finally {
      busy = false;
    }
  }

  function close() {
    open = false;
    if (st.status === 'signin') api.del('/api/auth/sso/setup').catch(() => {});
    if (st.status !== 'working') stop();
  }

  async function copyCode() {
    try {
      await navigator.clipboard.writeText(st.user_code);
      toast.success('Code copied');
    } catch {
      // clipboard not available (HTTP) - the code is selectable
    }
  }

  async function turnOff() {
    const ok = await confirm({
      title: 'Turn off sign-in with Microsoft',
      message: `The button disappears from the login page and the client secret is deleted here. The app registration "${cfg.app_name}" stays in Entra ID – delete it there if you no longer need it. Setting up again reuses it.`,
      confirmLabel: 'Turn off',
      danger: true,
    });
    if (!ok) return;
    try {
      await api.del('/api/auth/sso');
      session.sso = false;
      toast.success('Sign-in with Microsoft is off');
      load();
    } catch (e) {
      toast.error(e.message);
    }
  }

  let addresses = $derived((cfg?.redirect_uris ?? []).map((u) => u.replace(callback, '')));
  let thisRegistered = $derived(addresses.includes(origin));
  let daysLeft = $derived(cfg?.secret_expiry ? Math.floor((new Date(cfg.secret_expiry) - Date.now()) / 86400000) : null);
</script>

<section class="card lg:col-span-2">
  <div class="card-header">
    <h2 class="card-title flex items-center gap-2"><MicrosoftLogo />Sign in with Microsoft 365</h2>
    {#if cfg}<Badge tone={cfg.enabled ? 'ok' : 'muted'} dot>{cfg.enabled ? 'on' : 'off'}</Badge>{/if}
  </div>
  <div class="space-y-3 p-4 text-sm">
    {#if !cfg}
      <p class="text-zinc-500">Loading…</p>
    {:else if cfg.enabled}
      <dl class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1">
        <dt class="text-zinc-500">Organization</dt>
        <dd>{cfg.tenant_name} <span class="mono text-xs text-zinc-500">{cfg.tenant_id}</span></dd>
        <dt class="text-zinc-500">App</dt>
        <dd>
          <a class="text-brand-700 hover:underline dark:text-brand-300" href={cfg.app_url} target="_blank" rel="noopener noreferrer">{cfg.app_name}</a>
          <span class="mono text-xs text-zinc-500">{cfg.client_id}</span>
        </dd>
        <dt class="text-zinc-500">Who may sign in</dt>
        <dd>
          Users and groups with the role <i>LocoStor administrator</i> –
          <a class="inline-flex items-center gap-1 text-brand-700 hover:underline dark:text-brand-300" href={cfg.users_url} target="_blank" rel="noopener noreferrer"
            >manage in Entra ID<Icon name="external" size={12} /></a
          >
        </dd>
        <dt class="text-zinc-500">Set up by</dt>
        <dd>{cfg.setup_by} · {dateTime(cfg.setup_at)}</dd>
        <dt class="text-zinc-500">Client secret</dt>
        <dd>
          valid until {dateTime(cfg.secret_expiry)}
          {#if daysLeft !== null && daysLeft < 0}<Badge tone="bad">expired</Badge>{:else if daysLeft !== null && daysLeft < 30}<Badge tone="warn">{daysLeft} days left</Badge>{/if}
        </dd>
        <dt class="text-zinc-500">Addresses</dt>
        <dd class="mono text-xs">{addresses.join(', ')}</dd>
      </dl>
      {#if !thisRegistered}
        <p class="flex items-start gap-1.5 rounded-lg bg-amber-500/10 px-3 py-2 text-xs text-amber-800 dark:text-amber-300">
          <Icon name="info" size={14} class="mt-px" />You opened LocoStor as {origin}, which is not registered yet. Run the assistant again to add it.
        </p>
      {/if}
      <div class="flex flex-wrap gap-2">
        <button class="btn btn-secondary" onclick={openAssistant}><Icon name="refresh" size={15} />Run assistant again</button>
        <button class="btn btn-secondary" onclick={turnOff}>Turn off</button>
      </div>
      <p class="hint">Running the assistant again renews the client secret and adds the address you are using now. Password and passkey login keep working.</p>
    {:else}
      <p class="text-zinc-600 dark:text-zinc-300">
        Log in with your Microsoft 365 work account – including your organization's MFA and Conditional Access. The assistant sets everything up in
        Entra ID by itself: you only sign in once with an administrator account.
      </p>
      <button class="btn btn-primary" onclick={openAssistant}><Icon name="plus" size={16} />Set up</button>
    {/if}
  </div>
</section>

<Modal title="Sign in with Microsoft 365" bind:open onclose={close} wide>
  {#if st.status === 'none'}
    <div class="space-y-3 text-sm">
      <p class="text-zinc-600 dark:text-zinc-300">Sign in once with a Microsoft 365 administrator. LocoStor then does the rest automatically:</p>
      <ul class="space-y-1.5">
        {#each ['Creates the app registration "LocoStor" with the LocoStor logo in your Entra ID (or updates the existing one)', 'Creates a client secret – it is stored only in this LocoStor', 'Creates the enterprise app: only assigned users can sign in', 'Grants the sign-in permissions (openid, profile, email, User.Read) for the organization', 'Assigns your account the role "LocoStor administrator"'] as item}
          <li class="flex items-start gap-2"><Icon name="check" size={16} class="mt-0.5 shrink-0 text-emerald-600 dark:text-emerald-400" />{item}</li>
        {/each}
      </ul>
      <div class="rounded-lg bg-zinc-50 px-3 py-2 dark:bg-ink-850">
        <p class="text-xs text-zinc-500">Microsoft sends the browser back to</p>
        <p class="mono text-xs break-all">{origin}{callback}</p>
      </div>
      {#if !secureOrigin}
        <p class="flex items-start gap-1.5 rounded-lg bg-red-500/10 px-3 py-2 text-xs text-red-700 dark:text-red-300">
          <Icon name="alert" size={14} class="mt-px" />Microsoft accepts sign-ins only for HTTPS addresses. Open LocoStor via HTTPS and start the assistant there.
        </p>
      {/if}
      <p class="hint">
        Needs a <b>Global Administrator</b> or <b>Cloud Application Administrator</b>, and Internet access from LocoStor to login.microsoftonline.com and
        graph.microsoft.com. Microsoft will ask you to accept permissions for "Microsoft Graph Command Line Tools" – LocoStor uses them only for this setup and
        does not keep them.
      </p>
      {#if err}<p class="flex items-center gap-1.5 text-red-600 dark:text-red-400"><Icon name="alert" size={16} />{err}</p>{/if}
    </div>
  {:else if st.status === 'signin'}
    <div class="space-y-4 text-sm">
      <p class="text-zinc-600 dark:text-zinc-300">Open the Microsoft page, enter this code and sign in with the administrator account:</p>
      <div class="flex flex-wrap items-center gap-3">
        <span class="mono rounded-lg bg-zinc-100 px-4 py-2 text-2xl font-semibold tracking-widest select-all dark:bg-ink-950">{st.user_code}</span>
        <button class="btn btn-secondary" onclick={copyCode}>Copy</button>
        <a class="btn btn-primary" href={st.verification_uri} target="_blank" rel="noopener noreferrer"><MicrosoftLogo />Open {st.verification_uri.replace('https://', '')}</a>
      </div>
      <p class="flex items-center gap-2 text-zinc-500">
        <span class="h-4 w-4 animate-spin rounded-full border-2 border-zinc-300 border-t-brand-500 dark:border-zinc-700"></span>Waiting for the sign-in…
      </p>
      <p class="hint">Accept the permissions when asked. The code is valid for 15 minutes.</p>
    </div>
  {:else}
    <div class="space-y-3 text-sm">
      <ul class="space-y-1.5">
        {#each st.steps as s}
          <li class="flex items-start gap-2"><Icon name="check" size={16} class="mt-0.5 shrink-0 text-emerald-600 dark:text-emerald-400" />{s}</li>
        {/each}
        {#if st.status === 'working'}
          <li class="flex items-center gap-2 text-zinc-500">
            <span class="h-4 w-4 animate-spin rounded-full border-2 border-zinc-300 border-t-brand-500 dark:border-zinc-700"></span>Setting up in Entra ID…
          </li>
        {/if}
      </ul>
      {#if st.status === 'error'}
        <p class="flex items-start gap-1.5 rounded-lg bg-red-500/10 px-3 py-2 text-red-700 dark:text-red-300"><Icon name="alert" size={16} class="mt-px shrink-0" />{st.error}</p>
      {:else if st.status === 'ok'}
        <p class="rounded-lg bg-emerald-500/10 px-3 py-2 text-emerald-800 dark:text-emerald-300">
          All set. Next time, click <b>Sign in with Microsoft</b> on the login page. More people can be allowed in Entra ID: Enterprise apps → {cfg?.app_name} → Users
          and groups.
        </p>
      {/if}
    </div>
  {/if}
  {#snippet footer()}
    {#if st.status === 'none'}
      <button class="btn btn-secondary" onclick={close}>Cancel</button>
      <button class="btn btn-primary" onclick={start} disabled={busy || !secureOrigin || session.demo}><MicrosoftLogo />{busy ? 'Starting…' : 'Sign in with Microsoft'}</button>
    {:else if st.status === 'error'}
      <button class="btn btn-secondary" onclick={close}>Close</button>
      <button class="btn btn-primary" onclick={openAssistant}>Try again</button>
    {:else}
      <button class="btn {st.status === 'ok' ? 'btn-primary' : 'btn-secondary'}" onclick={close}>{st.status === 'ok' ? 'Done' : 'Cancel'}</button>
    {/if}
  {/snippet}
</Modal>
