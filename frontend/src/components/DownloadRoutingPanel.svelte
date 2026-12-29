<script>
  import { clientKindLabel } from './settings/downloadClients.js';
  import { t } from '../lib/i18n.svelte.js';
  import { ArrowUp, ArrowDown, Route } from '@lucide/svelte';

  let { downloadClients = [], onRefresh, onNotice } = $props();

  const PROTOCOLS = ['usenet', 'torrent'];
  const PROTOCOL_LABELS = { usenet: 'Usenet', torrent: 'Torrents' };
  const STATUS_LABELS = {
    paused: 'Paused',
    disk_full: 'Disk nearly full',
    at_limit: 'At its limit',
    unreachable: 'Not reachable',
    disabled: 'Switched off',
  };
  const REASONS = {
    only_client: '{name} gets the next download: it is the only client switched on.',
    first_available: '{name} gets the next download: it is the first client in the list that can take it right now.',
    ratio_turn: '{name} gets the next download: it is its turn among the clients sharing the top group.',
    last_resort: '{name} gets the next download as a last resort: no client is fully ready right now.',
    all_blocked: 'No client can take the next download right now.',
    no_client: 'No client is switched on, so new downloads wait in the queue.',
  };

  let preview = $state({});
  let busy = $state(false);
  let weightDraft = $state({});

  const clientKey = $derived(downloadClients.map((c) => `${c.id}:${c.enabled}:${c.kind}`).join(','));

  $effect(() => {
    clientKey;
    load();
  });

  function fill(text, values) {
    return text.replace(/\{(\w+)\}/g, (m, k) => (k in values ? String(values[k]) : m));
  }

  let loadSeq = 0;

  async function load() {
    const seq = ++loadSeq;
    try {
      const res = await fetch('/api/v1/download-clients/routing');
      if (seq !== loadSeq) return;
      if (res.ok) {
        const data = await res.json();
        if (seq !== loadSeq) return;
        preview = data;
        weightDraft = {};
      }
    } catch {
      if (seq === loadSeq) preview = {};
    }
  }

  const sections = $derived(
    PROTOCOLS.map((protocol) => {
      const p = preview[protocol];
      if (!p || !p.clients?.length) return null;
      const isBackup = (c) => c.kind === 'vibarr_usenet' && c.provider_role === 'backup';
      const groups = [];
      for (const c of p.clients.filter((c) => !isBackup(c))) {
        const last = groups[groups.length - 1];
        if (last && last[0].priority === c.priority) last.push(c);
        else groups.push([c]);
      }
      return { protocol, mode: p.mode, groups, backups: p.clients.filter(isBackup), next: p };
    }).filter(Boolean)
  );

  function draftWeight(c) {
    const n = Number(weightDraft[c.id] ?? c.weight);
    return Number.isInteger(n) && n >= 1 && n <= 100 ? n : c.weight;
  }

  function sharePct(group, c) {
    const live = group.filter((m) => m.enabled);
    if (!c.enabled || live.length === 0) return 0;
    const total = live.reduce((sum, m) => sum + draftWeight(m), 0);
    return Math.round((draftWeight(c) * 100) / total);
  }

  async function send(url, method, body) {
    try {
      const res = await fetch(url, { method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not save the routing change.'));
        return false;
      }
      return true;
    } catch {
      onNotice?.(t('Could not save the routing change.'));
      return false;
    }
  }

  async function runMutation(url, method, body) {
    if (busy) return false;
    busy = true;
    try {
      const ok = await send(url, method, body);
      if (ok) await onRefresh?.();
      await load();
      return ok;
    } finally {
      busy = false;
    }
  }

  async function setMode(protocol, mode, el = null, prevMode = '') {
    const ok = await runMutation('/api/v1/settings', 'PATCH', { [`${protocol}_routing_mode`]: mode });
    if (!ok && el) {
      el.checked = prevMode === mode;
      const group = el.closest('fieldset');
      if (group && prevMode) {
        const prevRadio = group.querySelector(`input[type="radio"][value="${prevMode}"]`);
        if (prevRadio instanceof HTMLInputElement) prevRadio.checked = true;
      }
    }
  }

  async function saveOrder(section, groups, backups) {
    const levels = [...groups.map((g) => g.map((c) => c.id)), ...backups.map((c) => [c.id])];
    await runMutation('/api/v1/download-clients/order', 'PUT', { protocol: section.protocol, levels });
  }

  function canMove(section, gi, ci, dir) {
    if (section.mode === 'ratio') {
      const alone = section.groups[gi].length === 1;
      return !alone || (gi + dir >= 0 && gi + dir < section.groups.length);
    }
    const flat = section.groups.flat();
    const at = flat.indexOf(section.groups[gi][ci]) + dir;
    return at >= 0 && at < flat.length;
  }

  function move(section, gi, ci, dir) {
    if (!canMove(section, gi, ci, dir)) return;
    const c = section.groups[gi][ci];
    let groups = section.groups.map((g) => [...g]);
    if (section.mode === 'ratio') {
      if (groups[gi].length === 1) {
        groups[gi + dir].push(c);
        groups.splice(gi, 1);
      } else {
        groups[gi] = groups[gi].filter((m) => m.id !== c.id);
        groups.splice(dir < 0 ? gi : gi + 1, 0, [c]);
      }
    } else {
      const flat = groups.flat();
      const at = flat.indexOf(c);
      [flat[at], flat[at + dir]] = [flat[at + dir], flat[at]];
      groups = flat.map((m) => [m]);
    }
    saveOrder(section, groups, section.backups);
  }

  function moveBackup(section, index, dir) {
    const backups = [...section.backups];
    const at = index + dir;
    if (at < 0 || at >= backups.length) return;
    [backups[index], backups[at]] = [backups[at], backups[index]];
    saveOrder(section, section.groups, backups);
  }

  async function patchClient(c, body, revertEl = null, prevVal = '') {
    const ok = await runMutation(`/api/v1/download-clients/${c.id}`, 'PATCH', body);
    if (!ok && revertEl) revertEl.value = String(prevVal);
  }

  function saveWeight(c, el = null) {
    const raw = String(weightDraft[c.id] ?? '').trim();
    const n = raw === '' ? NaN : Number(raw);
    if (!Number.isInteger(n) || n < 1 || n > 100) {
      onNotice?.(t('Weight must be a whole number from 1 to 100.'));
      weightDraft = { ...weightDraft, [c.id]: c.weight };
      if (el) el.value = String(c.weight);
      return;
    }
    if (n !== c.weight) patchClient(c, { weight: n }, el, c.weight);
  }

  function saveLimit(c, field, raw, el = null) {
    const trimmed = String(raw ?? '').trim();
    const n = trimmed === '' ? NaN : Number(trimmed);
    if (!Number.isInteger(n) || n < 0) {
      onNotice?.(t('Limits must be whole numbers; 0 means no limit.'));
      if (el) el.value = String(c[field]);
      return;
    }
    if (n !== c[field]) patchClient(c, { [field]: n }, el, c[field]);
  }
</script>

{#if sections.length > 0}
  <section class="v-card routing-card" aria-labelledby="routing-title">
    <div class="routing-head">
      <span class="routing-icon"><Route size={18} /></span>
      <div>
        <h3 id="routing-title">{t('Download routing')}</h3>
        <p class="routing-sub">{t('Choose which downloader gets each new download.')}</p>
      </div>
    </div>

    {#each sections as section (section.protocol)}
      <div class="routing-protocol">
        <h4>{t(PROTOCOL_LABELS[section.protocol])}</h4>

        <fieldset class="mode-set" disabled={busy}>
          <legend class="sr-only">{fill(t('Routing mode for {protocol}'), { protocol: t(PROTOCOL_LABELS[section.protocol]) })}</legend>
          <label class="mode-choice" class:on={section.mode === 'priority'} for={`route-mode-${section.protocol}-priority`}>
            <input type="radio" id={`route-mode-${section.protocol}-priority`} name={`route-mode-${section.protocol}`} value="priority" checked={section.mode === 'priority'} onchange={(e) => setMode(section.protocol, 'priority', e.currentTarget, section.mode)} />
            <span>
              <strong>{t('In order')}</strong>
              <small>{t(section.protocol === 'usenet'
                ? 'The first provider is asked first for every piece of a download. Pieces it does not have come from the next providers, and backup providers are asked last.'
                : 'Every download goes to the first client in the list. The next one is used only while the first cannot take it.')}</small>
            </span>
          </label>
          <label class="mode-choice" class:on={section.mode === 'ratio'} for={`route-mode-${section.protocol}-ratio`}>
            <input type="radio" id={`route-mode-${section.protocol}-ratio`} name={`route-mode-${section.protocol}`} value="ratio" checked={section.mode === 'ratio'} onchange={(e) => setMode(section.protocol, 'ratio', e.currentTarget, section.mode)} />
            <span>
              <strong>{t('Share by ratio')}</strong>
              <small>{t(section.protocol === 'usenet'
                ? 'Providers in the same group take turns being asked first, by weight. The others still fill in missing pieces; backup providers are asked last.'
                : 'Clients in the same group take turns by weight. A lower group is used only while the whole group above cannot take the download.')}</small>
            </span>
          </label>
        </fieldset>

        <ol class="route-groups" class:ratio={section.mode === 'ratio'}>
          {#each section.groups as group, gi (group.map((c) => c.id).join('-'))}
            <li class="route-group">
              {#if section.mode === 'ratio'}
                <span class="group-label">{fill(t('Group {n}'), { n: gi + 1 })}</span>
              {/if}
              {#each group as c, ci (c.id)}
                <div class="route-row" class:off={!c.enabled} class:next={c.is_next}>
                  <span class="route-pos tnum" aria-hidden="true">{section.mode === 'ratio' ? gi + 1 : section.groups.flat().indexOf(c) + 1}</span>
                  <div class="route-name">
                    <strong>{c.name}</strong>
                    <span class="route-tags">
                      <span class="v-pill" class:emerald={c.kind === 'vibarr_usenet'} class:cyan={c.kind !== 'vibarr_usenet'}>{t(clientKindLabel(c.kind))}</span>
                      {#if STATUS_LABELS[c.code]}
                        <span class="v-pill" class:coral={c.code === 'unreachable' || c.code === 'disk_full'} class:amber={c.code === 'paused' || c.code === 'at_limit'} title={c.detail}>{t(STATUS_LABELS[c.code])}</span>
                      {:else if c.enabled}
                        <span class="v-pill emerald">{t('Ready')}</span>
                      {/if}
                    </span>
                  </div>

                  {#if section.mode === 'ratio'}
                    <div class="route-weight">
                      <label for={`route-weight-${c.id}`}>{t('Weight')}</label>
                      <input id={`route-weight-${c.id}`} name={`route-weight-${c.id}`} class="v-input tnum" type="number" min="1" max="100" step="1" inputmode="numeric" value={weightDraft[c.id] ?? c.weight} disabled={busy} oninput={(e) => (weightDraft = { ...weightDraft, [c.id]: e.currentTarget.value })} onchange={(e) => saveWeight(c, e.currentTarget)} />
                      <span class="route-share tnum" aria-live="polite">{c.enabled ? fill(t('about {n}%'), { n: sharePct(group, c) }) : '—'}</span>
                    </div>
                  {/if}

                  {#if c.kind === 'vibarr_usenet'}
                    <div class="route-role">
                      <label for={`route-role-${c.id}`}>{t('Role')}</label>
                      <select id={`route-role-${c.id}`} name={`route-role-${c.id}`} class="v-input" value="primary" disabled={busy} onchange={(e) => patchClient(c, { provider_role: e.currentTarget.value }, e.currentTarget, 'primary')}>
                        <option value="primary">{t('Primary')}</option>
                        <option value="backup">{t('Backup')}</option>
                      </select>
                    </div>
                  {/if}

                  <div class="route-moves">
                    <button type="button" class="v-btn-ghost move-btn" aria-label={fill(t('Move {name} up'), { name: c.name })} title={fill(t('Move {name} up'), { name: c.name })} disabled={busy || !canMove(section, gi, ci, -1)} onclick={() => move(section, gi, ci, -1)}><ArrowUp size={15} /></button>
                    <button type="button" class="v-btn-ghost move-btn" aria-label={fill(t('Move {name} down'), { name: c.name })} title={fill(t('Move {name} down'), { name: c.name })} disabled={busy || !canMove(section, gi, ci, 1)} onclick={() => move(section, gi, ci, 1)}><ArrowDown size={15} /></button>
                  </div>

                  <details class="route-limits">
                    <summary>{t('Limits')}</summary>
                    <div class="limit-grid">
                      <label for={`route-max-active-${c.id}`}>{t('Downloads at once')}</label>
                      <input id={`route-max-active-${c.id}`} name={`route-max-active-${c.id}`} class="v-input tnum" type="number" min="0" max="1000" step="1" inputmode="numeric" value={c.max_active} disabled={busy} onchange={(e) => saveLimit(c, 'max_active', e.currentTarget.value, e.currentTarget)} />
                      <label for={`route-min-size-${c.id}`}>{t('Smallest download (GB)')}</label>
                      <input id={`route-min-size-${c.id}`} name={`route-min-size-${c.id}`} class="v-input tnum" type="number" min="0" max="100000" step="1" inputmode="numeric" value={c.min_size_gb} disabled={busy} onchange={(e) => saveLimit(c, 'min_size_gb', e.currentTarget.value, e.currentTarget)} />
                      <label for={`route-max-size-${c.id}`}>{t('Largest download (GB)')}</label>
                      <input id={`route-max-size-${c.id}`} name={`route-max-size-${c.id}`} class="v-input tnum" type="number" min="0" max="100000" step="1" inputmode="numeric" value={c.max_size_gb} disabled={busy} onchange={(e) => saveLimit(c, 'max_size_gb', e.currentTarget.value, e.currentTarget)} />
                    </div>
                    <p class="routing-hint">{t('0 means no limit. A client at its limit is used only when no other client is ready.')}</p>
                  </details>
                </div>
              {/each}
            </li>
          {/each}
        </ol>

        {#if section.mode === 'ratio'}
          <p class="routing-hint">{t('Move a client up or down to put it in another group or in a group of its own. Shares count downloads, not gigabytes.')}</p>
        {/if}

        {#if section.backups.length > 0}
          <div class="backup-block">
            <h5>{t('Backup providers')}</h5>
            <p class="routing-hint">{t('Asked only for articles the primary providers do not have, in this order.')}</p>
            {#each section.backups as c, bi (c.id)}
              <div class="route-row" class:off={!c.enabled}>
                <span class="route-pos tnum" aria-hidden="true">{bi + 1}</span>
                <div class="route-name">
                  <strong>{c.name}</strong>
                  <span class="route-tags">
                    <span class="v-pill">{t('Backup')}</span>
                    {#if !c.enabled}<span class="v-pill">{t('Switched off')}</span>{/if}
                  </span>
                </div>
                <div class="route-role">
                  <label for={`route-role-${c.id}`}>{t('Role')}</label>
                  <select id={`route-role-${c.id}`} name={`route-role-${c.id}`} class="v-input" value="backup" disabled={busy} onchange={(e) => patchClient(c, { provider_role: e.currentTarget.value }, e.currentTarget, 'backup')}>
                    <option value="primary">{t('Primary')}</option>
                    <option value="backup">{t('Backup')}</option>
                  </select>
                </div>
                <div class="route-moves">
                  <button type="button" class="v-btn-ghost move-btn" aria-label={fill(t('Move {name} up'), { name: c.name })} title={fill(t('Move {name} up'), { name: c.name })} disabled={busy || bi === 0} onclick={() => moveBackup(section, bi, -1)}><ArrowUp size={15} /></button>
                  <button type="button" class="v-btn-ghost move-btn" aria-label={fill(t('Move {name} down'), { name: c.name })} title={fill(t('Move {name} down'), { name: c.name })} disabled={busy || bi === section.backups.length - 1} onclick={() => moveBackup(section, bi, 1)}><ArrowDown size={15} /></button>
                </div>
              </div>
            {/each}
          </div>
        {/if}

        <p class="route-next" role="status">
          <span class="route-next-label">{t('Next download')}</span>
          {fill(t(REASONS[section.next.reason_code] || REASONS.no_client), { name: section.next.next_name })}
        </p>
      </div>
    {/each}
  </section>
{/if}

<style>
  .routing-card { display: flex; flex-direction: column; gap: 18px; }
  .routing-head { display: flex; align-items: flex-start; gap: 12px; }
  .routing-head h3 { margin: 0; }
  .routing-icon {
    width: 36px; height: 36px; border-radius: 10px; display: grid; place-items: center; flex-shrink: 0;
    background: var(--cyan-soft); color: var(--cyan-text);
  }
  .routing-sub, .routing-hint { margin: 2px 0 0; font-size: 0.82rem; color: var(--muted); line-height: 1.45; }
  .routing-protocol { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
  .routing-protocol + .routing-protocol { border-top: 1px solid var(--stroke); padding-top: 18px; }
  .routing-protocol h4 { margin: 0; font-size: 0.95rem; }
  .routing-protocol h5 { margin: 0; font-size: 0.85rem; }

  .mode-set { border: 0; padding: 0; margin: 0; display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; min-width: 0; }
  .mode-choice {
    display: flex; gap: 10px; align-items: flex-start; padding: 12px 14px; border-radius: 11px; cursor: pointer;
    background: var(--canvas); border: 1px solid var(--stroke); min-width: 0;
  }
  .mode-choice.on { border-color: var(--stroke-strong); box-shadow: inset 0 0 0 1px var(--stroke-strong); }
  .mode-choice input { margin-top: 3px; flex-shrink: 0; }
  .mode-choice strong { display: block; font-size: 0.9rem; }
  .mode-choice small { display: block; margin-top: 3px; font-size: 0.78rem; color: var(--muted); line-height: 1.4; }

  .route-groups { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 9px; }
  .route-group { display: flex; flex-direction: column; gap: 7px; min-width: 0; }
  .route-groups.ratio .route-group { padding: 10px; border-radius: 12px; border: 1px dashed var(--stroke-strong); }
  .group-label { font-size: 0.72rem; font-weight: 700; letter-spacing: 0.06em; text-transform: uppercase; color: var(--muted); }

  .route-row {
    display: flex; flex-wrap: wrap; align-items: center; gap: 10px 12px; padding: 10px 12px; border-radius: 11px;
    background: var(--canvas); border: 1px solid var(--stroke); min-width: 0;
  }
  .route-row.off { opacity: 0.6; }
  .route-row.next { border-color: var(--stroke-strong); }
  .route-pos {
    width: 26px; height: 26px; border-radius: 8px; display: grid; place-items: center; flex-shrink: 0;
    font-size: 0.8rem; font-weight: 700; background: var(--indigo-soft); color: var(--indigo-text);
  }
  .route-name { flex: 1 1 150px; min-width: 0; }
  .route-name strong { display: block; overflow-wrap: anywhere; }
  .route-tags { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 4px; }
  .route-weight, .route-role { display: flex; align-items: center; gap: 8px; font-size: 0.8rem; color: var(--muted); }
  .route-weight input { width: 72px; }
  .route-role select { width: auto; min-width: 104px; }
  .route-share { min-width: 76px; color: var(--text); font-weight: 600; }
  .route-moves { display: flex; gap: 6px; margin-left: auto; }
  .move-btn { width: 36px; height: 36px; padding: 0; display: grid; place-items: center; }
  .route-limits { flex: 1 1 100%; font-size: 0.8rem; color: var(--muted); }
  .route-limits summary { cursor: pointer; width: fit-content; }
  .limit-grid { display: grid; grid-template-columns: minmax(0, 1fr) 96px; gap: 8px 12px; align-items: center; margin-top: 10px; max-width: 420px; }

  .backup-block { display: flex; flex-direction: column; gap: 7px; }
  .route-next {
    margin: 0; padding: 11px 14px; border-radius: 11px; font-size: 0.86rem; line-height: 1.45;
    background: var(--emerald-soft); border: 1px solid rgba(34, 197, 94, 0.3);
  }
  .route-next-label { display: block; font-size: 0.72rem; font-weight: 700; letter-spacing: 0.06em; text-transform: uppercase; color: var(--emerald-text); }
  .sr-only { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0 0 0 0); white-space: nowrap; }

  @media (max-width: 560px) {
    .mode-set { grid-template-columns: minmax(0, 1fr); }
    .route-moves { margin-left: 0; }
  }
</style>
