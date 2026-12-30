<script module>
  export function toProfile(p) {
    return {
      id: Number(p.id ?? p.user_id),
      username: String(p.username || ''),
      role: String(p.role || 'member'),
      requiresPin: Boolean(p.requires_pin ?? p.has_pin),
      requiresFullLogin: Boolean(p.requires_full_login),
    };
  }

  /** What tapping a profile does: 'password' profiles have no PIN, so a PIN pad could never open them. */
  export function tileAction(profile) {
    if (profile.requiresFullLogin) return 'password';
    return profile.requiresPin ? 'pin' : 'switch';
  }

  export function refusedForPin(answer) {
    return answer?.code === 'invalid_pin';
  }
</script>

<script>
  import { Users, Lock, KeyRound, ShieldCheck, Check, X, Delete, ArrowLeft, Smartphone, Trash2 } from '@lucide/svelte';
  import { t, roleLabel, tf } from '../lib/i18n.svelte.js';
  import { confirmAction } from '../lib/stores/confirm.svelte.js';
  import { portal } from '../lib/portal.js';

  let {
    open = false,
    currentUser = null,
    isOwner = false,
    onSwitched = null,
    onClose = null,
    onNotice = null,
  } = $props();

  let loading = $state(false);
  let enrolled = $state(false);
  let profiles = $state([]);
  let loadErr = $state('');

  // PIN prompt state when tapping a protected profile
  let pinTarget = $state(null);
  let switchPin = $state('');
  let switching = $state(false);
  let switchError = $state('');

  // Personal PIN management for signed-in user
  let showPinSettings = $state(false);
  let newPersonalPin = $state('');
  let pinCurrentPassword = $state('');
  let needsPasswordForPin = $state(false);
  let savingPin = $state(false);
  let pinMsg = $state('');
  let pinErr = $state('');

  // Owner browser enrollment state
  let enrolling = $state(false);

  const DIGITS = ['1', '2', '3', '4', '5', '6', '7', '8', '9', 'clear', '0', 'back'];

  async function fetchProfiles() {
    loading = true;
    loadErr = '';
    try {
      const res = await fetch('/api/v1/auth/household/profiles', { cache: 'no-store' });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        enrolled = Boolean(d.enrolled);
        const list = Array.isArray(d.profiles) ? d.profiles : [];
        profiles = list.map(toProfile);
      } else {
        enrolled = false;
        profiles = [];
      }
    } catch {
      loadErr = t('Unable to load household profiles.');
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    if (!open) return;
    pinTarget = null;
    switchPin = '';
    switchError = '';
    showPinSettings = false;
    newPersonalPin = '';
    pinCurrentPassword = '';
    needsPasswordForPin = false;
    pinMsg = '';
    pinErr = '';
    fetchProfiles();
  });

  async function executeSwitch(profile, pinCode = '') {
    if (switching) return;
    switching = true;
    switchError = '';
    try {
      const res = await fetch('/api/v1/auth/household/switch', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ user_id: profile.id, pin: pinCode }),
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        if (refusedForPin(d)) {
          pinTarget = profile;
        }
        switchError = t(d.detail || 'Incorrect PIN or unable to switch profile.');
        return;
      }
      onNotice?.(tf('Switched to {name}.', { name: profile.username }));
      await onSwitched?.();
      onClose?.();
    } catch {
      switchError = t('Network error switching profile.');
    } finally {
      switching = false;
    }
  }

  function fullSignInText(p) {
    return tf('{name} has no quick-switch PIN, so switching here needs a full password sign-in.', { name: p.username });
  }

  function selectProfileTile(p) {
    switchError = '';
    if (currentUser && p.id === Number(currentUser.id)) {
      onClose?.();
      return;
    }
    const action = tileAction(p);
    if (action === 'password') {
      switchError = fullSignInText(p);
      return;
    }
    if (action === 'pin') {
      pinTarget = p;
      switchPin = '';
      return;
    }
    executeSwitch(p, '');
  }

  function tapPad(key) {
    switchError = '';
    if (key === 'clear') {
      switchPin = '';
    } else if (key === 'back') {
      switchPin = switchPin.slice(0, -1);
    } else if (switchPin.length < 8) {
      switchPin += key;
    }
  }

  function handlePinSubmit(e) {
    e.preventDefault();
    if (!pinTarget || switchPin.length < 4) return;
    executeSwitch(pinTarget, switchPin);
  }

  async function savePersonalPin(clear = false) {
    if (savingPin) return;
    pinErr = '';
    pinMsg = '';
    if (!clear && !/^\d{4,8}$/.test(newPersonalPin.trim())) {
      pinErr = t('PIN must be 4 to 8 digits.');
      return;
    }
    savingPin = true;
    try {
      const payload = clear
        ? { pin: '', clear: true, ...(pinCurrentPassword ? { password: pinCurrentPassword } : {}) }
        : { pin: newPersonalPin.trim(), ...(pinCurrentPassword ? { password: pinCurrentPassword } : {}) };
      const res = await fetch('/api/v1/auth/pin', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        if (d.code === 'password_required' || /password/i.test(String(d.detail || ''))) {
          needsPasswordForPin = true;
        }
        pinErr = t(d.detail || 'Could not update personal PIN.');
        return;
      }
      newPersonalPin = '';
      pinCurrentPassword = '';
      needsPasswordForPin = false;
      pinMsg = clear ? t('Personal quick-switch PIN cleared.') : t('Personal quick-switch PIN saved.');
      onNotice?.(pinMsg);
      await fetchProfiles();
    } catch {
      pinErr = t('Network error updating PIN.');
    } finally {
      savingPin = false;
    }
  }

  async function enrollBrowser() {
    if (enrolling) return;
    enrolling = true;
    try {
      const res = await fetch('/api/v1/auth/household/enroll', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({}),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        onNotice?.(t('This browser is now enrolled for Household Quick-Switch.'));
        if (typeof window !== 'undefined') {
          window.dispatchEvent(new CustomEvent('vibarr:household-updated'));
        }
        await fetchProfiles();
      } else {
        onNotice?.(t(d.detail || 'Could not enroll browser for Household Quick-Switch.'));
      }
    } catch {
      onNotice?.(t('Network error enrolling browser.'));
    } finally {
      enrolling = false;
    }
  }

  async function unenrollBrowser() {
    if (enrolling) return;
    const ok = await confirmAction({
      title: t('Unenroll This Browser'),
      message: t('Remove Household Quick-Switch from this browser? Users will need their full username and password to sign in here.'),
      confirmLabel: t('Unenroll Browser'),
      tone: 'warning',
    });
    if (!ok) return;
    enrolling = true;
    try {
      const res = await fetch('/api/v1/auth/household/enroll', { method: 'DELETE' });
      if (res.ok) {
        enrolled = false;
        profiles = [];
        onNotice?.(t('Household Quick-Switch removed from this browser.'));
        if (typeof window !== 'undefined') {
          window.dispatchEvent(new CustomEvent('vibarr:household-updated'));
        }
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(t(d.detail || 'Could not unenroll browser.'));
      }
    } catch {
      onNotice?.(t('Network error unenrolling browser.'));
    } finally {
      enrolling = false;
    }
  }
</script>

<svelte:window onkeydown={(e) => { if (open && e.key === 'Escape' && !switching) onClose?.(); }} />

{#if open}
  <div
    class="hs-backdrop"
    use:portal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget && !switching) onClose?.(); }}
  >
    <div class="v-card hs-modal" role="dialog" aria-modal="true" aria-labelledby="household-switcher-title">
      <header class="hs-head">
        <div class="hs-head-ic"><Users size={18} /></div>
        <div class="hs-head-txt">
          <p class="v-kicker" style="margin:0;">{t('HOUSEHOLD QUICK-SWITCH')}</p>
          <h3 id="household-switcher-title">
            {pinTarget ? tf('Enter PIN for {name}', { name: pinTarget.username }) : t('Who Is Watching?')}
          </h3>
        </div>
        <button type="button" class="hs-close" aria-label={t('Close')} onclick={() => onClose?.()}>
          <X size={16} />
        </button>
      </header>

      {#if pinTarget}
        <!-- 4-8 Digit Numeric PIN Pad -->
        <form class="hs-pin-stage" onsubmit={handlePinSubmit}>
          <button
            type="button"
            class="v-btn-ghost xs-b hs-back-btn"
            onclick={() => { pinTarget = null; switchPin = ''; switchError = ''; }}
          >
            <ArrowLeft size={13} /> {t('All Profiles')}
          </button>

          {#if switchError}
            <div class="hs-err" role="alert">{switchError}</div>
          {/if}

          <label class="hs-pin-input-wrap" for="household-switch-pin">
            <span class="sr-only">{t('4 to 8 digit PIN')}</span>
            <input
              id="household-switch-pin"
              name="household_switch_pin"
              class="v-input hs-pin-display tnum"
              type="password"
              inputmode="numeric"
              pattern="[0-9]*"
              minlength="4"
              maxlength="8"
              autocomplete="off"
              placeholder="••••"
              bind:value={switchPin}
              oninput={() => { switchPin = switchPin.replace(/\D+/g, '').slice(0, 8); }}
            />
          </label>

          <div class="hs-pad" role="group" aria-label={t('Numeric PIN keypad')}>
            {#each DIGITS as key (key)}
              {#if key === 'clear'}
                <button type="button" class="hs-pad-btn aux" onclick={() => tapPad('clear')}>{t('Clear')}</button>
              {:else if key === 'back'}
                <button type="button" class="hs-pad-btn aux" aria-label={t('Backspace')} onclick={() => tapPad('back')}>
                  <Delete size={16} />
                </button>
              {:else}
                <button type="button" class="hs-pad-btn tnum" onclick={() => tapPad(key)}>{key}</button>
              {/if}
            {/each}
          </div>

          <button
            type="submit"
            class="v-btn hs-unlock-btn"
            disabled={switching || switchPin.length < 4}
          >
            <Check size={15} />
            <span>{switching ? t('Switching…') : t('Switch Profile')}</span>
          </button>
        </form>
      {:else}
        {#if loadErr}
          <div class="hs-err" role="alert">{loadErr}</div>
        {/if}
        {#if switchError}
          <div class="hs-err" role="alert">{switchError}</div>
        {/if}

        {#if loading}
          <p class="hs-sub">{t('Loading household profiles…')}</p>
        {:else if enrolled && profiles.length > 0}
          <div class="hs-grid">
            {#each profiles as p (p.id)}
              {@const isCurrent = Boolean(currentUser && Number(currentUser.id) === p.id)}
              <button
                type="button"
                class="hs-tile"
                class:active={isCurrent}
                aria-current={isCurrent ? 'true' : undefined}
                disabled={switching}
                onclick={() => selectProfileTile(p)}
              >
                <div class="hs-avatar" class:owner={p.role === 'owner'} class:kid={p.role === 'kid'}>
                  <span>{p.username.slice(0, 1).toUpperCase()}</span>
                  {#if p.requiresPin}
                    <em class="hs-lock-badge" title={p.requiresFullLogin ? fullSignInText(p) : t('PIN Protected')}><Lock size={11} /></em>
                  {/if}
                </div>
                <strong class="hs-name">{p.username}</strong>
                <span class="v-pill" class:amber={p.role === 'owner'} class:indigo={p.role === 'member'} class:emerald={p.role === 'kid'}>
                  {t(roleLabel(p.role))}
                </span>
                {#if isCurrent}
                  <span class="hs-current-tag">{t('Current')}</span>
                {/if}
              </button>
            {/each}
          </div>
        {:else}
          <div class="hs-empty">
            <Smartphone size={22} />
            <p>{t('This browser is not enrolled for Household Quick-Switch yet.')}</p>
            {#if isOwner}
              <span class="hs-sub">{t('Enroll shared living-room tablets or TV browsers below so family profiles can switch in 2 taps.')}</span>
            {/if}
          </div>
        {/if}

        <!-- Personal PIN & Owner Enrollment Controls when signed in -->
        {#if currentUser}
          <div class="hs-footer">
            <div class="hs-foot-bar">
              <button
                type="button"
                class="v-btn-ghost sm-b"
                aria-expanded={showPinSettings}
                onclick={() => (showPinSettings = !showPinSettings)}
              >
                <KeyRound size={14} />
                <span>{t('My 4-Digit Quick-Switch PIN')}</span>
              </button>

              {#if isOwner}
                {#if enrolled}
                  <button type="button" class="v-btn-danger sm-b" disabled={enrolling} onclick={unenrollBrowser}>
                    <Trash2 size={14} />
                    <span>{enrolling ? t('Removing…') : t('Unenroll This Browser')}</span>
                  </button>
                {:else}
                  <button type="button" class="v-btn sm-b" disabled={enrolling} onclick={enrollBrowser}>
                    <ShieldCheck size={14} />
                    <span>{enrolling ? t('Enrolling…') : t('Enroll This Browser for Household Quick-Switch')}</span>
                  </button>
                {/if}
              {/if}
            </div>

            {#if showPinSettings}
              <div class="hs-pin-drawer">
                {#if pinErr}
                  <div class="hs-err" role="alert">{pinErr}</div>
                {/if}
                {#if pinMsg}
                  <div class="hs-ok" role="status">{pinMsg}</div>
                {/if}
                <div class="hs-pin-fields">
                  <label class="hs-f" for="household-personal-pin">
                    <span>{t('New 4–8 Digit PIN')}</span>
                    <input
                      id="household-personal-pin"
                      name="household_personal_pin"
                      class="v-input tnum"
                      type="password"
                      inputmode="numeric"
                      pattern="[0-9]*"
                      minlength="4"
                      maxlength="8"
                      autocomplete="new-password"
                      placeholder="1234"
                      bind:value={newPersonalPin}
                      oninput={() => { newPersonalPin = newPersonalPin.replace(/\D+/g, '').slice(0, 8); }}
                    />
                  </label>
                  {#if needsPasswordForPin}
                    <label class="hs-f" for="household-pin-password">
                      <span>{t('Account Password')}</span>
                      <input
                        id="household-pin-password"
                        name="household_pin_password"
                        class="v-input"
                        type="password"
                        autocomplete="current-password"
                        placeholder="••••••••"
                        bind:value={pinCurrentPassword}
                      />
                    </label>
                  {/if}
                </div>
                <div class="hs-pin-acts">
                  <button
                    type="button"
                    class="v-btn-ghost sm-b"
                    disabled={savingPin}
                    onclick={() => savePersonalPin(true)}
                  >
                    {t('Clear PIN')}
                  </button>
                  <button
                    type="button"
                    class="v-btn sm-b"
                    disabled={savingPin || newPersonalPin.length < 4}
                    onclick={() => savePersonalPin(false)}
                  >
                    <Check size={14} />
                    <span>{savingPin ? t('Saving…') : t('Save PIN')}</span>
                  </button>
                </div>
              </div>
            {/if}
          </div>
        {/if}
      {/if}
    </div>
  </div>
{/if}

<style>
  .hs-backdrop {
    position: fixed;
    inset: 0;
    z-index: 1245;
    background: rgba(2, 6, 23, 0.78);
    backdrop-filter: blur(10px);
    -webkit-backdrop-filter: blur(10px);
    display: grid;
    place-items: center;
    padding: 16px;
    overflow-y: auto;
  }
  .hs-modal {
    width: min(560px, 100%);
    max-height: calc(100vh - 32px);
    overflow-y: auto;
    padding: 22px;
    border-radius: 18px;
    background: rgba(13, 20, 36, 0.96);
    border: 1px solid rgba(129, 140, 248, 0.32);
    box-shadow: 0 24px 64px rgba(0, 0, 0, 0.72);
    display: flex;
    flex-direction: column;
    gap: 16px;
  }
  .hs-head {
    display: flex;
    align-items: center;
    gap: 12px;
  }
  .hs-head-ic {
    width: 40px;
    height: 40px;
    border-radius: 12px;
    display: grid;
    place-items: center;
    background: rgba(99, 102, 241, 0.18);
    border: 1px solid rgba(129, 140, 248, 0.38);
    color: #a5b4fc;
    flex-shrink: 0;
  }
  .hs-head-txt {
    flex: 1;
    min-width: 0;
  }
  .hs-head-txt h3 {
    margin: 2px 0 0;
    font-size: 1.12rem;
    color: #f8fafc;
  }
  .hs-close {
    width: 36px;
    height: 36px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.65);
    color: #cbd5e1;
    display: grid;
    place-items: center;
    cursor: pointer;
    flex-shrink: 0;
  }
  .hs-close:hover {
    border-color: rgba(129, 140, 248, 0.5);
    color: #ffffff;
  }
  .hs-sub {
    margin: 0;
    font-size: 0.83rem;
    color: #94a3b8;
    text-align: center;
  }
  .hs-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(132px, 1fr));
    gap: 12px;
  }
  .hs-tile {
    position: relative;
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 7px;
    padding: 16px 12px 14px;
    border-radius: 14px;
    border: 1px solid rgba(148, 163, 184, 0.18);
    background: rgba(15, 23, 42, 0.68);
    color: #f8fafc;
    cursor: pointer;
    transition: transform 0.14s ease, border-color 0.14s ease, background 0.14s ease;
  }
  .hs-tile:hover:not(:disabled) {
    transform: translateY(-2px);
    border-color: rgba(129, 140, 248, 0.65);
    background: rgba(30, 41, 59, 0.78);
  }
  .hs-tile.active {
    border-color: rgba(129, 140, 248, 0.85);
    background: rgba(99, 102, 241, 0.18);
  }
  .hs-avatar {
    position: relative;
    width: 56px;
    height: 56px;
    border-radius: 50%;
    display: grid;
    place-items: center;
    font-size: 1.3rem;
    font-weight: 800;
    background: rgba(99, 102, 241, 0.24);
    color: #c7d2fe;
    border: 2px solid rgba(129, 140, 248, 0.55);
  }
  .hs-avatar.owner {
    background: rgba(245, 158, 11, 0.2);
    color: #fde68a;
    border-color: rgba(251, 191, 36, 0.65);
  }
  .hs-avatar.kid {
    background: rgba(34, 197, 94, 0.2);
    color: #bbf7d0;
    border-color: rgba(74, 222, 128, 0.65);
  }
  .hs-lock-badge {
    position: absolute;
    right: -2px;
    bottom: -2px;
    width: 21px;
    height: 21px;
    border-radius: 50%;
    background: #0f172a;
    border: 1px solid rgba(148, 163, 184, 0.45);
    color: #fbbf24;
    display: grid;
    place-items: center;
  }
  .hs-name {
    font-size: 0.9rem;
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .hs-current-tag {
    font-size: 0.68rem;
    font-weight: 700;
    color: #a5b4fc;
  }
  .hs-empty {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 8px;
    padding: 20px 14px;
    border-radius: 12px;
    background: rgba(15, 23, 42, 0.55);
    border: 1px dashed rgba(148, 163, 184, 0.25);
    color: #cbd5e1;
    text-align: center;
  }
  .hs-empty p {
    margin: 0;
    font-size: 0.88rem;
    font-weight: 600;
  }

  .hs-pin-stage {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 13px;
  }
  .hs-back-btn {
    align-self: flex-start;
  }
  .hs-pin-input-wrap {
    width: 100%;
    max-width: 240px;
  }
  .hs-pin-display {
    text-align: center;
    font-size: 1.4rem;
    letter-spacing: 0.35em;
    height: 46px;
  }
  .hs-pad {
    display: grid;
    grid-template-columns: repeat(3, 1fr);
    gap: 8px;
    width: 100%;
    max-width: 260px;
  }
  .hs-pad-btn {
    height: 48px;
    border-radius: 12px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(30, 41, 59, 0.72);
    color: #f8fafc;
    font-size: 1.08rem;
    font-weight: 700;
    display: grid;
    place-items: center;
    cursor: pointer;
    transition: background 0.12s ease, border-color 0.12s ease;
  }
  .hs-pad-btn:hover {
    background: rgba(99, 102, 241, 0.25);
    border-color: rgba(129, 140, 248, 0.6);
  }
  .hs-pad-btn.aux {
    font-size: 0.78rem;
    color: #94a3b8;
    background: rgba(15, 23, 42, 0.7);
  }
  .hs-unlock-btn {
    width: 100%;
    max-width: 260px;
    height: 42px;
    justify-content: center;
  }

  .hs-footer {
    padding-top: 13px;
    border-top: 1px solid rgba(148, 163, 184, 0.14);
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .hs-foot-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    flex-wrap: wrap;
  }
  .hs-pin-drawer {
    padding: 13px;
    border-radius: 12px;
    background: rgba(15, 23, 42, 0.75);
    border: 1px solid rgba(148, 163, 184, 0.18);
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
  .hs-pin-fields {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
    gap: 10px;
  }
  .hs-f {
    display: flex;
    flex-direction: column;
    gap: 5px;
    font-size: 0.78rem;
    font-weight: 600;
    color: #cbd5e1;
  }
  .hs-pin-acts {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
  }
  .hs-err {
    width: 100%;
    padding: 9px 12px;
    border-radius: 9px;
    background: rgba(239, 68, 68, 0.14);
    border: 1px solid rgba(239, 68, 68, 0.45);
    color: #fca5a5;
    font-size: 0.81rem;
  }
  .hs-ok {
    width: 100%;
    padding: 9px 12px;
    border-radius: 9px;
    background: rgba(34, 197, 94, 0.14);
    border: 1px solid rgba(34, 197, 94, 0.4);
    color: #bbf7d0;
    font-size: 0.81rem;
  }
  .sm-b {
    height: 35px;
    padding: 0 12px;
    font-size: 0.79rem;
  }
  .xs-b {
    height: 30px;
    padding: 0 10px;
    font-size: 0.76rem;
  }
  .sr-only {
    position: absolute;
    width: 1px;
    height: 1px;
    padding: 0;
    margin: -1px;
    overflow: hidden;
    clip: rect(0, 0, 0, 0);
    white-space: nowrap;
    border: 0;
  }
</style>
