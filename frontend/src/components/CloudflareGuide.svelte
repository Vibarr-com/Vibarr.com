<script>
  import { t, roleLabel } from '../lib/i18n.svelte.js';
  import { copyText } from './settings/clipboard.js';
  import { onMount } from 'svelte';
  import { Copy, Check, ShieldCheck, AlertTriangle, CheckCircle2, XCircle, Info, ArrowLeft, ArrowRight, RefreshCw } from '@lucide/svelte';

  let { onNotice = null } = $props();

  let status = $state(null);
  let step = $state(0);
  let setup = $state('');
  let hostInput = $state('');
  let sameMachine = $state(true);
  let check = $state(null);
  let probe = $state(null);
  let plan = $state(null);
  let trust = $state('address');
  let busy = $state('');
  let copied = $state('');
  let team = $state('');
  let audience = $state('');
  let mapRows = $state([]);
  let savedRows = '[]';

  const cfg = $derived(status?.config || {});
  const guide = $derived(status?.guide || {});
  const isTunnel = $derived(setup === 'tunnel_docker' || setup === 'tunnel_host');
  const host = $derived(cleanHost(hostInput));
  const hostOK = $derived(/^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]*$/.test(host));
  const subdomain = $derived(host.split('.')[0] || '');
  const domain = $derived(host.split('.').slice(1).join('.'));
  const publicURL = $derived(hostOK ? `https://${host}${guide.base_path || ''}/` : '');
  const serviceURL = $derived(
    setup === 'tunnel_docker' ? guide.service_docker : (sameMachine || !guide.service_lan ? guide.service_local : guide.service_lan)
  );
  const teamClean = $derived(team.trim().toLowerCase().replace(/^https:\/\//, '').replace(/\/.*$/, '').replace(/\.cloudflareaccess\.com$/, ''));
  const audClean = $derived(audience.replace(/\s+/g, '').toLowerCase());
  const teamOK = $derived(/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(teamClean));
  const audOK = $derived(/^[0-9a-f]{32,128}$/.test(audClean));
  const stepCount = 4;

  function cleanHost(raw) {
    return String(raw || '').trim().toLowerCase().replace(/^[a-z]+:\/\//, '').replace(/[/?#].*$/, '').replace(/:\d+$/, '').replace(/\.$/, '');
  }
  function fmt(text, params = {}) {
    return t(text).replace(/\{(\w+)\}/g, (_, k) => params[k] ?? '');
  }

  const LINE_TEXT = {
    hatch_active: 'Cloudflare requirements are switched off for this run by {env}. Remove it and restart to enforce them again.',
    path_cloudflare: 'You opened this page through Cloudflare.',
    path_local: 'You opened this page directly on your home network, not through Cloudflare. To test Cloudflare, open {url} and press Check again there.',
    path_same_machine: 'You opened this page on the computer Vibarr runs on, not through Cloudflare. To test Cloudflare, open {url} and press Check again there.',
    path_cloudflare_untrusted: 'This request came through Cloudflare, but Vibarr does not trust the sender ({peer}) yet. Fix: press "Apply the matching Vibarr settings" below.',
    path_edge_unverified: 'This request carries Cloudflare headers, but did not arrive from Cloudflare. Most likely cause: your router or Docker hides the real sender address, or your reverse proxy does not pass on X-Forwarded-For. Vibarr ignores these headers.',
    path_other_proxy: 'This request came through a proxy, but not through Cloudflare. Most likely cause: the DNS record is set to "DNS only". Fix: switch it to "Proxied" in the Cloudflare dashboard, or open the Cloudflare address.',
    path_public_direct: 'This request came straight from the internet without Cloudflare. A port on your router is open to Vibarr. Fix: remove that port forward.',
    path_public_name_no_headers: 'You opened the public address, but Vibarr received no visitor information. Most likely cause: your reverse proxy does not send X-Forwarded-For. Fix: add the proxy headers from "Reverse Proxy" below.',
    https_yes: 'The visitor connection is encrypted (HTTPS).',
    https_no: 'The visitor reached Cloudflare without HTTPS. Fix: turn on "Always Use HTTPS" in the Cloudflare dashboard (SSL/TLS).',
    https_local: 'On your home network this page uses plain HTTP. That is normal at home.',
    visitor_address: 'Visitor address Vibarr will log: {ip}',
    visitor_is_proxy: 'Vibarr currently logs the tunnel address ({ip}) instead of the real visitor. Applying the settings below fixes this.',
    peer_expected: 'The connection came from the expected tunnel or proxy ({peer}).',
    token_ok: 'Cloudflare sign-in verified for {email}.',
    token_ok_service: 'Cloudflare service token verified.',
    token_detected: 'A Cloudflare sign-in was found on this request (team "{team}"). Press "Use the values Vibarr found" below.',
    token_local: 'The sign-in cannot be checked from the home network. Open {url} and check again there.',
    token_missing: 'No Cloudflare sign-in on this request. Most likely cause: no Access application covers {host} yet, or a Bypass rule matches. Fix: create the application (step above) and reload.',
    token_audience: 'The sign-in is for a different application. Most likely cause: the audience tag was copied from another application. Fix: copy the tag again.',
    token_issuer: 'The sign-in comes from team "{detected_team}", not "{team}". Fix: correct the team name.',
    token_signature: 'The sign-in was not signed by team "{team}". Fix: correct the team name.',
    token_unknown_key: 'The sign-in was signed with a key team "{team}" does not publish. Fix: check the team name, then reload the page.',
    token_keys_unavailable: 'Vibarr could not download the signing keys for team "{team}". Most likely cause: a typo in the team name, or this server has no internet. Fix: check the spelling.',
    token_expired: 'The sign-in has expired. Fix: reload the page to sign in again.',
    token_not_yet: 'The sign-in is not valid yet. Most likely cause: the clock on this server is wrong. Fix: set the time.',
    token_input_team: 'The team name is not valid. It is the part before .cloudflareaccess.com.',
    token_input_audience: 'The audience tag is not valid. It is a 64-character code of digits and the letters a-f.',
    local_reachable: 'Vibarr also still answers directly on your home network. That is expected and fine: people at home do not go through Cloudflare.',
    local_this_machine: 'Besides Cloudflare, Vibarr only answers on this computer itself.',
    exposure_check: 'Vibarr cannot see from the inside whether a router port is open to it. To check: turn off Wi-Fi on your phone and open http://<your home IP address>:{port}. It must not load.',
    exposure_proxied: 'Anyone who finds your home address can skip Cloudflare unless you turn on "Only accept visitors that come through Cloudflare" below.',
    ranges_info: 'Cloudflare address list: {count} ranges, dated {updated}.',
    ranges_old: 'The Cloudflare address list is old ({updated}). Fix: press "Refresh address list".',
    probe_ok: 'Works: {host} reaches this Vibarr through Cloudflare.',
    probe_signin: "Works: Cloudflare's sign-in screen answers at {host}.",
    probe_dns: '{host} does not exist yet. Most likely cause: the route (previous step) was not saved. Fix: add it, wait a minute, test again.',
    probe_timeout: '{host} did not answer in time. Fix: test again in a minute.',
    probe_private: '{host} points to a home network address, not to Cloudflare. Fix: use the tunnel route or a Proxied DNS record.',
    probe_certificate: '{host} has no valid certificate yet. Fix: wait a few minutes after adding the route.',
    probe_unreachable: 'Could not connect to {host}. Fix: check the address and test again.',
    probe_not_cloudflare: '{host} answers, but not through Cloudflare. Most likely cause: the DNS record is "DNS only". Fix: switch it to "Proxied".',
    probe_other_app: '{host} reaches a different app. Most likely cause: the Service URL points somewhere else. Fix: set it to the value shown in the previous step.',
    probe_tunnel_down: 'Cloudflare answers for {host} but cannot reach Vibarr (error {status}). Most likely cause: cloudflared is not running, or the Service URL is wrong. Fix: start it and compare the Service URL.',
    probe_reached_gate: '{host} reaches Vibarr, but without the Cloudflare sign-in screen. Fix: create the Access application for this address.',
    probe_blocked: 'Cloudflare blocked the test for {host} (status {status}). A firewall rule may block servers; open the address in your browser instead.',
    probe_unexpected: '{host} gave an unexpected answer (status {status}). Open the address in your browser to see it.',
  };
  const CHANGE_TEXT = {
    setup: 'Remember this setup choice',
    public_host: 'Remember the public address {to}',
    trusted_origin: 'Accept sign-ins and changes made from {to}',
    cookie_secure_mode: 'Sign-in cookie: "never secure" becomes "automatic" (secure over HTTPS)',
    trusted_proxy: 'Trust {to} to tell Vibarr the real visitor address',
    trust_cloudflare: "Read the visitor address from Cloudflare's header, only from trusted senders",
    visitor_address: "Read the visitor address from Cloudflare's header, only when the request comes from Cloudflare's own address ranges",
  };
  function lineText(line) {
    return fmt(LINE_TEXT[line.code] || line.code, { ...(line.params || {}), url: line.params?.url || publicURL || t('your public address') });
  }

  function rowsKey(rows) {
    return JSON.stringify(rows.map((m) => [m.email, m.user_id]));
  }
  async function api(method, path, body) {
    const res = await fetch(`/api/v1/system/cloudflare${path}`, {
      method,
      headers: body ? { 'Content-Type': 'application/json' } : undefined,
      body: body ? JSON.stringify(body) : undefined,
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.detail || t('Request failed.'));
    return data;
  }
  // Address rows edited since the last answer stay until they are saved.
  function adopt(next, unchangedRows = savedRows) {
    status = next;
    setup = next.config.setup || setup;
    if (next.config.public_host && !hostInput) hostInput = next.config.public_host;
    if (next.config.team_name && !team) team = next.config.team_name;
    if (next.config.audience && !audience) audience = next.config.audience;
    const rows = (next.config.identity_map || []).map((m) => ({ email: m.email, user_id: m.user_id }));
    if (rowsKey(mapRows) === unchangedRows) mapRows = rows;
    savedRows = rowsKey(rows);
  }
  async function run(name, fn) {
    if (busy) return false;
    busy = name;
    try { await fn(); return true; } catch (err) { onNotice?.(err.message); return false; } finally { busy = ''; }
  }
  const load = () => run('load', async () => {
    adopt(await api('GET', ''));
    if (cfg.setup && cfg.setup !== 'none' && cfg.public_host) { step = 3; await runCheckInner(); }
  });
  async function runCheckInner() {
    const draft = teamOK && audOK ? { team_name: teamClean, audience: audClean } : {};
    check = await api('POST', '/check', draft);
    if (setup && setup !== 'none' && hostOK) {
      plan = await api('POST', '/apply', { setup, public_host: host, trust, dry_run: true });
    }
  }
  const runCheck = () => run('check', runCheckInner);
  const choose = (value) => run('choose', async () => {
    setup = value;
    adopt(await api('PATCH', '', { setup: value }));
    step = value === 'none' ? 0 : 1;
  });
  const saveHost = () => run('host', async () => {
    adopt(await api('PATCH', '', { setup, public_host: host }));
    step = 2;
  });
  const runProbe = () => run('probe', async () => { probe = await api('POST', '/probe', { public_host: host }); });
  const applySettings = () => run('apply', async () => {
    const out = await api('POST', '/apply', { setup, public_host: host, trust });
    adopt(out.status);
    onNotice?.(t('Vibarr settings applied. You can undo this below.'));
    await runCheckInner();
  });
  const undo = () => run('undo', async () => {
    adopt(await api('POST', '/undo'));
    onNotice?.(t('The applied settings were undone.'));
    await runCheckInner();
  });
  const patch = (body, done, sentRows) => run('patch', async () => {
    adopt(await api('PATCH', '', body), sentRows);
    if (done) onNotice?.(t(done));
    try { await runCheckInner(); } catch {}
  });
  const refreshRanges = () => run('ranges', async () => {
    adopt(await api('POST', '/ranges/refresh'));
    onNotice?.(t('Address list refreshed.'));
  });
  function useDetected() {
    team = check?.token?.detected_team || team;
    audience = check?.token?.detected_audience || audience;
    runCheck();
  }
  async function patchCheckbox(el, body, done) {
    const ok = await patch(body, done);
    if (!ok && el) el.checked = !el.checked;
  }
  async function saveAccess(el, requireToken) {
    const ok = await patch(
      { team_name: teamClean, audience: audClean, require_access_token: requireToken },
      requireToken ? 'Cloudflare sign-in is now required for visitors from outside.' : 'Saved.'
    );
    if (!ok && el) el.checked = !requireToken;
  }
  const saveMap = () => patch(
    { identity_map: mapRows.filter((m) => m.email.trim() && m.user_id).map((m) => ({ email: m.email.trim(), user_id: Number(m.user_id) })) },
    'Saved.',
    rowsKey(mapRows)
  );
  async function copy(value, key) {
    const ok = await copyText(value, (msg) => onNotice?.(t(msg)));
    if (ok) {
      copied = key;
      setTimeout(() => { if (copied === key) copied = ''; }, 1500);
    }
  }
  function go(n) { step = n; if (n === 3 || n === 4) runCheck(); }

  onMount(load);
</script>

{#snippet copyRow(label, value, key)}
  <div class="cf-copy">
    <span class="cf-copy-label">{label}</span>
    <code data-no-i18n>{value}</code>
    <button type="button" class="v-btn-ghost cf-mini" onclick={() => copy(value, key)} aria-label={t('Copy')}>
      {#if copied === key}<Check size={13} /> {t('Copied')}{:else}<Copy size={13} /> {t('Copy')}{/if}
    </button>
  </div>
{/snippet}

{#snippet resultLine(line)}
  <li class="cf-line {line.state}">
    {#if line.state === 'ok'}<CheckCircle2 size={16} />{:else if line.state === 'bad'}<XCircle size={16} />{:else if line.state === 'warn'}<AlertTriangle size={16} />{:else}<Info size={16} />{/if}
    <span>{lineText(line)}</span>
  </li>
{/snippet}

{#snippet nav(back, next, nextLabel, nextDisabled)}
  <div class="cf-nav">
    <button type="button" class="v-btn-ghost" onclick={() => go(back)}><ArrowLeft size={14} /> {t('Back')}</button>
    {#if next !== null}
      <button type="button" class="v-btn" disabled={nextDisabled} onclick={() => go(next)}>{t(nextLabel)} <ArrowRight size={14} /></button>
    {/if}
  </div>
{/snippet}

<section class="v-card cf-card">
  <div class="cf-top">
    <div>
      <h3><ShieldCheck size={17} /> {t('Protect with Cloudflare')}</h3>
      <p class="cf-sub">{t('Reach Vibarr from outside your home without opening a port on your router. Vibarr shows each step and checks it for you.')}</p>
    </div>
    {#if status}
      <span class="v-pill" class:emerald={cfg.require_access_token || cfg.only_via_cloudflare}>
        {cfg.require_access_token ? t('Sign-in required') : cfg.only_via_cloudflare ? t('Only through Cloudflare') : cfg.setup && cfg.setup !== 'none' && cfg.public_host ? t('Set up') : t('Not set up')}
      </span>
    {/if}
  </div>

  {#if status?.disabled_by_env}
    <ul class="cf-lines"><li class="cf-line warn"><AlertTriangle size={16} /><span>{fmt(LINE_TEXT.hatch_active, { env: status.disable_env })}</span></li></ul>
  {/if}

  {#if !status}
    <p class="cf-sub">{t('Loading…')}</p>
  {:else if step === 0}
    <p class="cf-q">{t('How do you want to reach Vibarr from outside?')}</p>
    <div class="cf-choices">
      <button type="button" class="cf-choice" class:on={setup === 'tunnel_docker'} onclick={() => choose('tunnel_docker')}>
        <strong>{t('Cloudflare Tunnel in Docker')} {#if guide.suggested === 'tunnel_docker'}<em>{t('Recommended')}</em>{/if}</strong>
        <span>{t('A small helper container next to Vibarr connects out to Cloudflare. No open ports.')}</span>
      </button>
      <button type="button" class="cf-choice" class:on={setup === 'tunnel_host'} onclick={() => choose('tunnel_host')}>
        <strong>{t('Cloudflare Tunnel installed on a computer')} {#if guide.suggested === 'tunnel_host'}<em>{t('Recommended')}</em>{/if}</strong>
        <span>{t('The same helper as a program on Windows, macOS or Linux: this computer or another one at home. No open ports.')}</span>
      </button>
      <button type="button" class="cf-choice" class:on={setup === 'proxied'} onclick={() => choose('proxied')}>
        <strong>{t('Cloudflare in front of my reverse proxy or forwarded port')}</strong>
        <span>{t('You already have a proxy or an open port, and a DNS record that is "Proxied" through Cloudflare.')}</span>
      </button>
      <button type="button" class="cf-choice" class:on={setup === 'none'} onclick={() => choose('none')}>
        <strong>{t("I don't use Cloudflare")}</strong>
        <span>{t('See "Reverse Proxy & Self-Hosted Networking" below for Nginx, Caddy and Traefik.')}</span>
      </button>
    </div>
  {:else}
    <p class="cf-step">{fmt('Step {n} of {total}', { n: step, total: stepCount })}</p>

    {#if step === 1}
      <h4>{t('Your public address')}</h4>
      <p class="cf-sub">{t('The address people will type to open Vibarr. Use a name under a domain you have on Cloudflare.')}</p>
      <div class="v-field">
        <label class="v-field-label" for="cf-public-host">{t('Public address')}</label>
        <input id="cf-public-host" name="cf_public_host" class="v-input" type="text" autocomplete="off" spellcheck="false" placeholder="vibarr.example.com" bind:value={hostInput} />
        <span class="v-field-hint" class:cf-bad={hostInput && !hostOK}>
          {#if hostInput && !hostOK}{t('That is not a full address yet. Example: vibarr.example.com')}{:else if hostOK}{fmt('Vibarr will be at {url}', { url: publicURL })}{:else}{t('You can paste a full link; Vibarr keeps only the name.')}{/if}
        </span>
      </div>
      <div class="cf-nav">
        <button type="button" class="v-btn-ghost" onclick={() => (step = 0)}><ArrowLeft size={14} /> {t('Back')}</button>
        <button type="button" class="v-btn" disabled={!hostOK || busy !== ''} onclick={saveHost}>{t('Next')} <ArrowRight size={14} /></button>
      </div>

    {:else if step === 2}
      {#if isTunnel}
        <h4>{t('Create the tunnel in Cloudflare')}</h4>
        <p class="cf-sub">{t('A tunnel is a private line from your home to Cloudflare. You do these clicks in the Cloudflare dashboard; Vibarr cannot do them for you and never asks for your Cloudflare password.')}</p>
        <ol class="cf-ol">
          <li>{t('In the Cloudflare dashboard open Networking > Tunnels and select "Create a tunnel".')}
            {@render copyRow(t('Tunnel name'), guide.tunnel_name, 'tname')}
          </li>
          {#if setup === 'tunnel_docker'}
            <li>{t('Choose Docker. Cloudflare shows a command with a long code after "--token". Copy only that code: it is your tunnel token.')}</li>
            <li>{t('Add this block under "services:" in the same compose file as Vibarr, replace the placeholder with your token, then run "docker compose up -d".')}
              <pre class="cf-code" data-no-i18n>{guide.compose}</pre>
              <button type="button" class="v-btn-ghost cf-mini" onclick={() => copy(guide.compose, 'compose')}>
                {#if copied === 'compose'}<Check size={13} /> {t('Copied')}{:else}<Copy size={13} /> {t('Copy')}{/if}
              </button>
              <p class="cf-note">{t('Vibarr does not need, see or store the tunnel token. It only goes into your own compose file.')}</p>
            </li>
          {:else}
            <li>{t('Choose your system (Windows, macOS, Linux). Cloudflare shows one command that installs the helper with your tunnel token. Run it on the computer that should hold the tunnel.')}
              <p class="cf-note">{t('Vibarr does not need, see or store the tunnel token.')}</p>
            </li>
            <li>
              <label class="cf-radio"><input id="cf-same-yes" name="cf_same_machine" type="radio" checked={sameMachine} onchange={() => (sameMachine = true)} /> {t('The helper runs on the same computer as Vibarr')}</label>
              <label class="cf-radio"><input id="cf-same-no" name="cf_same_machine" type="radio" checked={!sameMachine} onchange={() => (sameMachine = false)} /> {t('The helper runs on another computer at home')}</label>
              {#if !sameMachine && guide.loopback_only}
                <p class="cf-note cf-bad">{t('Vibarr currently listens only on its own computer, so another computer cannot reach it. Start Vibarr with host 0.0.0.0 first.')}</p>
              {:else if !sameMachine && !guide.service_lan}
                <p class="cf-note">{t('Use the home network address of the computer that runs Vibarr instead of "localhost".')}</p>
              {/if}
            </li>
          {/if}
          <li>{t('When Cloudflare shows the tunnel as connected, open its "Routes" tab, select "Add route" > "Published application" and fill in:')}
            {@render copyRow(t('Subdomain'), subdomain, 'sub')}
            {@render copyRow(t('Domain'), domain, 'dom')}
            {@render copyRow(t('Service URL'), serviceURL, 'svc')}
            {#if setup === 'tunnel_docker'}<p class="cf-note">{t('"vibarr" is the service name in your compose file. Not using Compose? Use http://<address of your server>:<port> instead.')}</p>{/if}
          </li>
        </ol>
      {:else}
        <h4>{t('Send the address through Cloudflare')}</h4>
        <ol class="cf-ol">
          <li>{t('In the Cloudflare dashboard open DNS > Records and make sure the record for your address is "Proxied" (orange cloud), not "DNS only".')}
            {@render copyRow(t('Record name'), subdomain, 'sub')}
          </li>
          <li>{t('Your reverse proxy must pass on who connected to it (the X-Forwarded-For header). The ready-made configs under "Reverse Proxy & Self-Hosted Networking" below do this.')}</li>
          <li>{t('In the next step Vibarr checks the path and trusts the visitor address only when the request really comes from Cloudflare.')}</li>
        </ol>
      {/if}
      <div class="cf-test">
        <button type="button" class="v-btn-ghost" disabled={busy !== ''} onclick={runProbe}>{busy === 'probe' ? t('Testing…') : fmt('Test {host} from the outside', { host })}</button>
        {#if probe}<ul class="cf-lines">{@render resultLine(probe)}</ul>{/if}
      </div>
      {@render nav(1, 3, 'Next', false)}

    {:else if step === 3}
      <h4>{t('Check my setup')}</h4>
      <p class="cf-sub">{t('Vibarr looks at the request your browser just made and tells you how it arrived.')}</p>
      {#if publicURL && check && check.path !== 'cloudflare' && check.path !== 'cloudflare_untrusted'}
        <a class="v-btn cf-open" href={publicURL + '#system-security'} target="_blank" rel="noopener">{fmt('Open {host} and continue there', { host })}</a>
      {/if}
      {#if check}
        <ul class="cf-lines">{#each check.lines as line (line.id)}{@render resultLine(line)}{/each}</ul>
      {/if}
      <button type="button" class="v-btn-ghost" disabled={busy !== ''} onclick={runCheck}><RefreshCw size={14} /> {busy === 'check' ? t('Checking…') : t('Check again')}</button>

      {#if plan && plan.changes.length > 0}
        <div class="cf-box">
          <strong>{t('Apply the matching Vibarr settings')}</strong>
          <p class="cf-note">{t('One click changes exactly this, and you can undo it:')}</p>
          <ul class="cf-changes">{#each plan.changes as ch (ch.field + ch.to)}<li>{fmt(CHANGE_TEXT[ch.field] || ch.field, ch)}</li>{/each}</ul>
          {#if plan.suggest_trust?.network}
            <label class="cf-radio"><input id="cf-trust-address" name="cf_trust" type="radio" checked={trust === 'address'} onchange={() => { trust = 'address'; runCheck(); }} /> {fmt('Trust only this address ({a}). Safest. If the tunnel container gets a new address, this page tells you and fixes it with one click.', { a: plan.suggest_trust.address })}</label>
            <label class="cf-radio"><input id="cf-trust-network" name="cf_trust" type="radio" checked={trust === 'network'} onchange={() => { trust = 'network'; runCheck(); }} /> {fmt('Trust the Docker network Vibarr shares with the tunnel ({n}). Nothing to fix after restarts; other containers on that network are trusted too.', { n: plan.suggest_trust.network })}</label>
          {/if}
          {#if plan.peer_pending}<p class="cf-note">{t('The tunnel address can only be trusted when you open this page through your public address. Apply now, then open the public address and apply once more.')}</p>{/if}
          <button type="button" class="v-btn" disabled={busy !== ''} onclick={applySettings}>{busy === 'apply' ? t('Applying…') : t('Apply these settings')}</button>
        </div>
      {:else if plan && !plan.peer_pending}
        <ul class="cf-lines"><li class="cf-line ok"><CheckCircle2 size={16} /><span>{t('The matching Vibarr settings are in place.')}</span></li></ul>
      {/if}
      {#if status.undo_available}
        <button type="button" class="v-btn-ghost cf-mini" disabled={busy !== ''} onclick={undo}>{t('Undo the applied settings')}</button>
      {/if}

      {#if setup === 'proxied'}
        <div class="cf-box">
          <label class="cf-radio">
            <input id="cf-only-via" name="cf_only_via" type="checkbox" checked={cfg.only_via_cloudflare} disabled={busy !== '' || (!cfg.only_via_cloudflare && !check?.can_enable_only)} onchange={(e) => patchCheckbox(e.currentTarget, { only_via_cloudflare: e.currentTarget.checked }, 'Saved.')} />
            <span><strong>{t('Only accept visitors that come through Cloudflare')}</strong> — {t('Requests from anywhere else are refused, except straight from your home network.')}</span>
          </label>
          {#if !cfg.only_via_cloudflare && !check?.can_enable_only}<p class="cf-note">{t('To avoid locking yourself out, this can only be turned on while you are looking at this page through Cloudflare, or on the computer Vibarr runs on.')}</p>{/if}
          <p class="cf-note">{fmt(LINE_TEXT.ranges_info, { count: status.ranges.v4_count + status.ranges.v6_count, updated: status.ranges.updated })}
            <button type="button" class="v-btn-ghost cf-mini" disabled={busy !== ''} onclick={refreshRanges}>{t('Refresh address list')}</button></p>
        </div>
      {/if}
      {@render nav(2, 4, "Add Cloudflare's sign-in screen (strongest)", false)}

    {:else}
      <h4>{t("Cloudflare's sign-in screen")}</h4>
      <p class="cf-sub">{t('Visitors first sign in at Cloudflare (for example with a code sent to their e-mail). Vibarr then verifies on every request that the visitor really passed that sign-in.')}</p>
      <ol class="cf-ol">
        <li>{t('In the Cloudflare dashboard open Zero Trust > Access controls > Applications, select "Create new application" > "Self-hosted", add your public address as public hostname, add an Allow policy with the e-mail addresses that may enter, and create it.')}
          {@render copyRow(t('Public hostname'), host, 'ahost')}
        </li>
        <li>{t('Open your public address in a new tab. Cloudflare now asks you to sign in. Then come back to this page there.')}</li>
        <li>{t('Enter two values. Team name: Zero Trust > Settings. Audience tag: edit the application > Additional settings > Application Audience (AUD) Tag.')}</li>
      </ol>
      {#if check?.token?.detected_team && (teamClean !== check.token.detected_team || audClean !== check.token.detected_audience)}
        <button type="button" class="v-btn" onclick={useDetected}>{fmt('Use the values Vibarr found in your sign-in (team "{team}")', { team: check.token.detected_team })}</button>
      {/if}
      <div class="cf-grid">
        <div class="v-field">
          <label class="v-field-label" for="cf-team">{t('Team name')}</label>
          <input id="cf-team" name="cf_team" class="v-input" type="text" autocomplete="off" spellcheck="false" placeholder="myteam" bind:value={team} />
          <span class="v-field-hint" class:cf-bad={team && !teamOK}>{team && !teamOK ? t('Only the part before .cloudflareaccess.com') : teamOK ? `${teamClean}.cloudflareaccess.com` : t('You can paste the whole team address.')}</span>
        </div>
        <div class="v-field">
          <label class="v-field-label" for="cf-audience">{t('Application audience (AUD) tag')}</label>
          <input id="cf-audience" name="cf_audience" class="v-input" type="text" autocomplete="off" spellcheck="false" placeholder="64 characters: 0-9 and a-f" bind:value={audience} />
          <span class="v-field-hint" class:cf-bad={audience && !audOK}>{audience && !audOK ? fmt('That is {n} characters; the tag has 64 (digits and a-f).', { n: audClean.length }) : t('Spaces are removed for you.')}</span>
        </div>
      </div>
      <button type="button" class="v-btn-ghost" disabled={!teamOK || !audOK || busy !== ''} onclick={runCheck}><RefreshCw size={14} /> {t('Verify my sign-in')}</button>
      {#if check}
        <ul class="cf-lines">{#each check.lines.filter((l) => l.id === 'token' || l.id === 'path') as line (line.id)}{@render resultLine(line)}{/each}</ul>
      {/if}

      <div class="cf-box">
        <label class="cf-radio">
          <input id="cf-require" name="cf_require" type="checkbox" checked={cfg.require_access_token} disabled={busy !== '' || !teamOK || !audOK || (!cfg.require_access_token && !check?.can_enable_token)} onchange={(e) => saveAccess(e.currentTarget, e.currentTarget.checked)} />
          <span><strong>{t('Require the Cloudflare sign-in for visitors from outside')}</strong> — {t('Requests without a valid sign-in are refused before they reach the Vibarr login. Your home network keeps working as before.')}</span>
        </label>
        {#if !cfg.require_access_token && !check?.can_enable_token}<p class="cf-note">{t('To avoid locking yourself out, this can only be turned on once the line above is green, or on the computer Vibarr runs on.')}</p>{/if}
        <p class="cf-note">{fmt('Locked out anyway? Start Vibarr once with {env}=1 to switch these requirements off, fix the values, then remove it.', { env: status.disable_env })}</p>
      </div>

      {#if cfg.team_name}
        <div class="cf-box">
          <strong>{t('Apps and scripts')}</strong>
          <p class="cf-note">{t('Apps cannot use a sign-in screen. Either give the app a Cloudflare service token (Zero Trust > Access controls > Service credentials) with a "Service Auth" policy, or add a Bypass policy for the path /api/ and turn on the switch below. A Vibarr API key is required in both cases.')}</p>
          <label class="cf-radio">
            <input id="cf-api-keys" name="cf_api_keys" type="checkbox" checked={cfg.allow_api_keys} disabled={busy !== ''} onchange={(e) => patchCheckbox(e.currentTarget, { allow_api_keys: e.currentTarget.checked }, 'Saved.')} />
            <span>{t('Let requests to /api/ with a valid Vibarr API key through without the Cloudflare sign-in')}</span>
          </label>
        </div>

        <div class="cf-box">
          <label class="cf-radio">
            <input id="cf-identity" name="cf_identity" type="checkbox" checked={cfg.identity_login} disabled={busy !== ''} onchange={(e) => patchCheckbox(e.currentTarget, { identity_login: e.currentTarget.checked }, 'Saved.')} />
            <span><strong>{t('Sign people in with their Cloudflare identity')}</strong> — {t('Optional. A listed e-mail address enters as the chosen Vibarr account without the Vibarr password or 2FA. Addresses not listed get the normal Vibarr login. No account is ever created.')}</span>
          </label>
          {#each mapRows as row, i (i)}
            <div class="cf-map">
              <input id={'cf-map-email-' + i} name={'cf_map_email_' + i} class="v-input" type="email" autocomplete="off" placeholder="name@example.com" aria-label={t('E-mail address')} bind:value={row.email} />
              <select id={'cf-map-user-' + i} name={'cf_map_user_' + i} class="v-input" aria-label={t('Vibarr account')} bind:value={row.user_id}>
                {#each status.users.filter((u) => !u.disabled) as u (u.id)}<option value={u.id}>{u.username} ({t(roleLabel(u.role))})</option>{/each}
              </select>
              <button type="button" class="v-btn-ghost cf-mini" onclick={() => (mapRows = mapRows.filter((_, j) => j !== i))}>{t('Remove')}</button>
            </div>
          {/each}
          <div class="cf-nav">
            <button type="button" class="v-btn-ghost cf-mini" onclick={() => (mapRows = [...mapRows, { email: '', user_id: status.users.find((u) => !u.disabled && u.role !== 'owner')?.id ?? status.users[0]?.id }])}>{t('Add an e-mail address')}</button>
            <button type="button" class="v-btn cf-mini" disabled={busy !== ''} onclick={saveMap}>{t('Save addresses')}</button>
          </div>
        </div>
      {/if}
      {@render nav(3, null, '', false)}
    {/if}
  {/if}
</section>

<style>
  .cf-card { display: flex; flex-direction: column; gap: 12px; }
  .cf-card > button { align-self: flex-start; }
  .cf-top { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .cf-top h3 { margin: 0; font-size: 1.04rem; font-weight: 700; display: flex; align-items: center; gap: 7px; }
  h4 { margin: 0; font-size: 0.98rem; }
  .cf-sub, .cf-note { margin: 4px 0 0; font-size: 0.84rem; color: var(--muted); line-height: 1.5; }
  .cf-q { margin: 0; font-weight: 600; }
  .cf-step { margin: 0; font-size: 0.74rem; letter-spacing: 0.08em; text-transform: uppercase; color: var(--muted); }
  .cf-choices { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 10px; }
  .cf-choice { text-align: left; padding: 12px 14px; border-radius: 11px; border: 1px solid var(--stroke); background: var(--input-bg); color: var(--text); cursor: pointer; display: flex; flex-direction: column; gap: 4px; font: inherit; }
  .cf-choice.on, .cf-choice:hover { border-color: var(--indigo); }
  .cf-choice span { font-size: 0.82rem; color: var(--muted); line-height: 1.45; }
  .cf-choice em { font-style: normal; font-size: 0.7rem; padding: 1px 7px; border-radius: 999px; background: rgba(56, 189, 125, 0.16); color: #6ee7a8; margin-left: 4px; }
  .cf-ol { margin: 0; padding-left: 20px; display: flex; flex-direction: column; gap: 10px; font-size: 0.88rem; line-height: 1.5; }
  .cf-copy { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-top: 6px; }
  .cf-copy-label { font-size: 0.78rem; color: var(--muted); min-width: 92px; }
  .cf-copy code, .cf-code { background: #050c18; border: 1px solid var(--stroke); border-radius: 8px; padding: 5px 9px; font-size: 0.82rem; color: #cfe1ff; overflow-wrap: anywhere; }
  .cf-code { display: block; margin: 8px 0 6px; padding: 10px 12px; white-space: pre; overflow-x: auto; }
  .cf-mini { height: 30px; padding: 0 10px; font-size: 0.78rem; }
  .cf-lines, .cf-changes { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 7px; }
  .cf-changes { list-style: disc; padding-left: 18px; font-size: 0.84rem; margin: 6px 0; }
  .cf-line { display: flex; gap: 9px; align-items: flex-start; font-size: 0.86rem; line-height: 1.5; padding: 8px 10px; border-radius: 9px; border: 1px solid var(--stroke); }
  .cf-line :global(svg) { flex: none; margin-top: 3px; }
  .cf-line.ok { border-color: rgba(56, 189, 125, 0.4); color: #a7f3d0; }
  .cf-line.bad { border-color: rgba(239, 68, 68, 0.45); color: #fca5a5; }
  .cf-line.warn { border-color: rgba(229, 185, 85, 0.45); color: #fcd9a0; }
  .cf-line.info { color: var(--text-secondary); }
  .cf-box { border: 1px solid var(--stroke); border-radius: 11px; padding: 12px 14px; display: flex; flex-direction: column; gap: 8px; align-items: flex-start; }
  .cf-radio { display: flex; gap: 9px; align-items: flex-start; font-size: 0.86rem; line-height: 1.5; cursor: pointer; }
  .cf-radio input { margin-top: 4px; flex: none; }
  .cf-nav { display: flex; justify-content: space-between; gap: 10px; flex-wrap: wrap; width: 100%; }
  .cf-test { display: flex; flex-direction: column; gap: 8px; align-items: flex-start; }
  .cf-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; }
  .cf-map { display: grid; grid-template-columns: 1fr 1fr auto; gap: 8px; width: 100%; }
  .cf-open { text-decoration: none; align-self: flex-start; }
  .cf-bad { color: #fca5a5; }
  @media (max-width: 520px) {
    .cf-map { grid-template-columns: 1fr; }
    .cf-copy-label { min-width: 0; width: 100%; }
    .cf-nav .v-btn, .cf-nav .v-btn-ghost { flex: 1 1 auto; justify-content: center; }
  }
</style>
