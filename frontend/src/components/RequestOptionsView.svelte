<script>
  import { onMount } from 'svelte';
  import { ArrowLeft, SlidersHorizontal, ShieldCheck, Save, Ban, Users, Plus, Trash2, Tv } from '@lucide/svelte';
  import NumericSelect from './NumericSelect.svelte';
  import { apiGet, apiPatch, apiErrorMessage } from '../lib/api/client.js';
  import { t } from '../lib/i18n.svelte.js';
  import { registerUnsaved } from '../lib/unsavedGuard.js';

  const defaultQuotaOptions = $derived([
    { value: 0, label: t('Unlimited (No weekly cap)') },
    { value: 3, label: `3 ${t('requests / week')}` },
    { value: 5, label: `5 ${t('requests / week')} (${t('Recommended')})` },
    { value: 10, label: `10 ${t('requests / week')}` },
    { value: 20, label: `20 ${t('requests / week')}` },
    { value: 50, label: `50 ${t('requests / week')}` },
  ]);

  let { profiles = [], requestsForMembers = false, onToggleMemberRequests, onBack, onOpenBlacklist, onNotice } = $props();

  let memberRequestsOn = $state(false);
  let togglingMembers = $state(false);
  $effect(() => { memberRequestsOn = Boolean(requestsForMembers); });

  async function toggleMemberRequests(nextVal) {
    if (togglingMembers) return;
    const prev = memberRequestsOn;
    memberRequestsOn = Boolean(nextVal);
    togglingMembers = true;
    errMsg = '';
    try {
      const updated = await apiPatch('/api/v1/settings', { requests_for_members: Boolean(nextVal) });
      memberRequestsOn = updated.requests_for_members === true;
      onToggleMemberRequests?.(updated);
      onNotice?.(memberRequestsOn
        ? t('Non-admin & household requests enabled — Users, Approval Queue, and Member Quotas are now visible.')
        : t('Admin-only mode enabled — options for other users are now hidden.'));
    } catch (e) {
      memberRequestsOn = prev;
      errMsg = apiErrorMessage(e, t('Could not update non-admin request setting.'));
    } finally {
      togglingMembers = false;
    }
  }

  let saved = $state(null);
  let draft = $state(null);
  let saving = $state(false);
  let errMsg = $state('');
  let loadError = $state('');

  const dirty = $derived.by(() => {
    if (!saved || !draft) return false;
    return (
      Number(draft.default_weekly_quota) !== Number(saved.default_weekly_quota) ||
      Boolean(draft.auto_approve_members) !== Boolean(saved.auto_approve_members) ||
      draft.default_movie_profile !== saved.default_movie_profile ||
      Boolean(draft.add_4k_slot_on_approve) !== Boolean(saved.add_4k_slot_on_approve) ||
      Boolean(draft.auto_add_on_approve) !== Boolean(saved.auto_add_on_approve) ||
      Boolean(draft.allow_tv_all_seasons) !== Boolean(saved.allow_tv_all_seasons) ||
      Boolean(draft.allow_tv_seasons) !== Boolean(saved.allow_tv_seasons) ||
      Boolean(draft.allow_tv_episodes) !== Boolean(saved.allow_tv_episodes) ||
      JSON.stringify(draft.override_rules || []) !== JSON.stringify(saved.override_rules || [])
    );
  });

  let ruleSeq = 0;

  function addOverrideRule() {
    if (!draft) return;
    const cur = Array.isArray(draft.override_rules) ? [...draft.override_rules] : [];
    if (cur.length >= 20) return;
    cur.push({
      id: `rule_${Date.now()}_${++ruleSeq}`,
      name: `Rule ${cur.length + 1}`,
      enabled: true,
      media_type: 'movie',
      role: 'member',
      auto_approve: true,
      profile_id: '',
    });
    draft = { ...draft, override_rules: cur };
  }

  function removeOverrideRule(idx) {
    if (!draft) return;
    const cur = (draft.override_rules || []).filter((_, i) => i !== idx);
    draft = { ...draft, override_rules: cur };
  }

  const isAlready4K = $derived(draft?.default_movie_profile === '2160p-dv-remux');
  const tvScopeCount = $derived(
    (draft?.allow_tv_all_seasons ? 1 : 0) +
    (draft?.allow_tv_seasons ? 1 : 0) +
    (draft?.allow_tv_episodes ? 1 : 0)
  );

  function normalizeOverrideRules(rules) {
    if (!Array.isArray(rules)) return [];
    return rules.map((r) => ({ ...r, profile_id: r?.profile_id ?? '' }));
  }

  async function loadOptions() {
    loadError = '';
    try {
      const data = await apiGet('/api/v1/requests/options');
      data.override_rules = normalizeOverrideRules(data.override_rules);
      saved = JSON.parse(JSON.stringify(data));
      draft = JSON.parse(JSON.stringify(data));
    } catch (e) {
      loadError = apiErrorMessage(e, t('Failed to load request options.'));
    }
  }

  async function saveOptions(e) {
    e.preventDefault();
    if (!draft || !saved || !dirty || saving) return;
    errMsg = '';
    saving = true;
    const patch = {};
    if (Number(draft.default_weekly_quota) !== Number(saved.default_weekly_quota)) {
      patch.default_weekly_quota = Number(draft.default_weekly_quota);
    }
    if (Boolean(draft.auto_approve_members) !== Boolean(saved.auto_approve_members)) {
      patch.auto_approve_members = Boolean(draft.auto_approve_members);
    }
    if (draft.default_movie_profile !== saved.default_movie_profile) {
      patch.default_movie_profile = draft.default_movie_profile;
    }
    if (Boolean(draft.add_4k_slot_on_approve) !== Boolean(saved.add_4k_slot_on_approve)) {
      patch.add_4k_slot_on_approve = Boolean(draft.add_4k_slot_on_approve);
    }
    if (Boolean(draft.auto_add_on_approve) !== Boolean(saved.auto_add_on_approve)) {
      patch.auto_add_on_approve = Boolean(draft.auto_add_on_approve);
    }
    if (Boolean(draft.allow_tv_all_seasons) !== Boolean(saved.allow_tv_all_seasons)) {
      patch.allow_tv_all_seasons = Boolean(draft.allow_tv_all_seasons);
    }
    if (Boolean(draft.allow_tv_seasons) !== Boolean(saved.allow_tv_seasons)) {
      patch.allow_tv_seasons = Boolean(draft.allow_tv_seasons);
    }
    if (Boolean(draft.allow_tv_episodes) !== Boolean(saved.allow_tv_episodes)) {
      patch.allow_tv_episodes = Boolean(draft.allow_tv_episodes);
    }
    if (JSON.stringify(draft.override_rules || []) !== JSON.stringify(saved.override_rules || [])) {
      patch.override_rules = draft.override_rules || [];
    }

    try {
      const data = await apiPatch('/api/v1/requests/options', patch);
      data.override_rules = normalizeOverrideRules(data.override_rules);
      saved = JSON.parse(JSON.stringify(data));
      draft = JSON.parse(JSON.stringify(data));
      onNotice?.(t('Household Request Options saved.'));
    } catch (ex) {
      errMsg = apiErrorMessage(ex, t('Failed to save request options.'));
    } finally {
      saving = false;
    }
  }

  onMount(() => {
    loadOptions();
    return registerUnsaved(() => dirty);
  });
</script>

<div class="ro-wrap">
  <div class="crumb-bar">
    <div class="crumb-left">
      <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> {t('Back')}</button>
      <span class="crumb-path"><SlidersHorizontal size={14} class="c-ic" /> {t('Settings')} <span class="c-sep">›</span> <strong>{t('Request Options')}</strong></span>
    </div>
  </div>

  {#if loadError && !draft}
    <div class="v-card ro-err-card" role="alert">
      <span>{t(loadError)}</span>
      <button type="button" class="v-btn-ghost" onclick={loadOptions}>{t('Retry')}</button>
    </div>
  {:else if draft}
    <form class="ro-stack" onsubmit={saveOptions}>
      <!-- Master Switch: Non-Admin / Household Requests (always visible at top for 1-click toggling) -->
      <section class="v-card member-gate-card" class:gate-on={memberRequestsOn}>
        <div class="gate-row">
          <div class="guard-left">
            <Users size={18} class="c-ic" />
            <div>
              <strong>{t('Allow Requests for Non-Admin Users')}</strong>
              <span>{t(memberRequestsOn
                ? 'Household members & invited accounts can sign in and request movies or TV shows with weekly quotas, approvals, and Child-Safe profiles.'
                : 'Admin-only mode is active — Household Users, Invites, Approval Queue, Weekly Quotas, and Global Blacklist are hidden.'
              )}</span>
            </div>
          </div>
          <label class="ro-switch-wrap">
            <span class="v-pill" class:emerald={memberRequestsOn} class:cyan={!memberRequestsOn}>
              {t(memberRequestsOn ? 'Household Enabled' : 'Admin Only')}
            </span>
            <input
              id="reqopt-requests-for-members"
              name="requests_for_members"
              type="checkbox"
              role="switch"
              class="ro-switch"
              checked={memberRequestsOn}
              disabled={togglingMembers}
              onchange={(e) => toggleMemberRequests(e.currentTarget.checked)}
            />
          </label>
        </div>
      </section>

      {#if memberRequestsOn}
      <section class="v-card">
        <div class="card-top">
          <div>
            <h3>{t('Household Quotas & Auto-Approval')}</h3>
            <p class="sub">{t('Control default request quotas for new accounts and automatic approval policy for adult household members.')}</p>
          </div>
        </div>

        <div class="ro-grid">
          <div class="v-field">
            <label class="v-field-label" for="reqopt-default-weekly-quota">{t('Default Weekly Request Quota (New Users)')}</label>
            <NumericSelect
              id="reqopt-default-weekly-quota"
              name="default_weekly_quota"
              bind:value={draft.default_weekly_quota}
              options={defaultQuotaOptions}
              min={0}
              max={100}
              unit={t('/ wk')}
            />
            <span class="hint">{t('0 = unlimited · applies to newly created users only; existing user quotas stay unchanged.')}</span>
          </div>

          <label class="sw-card">
            <input
              id="reqopt-auto-approve-members"
              name="auto_approve_members"
              type="checkbox"
              bind:checked={draft.auto_approve_members}
            />
            <div>
              <strong>{t('Auto-Approve Household Members')}</strong>
              <span>{t('Member requests approve immediately and emit')} <code>request.approved</code>. <strong>{t('Child accounts are never auto-approved.')}</strong></span>
            </div>
          </label>
        </div>
      </section>
      {/if}

      <section class="v-card">
        <div class="card-top">
          <div>
            <h3>{t(memberRequestsOn ? 'Approved-Request Library & Quality Slots' : 'Request Quality & Library Defaults')}</h3>
            <p class="sub">{t(memberRequestsOn ? 'Choose how approved movie requests are added to your library (separate from manual-add defaults).' : 'Choose which quality slots are created when you quick-request a title from Discover or Home.')}</p>
          </div>
        </div>

        <div class="ro-grid">
          <label class="v-field">
            <span class="v-field-label">{t('Approved-Request Movie Quality Profile')}</span>
            <select
              id="reqopt-default-movie-profile"
              name="default_movie_profile"
              class="v-input"
              bind:value={draft.default_movie_profile}
            >
              {#if profiles.length > 0}
                {#each profiles as p (p.id)}
                  <option value={p.id}>{p.name} ({p.id})</option>
                {/each}
              {:else}
                <option value="any">{t('No Profile (Best Available)')} (any)</option>
                <option value="1080p-direct">{t('1080p Direct-Play (1080p-direct)')}</option>
                <option value="2160p-dv-remux">{t('4K Dolby Vision Remux (2160p-dv-remux)')}</option>
                <option value="4k-web-compact">{t('4K Compact WEB (4k-web-compact)')}</option>
              {/if}
            </select>
            <span class="hint">{t('Primary quality slot created when a movie request is approved.')}</span>
          </label>

          <div class="sw-col">
            <label class="sw-card">
              <input
                id="reqopt-auto-add"
                name="auto_add_on_approve"
                type="checkbox"
                bind:checked={draft.auto_add_on_approve}
              />
              <div>
                <strong>{t('Auto-Add Approved Requests to Library')}</strong>
                <span>{t('Approved titles are added to your library right away.')}</span>
              </div>
            </label>

            <label class="sw-card" class:disabled={isAlready4K || !draft.auto_add_on_approve}>
              <input
                id="reqopt-add-4k-slot"
                name="add_4k_slot_on_approve"
                type="checkbox"
                bind:checked={draft.add_4k_slot_on_approve}
                disabled={isAlready4K || !draft.auto_add_on_approve}
              />
              <div>
                <strong>{t('Also Add 4K DV Remux Slot on Approval')}</strong>
                <span>{t(isAlready4K ? 'Primary profile is already 4K DV Remux.' : 'Creates a second 2160p DV Remux slot alongside your primary slot.')}</span>
              </div>
            </label>
          </div>
        </div>
      </section>

      <section class="v-card">
        <div class="card-top">
          <div>
            <h3><Tv size={15} style="vertical-align:-2px; margin-right:6px;" />{t('TV Show Request Scopes')}</h3>
            <p class="sub">{t('Choose whether users can request entire shows (default), specific seasons, or single episodes. At least one option must stay enabled.')}</p>
          </div>
        </div>
        <div class="sw-col">
          <label class="sw-card" class:disabled={draft.allow_tv_all_seasons && tvScopeCount <= 1}>
            <input id="reqopt-tv-all" name="allow_tv_all_seasons" type="checkbox" bind:checked={draft.allow_tv_all_seasons} disabled={draft.allow_tv_all_seasons && tvScopeCount <= 1} />
            <div>
              <strong>{t('Allow Entire Show Requests (Default)')}</strong>
              <span>{t('Users can request all seasons of a TV series with one click.')}</span>
            </div>
          </label>
          <label class="sw-card" class:disabled={draft.allow_tv_seasons && tvScopeCount <= 1}>
            <input id="reqopt-tv-seasons" name="allow_tv_seasons" type="checkbox" bind:checked={draft.allow_tv_seasons} disabled={draft.allow_tv_seasons && tvScopeCount <= 1} />
            <div>
              <strong>{t('Allow Selecting Specific Seasons')}</strong>
              <span>{t('Users can pick individual seasons (e.g. Season 1 & Season 2) instead of the entire show.')}</span>
            </div>
          </label>
          <label class="sw-card" class:disabled={draft.allow_tv_episodes && tvScopeCount <= 1}>
            <input id="reqopt-tv-episodes" name="allow_tv_episodes" type="checkbox" bind:checked={draft.allow_tv_episodes} disabled={draft.allow_tv_episodes && tvScopeCount <= 1} />
            <div>
              <strong>{t('Allow Selecting Single Episodes')}</strong>
              <span>{t('Users can request individual episodes without downloading full season packs.')}</span>
            </div>
          </label>
        </div>
      </section>

      <section class="v-card">
        <div class="card-top" style="display:flex; justify-content:space-between; align-items:center; gap:10px; flex-wrap:wrap;">
          <div>
            <h3>{t('Conditional Request Override Rules')}</h3>
            <p class="sub">{t('First matching enabled rule overrides approval or quality profile for incoming requests. Child-Safe profiles never auto-approve.')}</p>
          </div>
          <button type="button" class="v-btn-ghost sm-b" onclick={addOverrideRule} disabled={(draft.override_rules || []).length >= 20}>
            <Plus size={14} /> {t('Add Override Rule')}
          </button>
        </div>
        {#if (draft.override_rules || []).length === 0}
          <p class="hint" style="margin-top:8px;">{t('No override rules configured. Requests follow the default settings above.')}</p>
        {:else}
          <div class="sw-col" style="margin-top:10px;">
            {#each draft.override_rules as rule, idx (rule.id || idx)}
              <div class="sw-card" style="flex-direction:column; align-items:stretch; gap:8px;">
                <div style="display:flex; gap:8px; align-items:center; flex-wrap:wrap;">
                  <input id="ov-en-{idx}" name="ov_en_{idx}" type="checkbox" bind:checked={rule.enabled} aria-label={t('Enable rule')} />
                  <input id="ov-name-{idx}" name="ov_name_{idx}" class="v-input" type="text" maxlength="80" style="flex:1; min-width:160px;" bind:value={rule.name} placeholder={t('Rule name')} />
                  <select id="ov-mt-{idx}" name="ov_mt_{idx}" class="v-input" style="width:120px;" aria-label={t('Media Type')} bind:value={rule.media_type}>
                    <option value="any">{t('Any Media')}</option>
                    <option value="movie">{t('Movies')}</option>
                    <option value="tv">{t('TV Shows')}</option>
                  </select>
                  <select id="ov-role-{idx}" name="ov_role_{idx}" class="v-input" style="width:120px;" aria-label={t('Role')} bind:value={rule.role}>
                    <option value="any">{t('Any Role')}</option>
                    <option value="member">{t('Members')}</option>
                    <option value="owner">{t('Owners')}</option>
                  </select>
                  <select id="ov-prof-{idx}" name="ov_prof_{idx}" class="v-input" style="width:170px;" aria-label={t('Quality Profile')} bind:value={rule.profile_id}>
                    <option value="">{t('Keep Default Profile')}</option>
                    {#each profiles as p (p.id)}
                      <option value={p.id}>{p.name}</option>
                    {/each}
                  </select>
                  <label style="display:inline-flex; align-items:center; gap:5px; font-size:0.78rem;">
                    <input id="ov-auto-{idx}" name="ov_auto_{idx}" type="checkbox" checked={rule.auto_approve === true} onchange={(e) => { rule.auto_approve = e.currentTarget.checked; }} />
                    <span>{t('Auto-Approve')}</span>
                  </label>
                  <button type="button" class="v-btn-danger xs-b" aria-label={t('Remove rule')} onclick={() => removeOverrideRule(idx)}>
                    <Trash2 size={13} />
                  </button>
                </div>
              </div>
            {/each}
          </div>
        {/if}
      </section>

      {#if memberRequestsOn}
      <section class="v-card guard-row">
        <div class="guard-left">
          <ShieldCheck size={18} class="ok-ic" />
          <div>
            <strong>{t('Global Blacklist Enforcement')}</strong>
            <span>{t('Titles on the Global Blacklist are always blocked from requests for all household roles.')}</span>
          </div>
        </div>
        <div class="guard-right">
          <span class="v-pill emerald">{t('Always Enforced')}</span>
          {#if onOpenBlacklist}
            <button type="button" class="v-btn-ghost sm-b" onclick={onOpenBlacklist}><Ban size={13} /> {t('Manage Hidden Titles')}</button>
          {/if}
        </div>
      </section>
      {/if}

      {#if errMsg}
        <div class="err-strip" role="alert">{t(errMsg)}</div>
      {/if}

      <div class="ro-foot">
        <button type="submit" class="v-btn" disabled={!dirty || saving}>
          <Save size={15} /> {t(saving ? 'Saving…' : dirty ? 'Save Request Options' : 'Saved')}
        </button>
      </div>
    </form>
  {/if}
</div>

<style>
  .ro-wrap { width: 100%; display: flex; flex-direction: column; gap: 16px; }
  :global(.ok-ic) { color: #22c55e; flex-shrink: 0; }

  .ro-stack { display: flex; flex-direction: column; gap: 16px; }
  .card-top { margin-bottom: 14px; }
  .card-top h3 { margin: 0; font-size: 0.96rem; }
  .sub { margin: 4px 0 0; font-size: 0.8rem; color: var(--muted); }
  .ro-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; align-items: start; }
  @media (max-width: 760px) { .ro-grid { grid-template-columns: 1fr; } }
  .hint { font-size: 0.75rem; color: var(--muted); margin-top: 4px; display: block; }

  .sw-col { display: flex; flex-direction: column; gap: 10px; }
  .sw-card {
    display: flex; align-items: flex-start; gap: 11px; padding: 12px 14px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid var(--stroke); cursor: pointer;
  }
  .sw-card.disabled { opacity: 0.55; cursor: not-allowed; }
  .sw-card input { margin-top: 3px; width: 16px; height: 16px; accent-color: #6366f1; flex-shrink: 0; }
  .sw-card strong { display: block; font-size: 0.84rem; color: var(--text); }
  .sw-card span { display: block; font-size: 0.76rem; color: var(--muted); margin-top: 2px; line-height: 1.4; }

  .guard-row { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; }
  .guard-left { display: flex; align-items: center; gap: 11px; }
  .guard-left strong { display: block; font-size: 0.86rem; }
  .guard-left span { font-size: 0.77rem; color: var(--muted); }
  .guard-right { display: flex; align-items: center; gap: 10px; }

  .err-strip { padding: 10px 12px; border-radius: 9px; background: rgba(239, 68, 68, 0.14); border: 1px solid rgba(239, 68, 68, 0.35); color: #fca5a5; font-size: 0.8rem; }
  .ro-foot { display: flex; justify-content: flex-end; }
  .member-gate-card.gate-on { border-color: rgba(34, 197, 94, 0.35); background: rgba(16, 185, 129, 0.06); }
  .gate-row { display: flex; justify-content: space-between; align-items: center; gap: 14px; flex-wrap: wrap; }
  .ro-switch-wrap { display: inline-flex; align-items: center; gap: 10px; cursor: pointer; flex-shrink: 0; }
  .ro-switch {
    appearance: none; -webkit-appearance: none; position: relative; cursor: pointer;
    width: 42px; height: 24px; margin: 0; border-radius: 999px;
    background: rgba(71, 85, 105, 0.7); transition: background 0.18s ease;
  }
  .ro-switch::after {
    content: ''; position: absolute; top: 3px; left: 3px; width: 18px; height: 18px; border-radius: 50%;
    background: #e2e8f0; transition: transform 0.18s ease;
  }
  .ro-switch:checked { background: #22c55e; }
  .ro-switch:checked::after { transform: translateX(18px); background: #fff; }
</style>
