<script module>
  /**
   * A form that never loaded shows defaults, and saving it would overwrite the stored settings.
   *
   * @param {{ loaded: boolean, saving: boolean }} state
   */
  export function canSaveSmartHunt({ loaded, saving }) {
    return loaded && !saving;
  }
</script>

<script>
  import { onMount } from 'svelte';
  import { t, tf, fmtNum, displayName } from '../lib/i18n.svelte.js';
  import { registerUnsaved } from '../lib/unsavedGuard.js';
  import {
    ArrowLeft, Ban, Check, Flame, Globe, Languages, RotateCcw, Shuffle,
    SlidersHorizontal, Sparkles, Star, Film, Tv, RefreshCw, EyeOff,
  } from '@lucide/svelte';

  let {
    mediaScope = 'both',
    onBack,
    onSaved,
    onInspect,
    onNotice,
  } = $props();

  const CATEGORIES = [
    { id: 'trending', label: 'Trending This Week', desc: 'Hot movies & shows climbing worldwide charts' },
    { id: 'popular', label: 'Popular Hits', desc: 'Mainstream audience favorites across all tiers' },
    { id: 'top_rated', label: 'Critically Acclaimed', desc: 'Highest-scored titles with strong consensus' },
    { id: 'hidden_gems', label: 'Hidden Gems', desc: 'High-rated sleeper picks outside the top 1,500' },
    { id: 'newest', label: 'Fresh Releases', desc: 'Recently debuted theatrical & streaming drops' },
    { id: 'for_you', label: 'Because You Watched', desc: 'Personalized recommendations from watch history' },
  ];

  const GENRES = [
    { id: 'action', label: 'Action' },
    { id: 'scifi', label: 'Sci-Fi' },
    { id: 'thriller', label: 'Thriller' },
    { id: 'comedy', label: 'Comedy' },
    { id: 'drama', label: 'Drama' },
    { id: 'horror', label: 'Horror' },
    { id: 'crime', label: 'Crime' },
    { id: 'animation', label: 'Animation' },
    { id: 'documentary', label: 'Documentary' },
    { id: 'fantasy', label: 'Fantasy' },
    { id: 'mystery', label: 'Mystery' },
    { id: 'family', label: 'Family' },
    { id: 'romance', label: 'Romance' },
  ];

  const DEFAULT_COUNTRIES = [
    { code: 'US', label: 'United States' },
    { code: 'GB', label: 'United Kingdom' },
    { code: 'CA', label: 'Canada' },
    { code: 'AU', label: 'Australia' },
    { code: 'JP', label: 'Japan' },
    { code: 'KR', label: 'South Korea' },
    { code: 'FR', label: 'France' },
    { code: 'DE', label: 'Germany' },
    { code: 'ES', label: 'Spain' },
    { code: 'IT', label: 'Italy' },
    { code: 'IN', label: 'India' },
    { code: 'MX', label: 'Mexico' },
    { code: 'BR', label: 'Brazil' },
    { code: 'SE', label: 'Sweden' },
    { code: 'NO', label: 'Norway' },
    { code: 'DK', label: 'Denmark' },
    { code: 'NL', label: 'Netherlands' },
    { code: 'IE', label: 'Ireland' },
    { code: 'NZ', label: 'New Zealand' },
    { code: 'HK', label: 'Hong Kong' },
    { code: 'TW', label: 'Taiwan' },
  ];

  const DEFAULT_LANGUAGES = [
    { code: 'en', label: 'English' },
    { code: 'ja', label: 'Japanese' },
    { code: 'ko', label: 'Korean' },
    { code: 'es', label: 'Spanish' },
    { code: 'fr', label: 'French' },
    { code: 'de', label: 'German' },
    { code: 'it', label: 'Italian' },
    { code: 'pt', label: 'Portuguese' },
    { code: 'hi', label: 'Hindi' },
    { code: 'sv', label: 'Swedish' },
    { code: 'no', label: 'Norwegian' },
    { code: 'da', label: 'Danish' },
    { code: 'nl', label: 'Dutch' },
    { code: 'zh', label: 'Chinese' },
  ];

  const ITEM_COUNT_PRESETS = [12, 18, 24, 36, 48];

  const RANDOM_DEPTHS = [
    { id: 'off', label: 'Off', desc: 'Top page only, deterministic order' },
    { id: 'light', label: 'Light', desc: 'Pages 1–3 · familiar hits with gentle variety' },
    { id: 'deep', label: 'Deep', desc: 'Pages 1–8 · balanced freshness & quality' },
    { id: 'wild', label: 'Wild', desc: 'Pages 1–15 · deep catalog dives every refresh' },
  ];

  const MEDIA_BALANCES = [
    { id: 'auto', label: 'Auto' },
    { id: 'balanced', label: '50 / 50 Split' },
    { id: 'movies_first', label: 'Movies First (2:1)' },
    { id: 'tv_first', label: 'TV First (2:1)' },
  ];

  const RATING_PRESETS = [0, 6, 6.5, 7, 7.5, 8];

  const VOTE_PRESETS = [
    { value: 0, label: 'Any' },
    { value: 50, label: '50+' },
    { value: 200, label: '200+' },
    { value: 500, label: '500+' },
    { value: 1000, label: '1,000+' },
    { value: 2500, label: '2,500+' },
  ];

  const ERAS = [
    { value: '', label: 'Any Era' },
    { value: '2020s', label: '2020s' },
    { value: '2010s', label: '2010s' },
    { value: '2000s', label: '2000s' },
    { value: '1990s', label: '1990s' },
    { value: 'classics', label: 'Pre-1990' },
  ];

  let countryCatalog = $state(DEFAULT_COUNTRIES);
  let languageCatalog = $state(DEFAULT_LANGUAGES);

  let categories = $state(CATEGORIES.map((c) => c.id));
  let genres = $state([]);
  let excludeGenres = $state([]);
  let countries = $state([]);
  let languages = $state([]);
  let itemCount = $state(24);
  let randomDepth = $state('deep');
  let mediaBalance = $state('auto');
  let minRating = $state(0);
  let minVotes = $state(50);
  let era = $state('');
  let minYear = $state('');
  let maxYear = $state('');
  let hideInLibrary = $state(true);
  let hideRequested = $state(true);

  let loading = $state(true);
  let saving = $state(false);
  let previewLoading = $state(false);
  let previewItems = $state([]);
  let err = $state('');
  let dirty = $state(false);

  const activeSummary = $derived.by(() => {
    const parts = [tf('{n} titles', { n: fmtNum(itemCount) })];
    const d = RANDOM_DEPTHS.find((x) => x.id === randomDepth);
    if (d) parts.push(tf('{depth} mix', { depth: t(d.label) }));
    if (countries.length > 0) parts.push(countries.slice(0, 3).join(' · ') + (countries.length > 3 ? ` +${countries.length - 3}` : ''));
    if (languages.length > 0) parts.push(languages.map((l) => l.toUpperCase()).slice(0, 2).join('/'));
    if (minRating > 0) parts.push(`★${fmtNum(minRating, 1)}+`);
    if (minVotes > 50) parts.push(tf('{n}+ votes', { n: fmtNum(minVotes) }));
    if (minYear || maxYear) parts.push(`${minYear || '…'}–${maxYear || t('Now')}`);
    else if (era) parts.push(era);
    return parts;
  });

  function applyPrefs(p) {
    if (!p) return;
    if (Array.isArray(p.categories) && p.categories.length > 0) categories = p.categories;
    genres = Array.isArray(p.genres) ? p.genres : [];
    excludeGenres = Array.isArray(p.exclude_genres) ? p.exclude_genres : [];
    countries = Array.isArray(p.countries) ? p.countries : [];
    languages = Array.isArray(p.languages) ? p.languages : [];
    itemCount = Number(p.item_count) >= 12 ? Number(p.item_count) : 24;
    randomDepth = p.random_depth || (p.randomize === false ? 'off' : 'deep');
    mediaBalance = p.media_balance || 'auto';
    minRating = Number(p.min_rating) || 0;
    minVotes = Number.isFinite(Number(p.min_votes)) ? Number(p.min_votes) : 50;
    era = p.era || '';
    minYear = p.min_year > 0 ? String(p.min_year) : '';
    maxYear = p.max_year > 0 ? String(p.max_year) : '';
    hideInLibrary = p.hide_in_library !== false;
    hideRequested = p.hide_requested !== false;
    dirty = false;
  }

  let loaded = $state(false);

  async function load() {
    loading = true;
    err = '';
    try {
      const res = await fetch('/api/v1/discover/smart-hunt/settings');
      if (res.ok) {
        const d = await res.json();
        if (Array.isArray(d.countries) && d.countries.length > 0) countryCatalog = d.countries;
        if (Array.isArray(d.languages) && d.languages.length > 0) languageCatalog = d.languages;
        applyPrefs(d.prefs);
        loaded = true;
      } else {
        const d = await res.json().catch(() => ({}));
        err = d.detail || d.error || tf('Could not load Smart Hunt configuration (HTTP {status}).', { status: res.status });
      }
    } catch {
      err = t('Could not load Smart Hunt configuration.');
    } finally {
      loading = false;
    }
    loadPreview(false);
  }

  let previewSeq = 0;

  async function loadPreview(shuffle = true) {
    const seq = ++previewSeq;
    previewLoading = true;
    try {
      const qs = shuffle ? '?shuffle=1' : '';
      const res = await fetch(`/api/v1/discover/smart-hunt${qs}`);
      if (seq !== previewSeq) return;
      if (res.ok) {
        const d = await res.json();
        previewItems = Array.isArray(d.items) ? d.items.slice(0, 14) : [];
      }
    } catch {
      // keep existing preview
    } finally {
      if (seq === previewSeq) {
        previewLoading = false;
      }
    }
  }

  function markDirty() { dirty = true; }

  function toggleCategory(id) {
    if (categories.includes(id)) {
      if (categories.length <= 1) return;
      categories = categories.filter((x) => x !== id);
    } else {
      categories = [...categories, id];
    }
    markDirty();
  }

  function toggleIncludeGenre(id) {
    if (genres.includes(id)) {
      genres = genres.filter((x) => x !== id);
    } else {
      genres = [...genres, id];
      excludeGenres = excludeGenres.filter((x) => x !== id);
    }
    markDirty();
  }

  function toggleExcludeGenre(id) {
    if (excludeGenres.includes(id)) {
      excludeGenres = excludeGenres.filter((x) => x !== id);
    } else {
      excludeGenres = [...excludeGenres, id];
      genres = genres.filter((x) => x !== id);
    }
    markDirty();
  }

  function toggleCountry(code) {
    if (countries.includes(code)) {
      countries = countries.filter((x) => x !== code);
    } else {
      countries = [...countries, code];
    }
    markDirty();
  }

  function applyCountryPreset(list) {
    countries = [...list];
    markDirty();
  }

  function toggleLanguage(code) {
    if (languages.includes(code)) {
      languages = languages.filter((x) => x !== code);
    } else {
      languages = [...languages, code];
    }
    markDirty();
  }

  function selectEra(val) {
    era = val;
    if (val) {
      minYear = '';
      maxYear = '';
    }
    markDirty();
  }

  function resetDefaults() {
    categories = CATEGORIES.map((c) => c.id);
    genres = [];
    excludeGenres = [];
    countries = [];
    languages = [];
    itemCount = 24;
    randomDepth = 'deep';
    mediaBalance = 'auto';
    minRating = 0;
    minVotes = 50;
    era = '';
    minYear = '';
    maxYear = '';
    hideInLibrary = true;
    hideRequested = true;
    markDirty();
  }

  function buildPayload() {
    const parsedMinY = parseInt(String(minYear).trim(), 10);
    const parsedMaxY = parseInt(String(maxYear).trim(), 10);
    return {
      categories,
      genres,
      exclude_genres: excludeGenres,
      countries,
      languages,
      item_count: Math.max(12, Math.min(48, Math.round(Number(itemCount) || 24))),
      random_depth: randomDepth,
      media_balance: mediaBalance,
      min_rating: Number(minRating) || 0,
      min_votes: Math.max(0, Math.min(10000, Math.round(Number(minVotes) || 0))),
      era: (parsedMinY >= 1950 || parsedMaxY >= 1950) ? '' : era,
      min_year: Number.isFinite(parsedMinY) && parsedMinY > 0 ? Math.max(1950, parsedMinY) : 0,
      max_year: Number.isFinite(parsedMaxY) && parsedMaxY > 0 ? Math.max(1950, parsedMaxY) : 0,
      randomize: randomDepth !== 'off',
      hide_in_library: hideInLibrary,
      hide_requested: hideRequested,
    };
  }

  async function save(andReturn = false) {
    if (!canSaveSmartHunt({ loaded, saving })) return;
    saving = true;
    err = '';
    const payload = buildPayload();
    const sentJSON = JSON.stringify(payload);
    try {
      const res = await fetch('/api/v1/discover/smart-hunt/settings', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: sentJSON,
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        err = d.detail || t('Could not save Smart Hunt configuration.');
        return;
      }
      const d = await res.json();
      if (JSON.stringify(buildPayload()) === sentJSON) {
        applyPrefs(d.prefs);
      }
      await onSaved?.(d.prefs);
      onNotice?.(t('Smart Hunt configuration saved.'));
      if (andReturn) {
        onBack?.();
      } else {
        await loadPreview(true);
      }
    } catch {
      err = t('Network error saving Smart Hunt configuration.');
    } finally {
      saving = false;
    }
  }

  onMount(() => {
    load();
    return registerUnsaved(() => dirty);
  });
</script>

<svelte:window onbeforeunload={(e) => { if (dirty) { e.preventDefault(); e.returnValue = ''; } }} />

<div class="sh-page">
  <header class="sh-hero">
    <div class="sh-hero-l">
      <button type="button" class="v-btn-ghost sm" onclick={() => onBack?.()}>
        <ArrowLeft size={14} /> {t('Smart Hunt')}
      </button>
      <div class="sh-title-row">
        <span class="sh-badge-ic"><Flame size={18} /></span>
        <div>
          <p class="v-kicker">{t('DISCOVERY STUDIO')}</p>
          <h2>{t('Smart Hunt Configuration')}</h2>
        </div>
      </div>
    </div>

    <div class="sh-hero-r">
      <button type="button" class="v-btn-ghost sm" onclick={resetDefaults} disabled={loading || saving || !loaded}>
        <RotateCcw size={13} /> {t('Reset Defaults')}
      </button>
      <button type="button" class="v-btn sm" onclick={() => save(true)} disabled={loading || saving || !loaded}>
        <Sparkles size={13} /> {saving ? t('Saving…') : t('Save & Open Feed')}
      </button>
    </div>
  </header>

  <div class="sh-summary-strip" aria-label={t('Active mix summary')}>
    <span class="sh-sum-lbl"><SlidersHorizontal size={12} /> {t('Active Mix')}</span>
    <div class="sh-sum-chips">
      {#each activeSummary as chip, i (`${i}:${chip}`)}
        <span class="sh-sum-chip">{chip}</span>
      {/each}
      {#if dirty}
        <span class="sh-sum-chip unsaved">{t('Unsaved changes')}</span>
      {/if}
    </div>
  </div>

  {#if err}
    <div class="sh-err" role="alert">{err}</div>
  {/if}

  <div class="sh-grid">
    <!-- 1. Feed Size, Depth & Mix -->
    <section class="sh-card">
      <div class="sh-card-head">
        <div>
          <h3><Shuffle size={15} /> {t('Feed Size & Randomization')}</h3>
          <p class="sh-sub">{t('Control how many titles Smart Hunt returns and how deep into TMDB pages it explores.')}</p>
        </div>
      </div>

      <div class="sh-block">
        <div class="sh-row-between">
          <label class="sh-lbl" for="sh-item-count">{t('Titles per Feed')}</label>
          <span class="sh-num-badge tnum">{itemCount} {t('titles')}</span>
        </div>
        <div class="sh-seg-row">
          {#each ITEM_COUNT_PRESETS as n (n)}
            <button
              type="button"
              class="sh-seg"
              class:active={itemCount === n}
              aria-pressed={itemCount === n}
              onclick={() => { itemCount = n; markDirty(); }}
            >{n}</button>
          {/each}
        </div>
        <input
          id="sh-item-count"
          name="sh_item_count"
          type="range"
          min="12"
          max="48"
          step="2"
          class="sh-range"
          bind:value={itemCount}
          oninput={markDirty}
          disabled={loading}
        />
      </div>

      <div class="sh-block">
        <span class="sh-lbl">{t('Randomization Depth')}</span>
        <div class="sh-depth-grid">
          {#each RANDOM_DEPTHS as d (d.id)}
            {@const active = randomDepth === d.id}
            <button
              type="button"
              class="sh-choice-tile"
              class:active
              aria-pressed={active}
              onclick={() => { randomDepth = d.id; markDirty(); }}
            >
              <div class="sh-tile-top">
                <strong>{t(d.label)}</strong>
                {#if active}<Check size={13} />{/if}
              </div>
              <span>{t(d.desc)}</span>
            </button>
          {/each}
        </div>
      </div>

      {#if mediaScope === 'both'}
        <div class="sh-block">
          <span class="sh-lbl">{t('Movies vs. TV Balance')}</span>
          <div class="sh-seg-row wrap">
            {#each MEDIA_BALANCES as mb (mb.id)}
              <button
                type="button"
                class="sh-seg"
                class:active={mediaBalance === mb.id}
                aria-pressed={mediaBalance === mb.id}
                onclick={() => { mediaBalance = mb.id; markDirty(); }}
              >
                {#if mb.id === 'movies_first'}<Film size={12} />{:else if mb.id === 'tv_first'}<Tv size={12} />{/if}
                {t(mb.label)}
              </button>
            {/each}
          </div>
        </div>
      {/if}
    </section>

    <!-- 2. Discovery Pools -->
    <section class="sh-card">
      <div class="sh-card-head">
        <div>
          <h3><Sparkles size={15} /> {t('Discovery Pools')}</h3>
          <p class="sh-sub">{t('Choose which curated pools Smart Hunt rotates and blends together.')}</p>
        </div>
        <span class="sh-count-pill tnum">{categories.length}/{CATEGORIES.length}</span>
      </div>

      <div class="sh-pool-grid">
        {#each CATEGORIES as c (c.id)}
          {@const active = categories.includes(c.id)}
          <button
            type="button"
            class="sh-choice-tile"
            class:active
            aria-pressed={active}
            onclick={() => toggleCategory(c.id)}
          >
            <div class="sh-tile-top">
              <strong>{t(c.label)}</strong>
              {#if active}<Check size={13} />{/if}
            </div>
            <span>{t(c.desc)}</span>
          </button>
        {/each}
      </div>

      <div class="sh-hygiene">
        <div class="sh-trow">
          <div>
            <strong><EyeOff size={13} /> {t('Hide Already Requested Titles')}</strong>
            <span class="sh-hint">{t('Automatically exclude movies & shows that have already been requested or hunted.')}</span>
          </div>
          <label class="v-switch">
            <input
              id="sh-page-hide-req"
              name="sh_page_hide_req"
              type="checkbox"
              aria-label={t('Hide Already Requested Titles')}
              bind:checked={hideRequested}
              onchange={markDirty}
            />
            <span class="v-switch-track"></span>
          </label>
        </div>

        <div class="sh-trow">
          <div>
            <strong>{t('Hide Titles Already in Library')}</strong>
            <span class="sh-hint">{t('Focus Smart Hunt strictly on titles you do not already own.')}</span>
          </div>
          <label class="v-switch">
            <input
              id="sh-page-hide-lib"
              name="sh_page_hide_lib"
              type="checkbox"
              aria-label={t('Hide Titles Already in Library')}
              bind:checked={hideInLibrary}
              onchange={markDirty}
            />
            <span class="v-switch-track"></span>
          </label>
        </div>
      </div>
    </section>

    <!-- 3-5. Advanced Filters (Collapsed by default to keep Smart Hunt calm) -->
    <details class="sh-adv-details sh-wide">
      <summary class="sh-adv-summary">
        <span><SlidersHorizontal size={14} /> {t('Advanced')} — {t('Origin Countries & Languages')}, {t('Genres')}</span>
        <span class="sh-adv-hint tnum">
          {countries.length + languages.length + includeGenres.length + excludeGenres.length > 0
            ? `${countries.length + languages.length + includeGenres.length + excludeGenres.length} ${t('Active')}`
            : t('Optional')}
        </span>
      </summary>
      <div class="sh-adv-grid">
    <!-- 3. Origin Countries & Languages -->
    <section class="sh-card">
      <div class="sh-card-head">
        <div>
          <h3><Globe size={15} /> {t('Origin Countries & Languages')}</h3>
          <p class="sh-sub">{t('Target specific regions or keep it global. Leave empty to include all regions and languages.')}</p>
        </div>
      </div>

      <div class="sh-block">
        <div class="sh-row-between">
          <span class="sh-lbl">{t('Origin Countries')} ({countries.length === 0 ? t('Global') : countries.length})</span>
          <div class="sh-presets">
            <button type="button" class="sh-link" onclick={() => applyCountryPreset([])}>{t('Global')}</button>
            <button type="button" class="sh-link" onclick={() => applyCountryPreset(['US', 'GB', 'CA', 'AU'])}>{t('English')}</button>
            <button type="button" class="sh-link" onclick={() => applyCountryPreset(['JP', 'KR', 'HK', 'TW'])}>{t('East Asia')}</button>
            <button type="button" class="sh-link" onclick={() => applyCountryPreset(['GB', 'FR', 'DE', 'ES', 'IT', 'SE', 'NO'])}>{t('Europe')}</button>
          </div>
        </div>
        <div class="sh-pills">
          {#each countryCatalog as c (c.code)}
            {@const active = countries.includes(c.code)}
            <button
              type="button"
              class="sh-pill"
              class:active
              aria-pressed={active}
              onclick={() => toggleCountry(c.code)}
            >
              <span class="sh-code" data-no-i18n>{c.code}</span>
              <span>{displayName(c.code, 'region', c.label)}</span>
              {#if active}<Check size={11} />{/if}
            </button>
          {/each}
        </div>
      </div>

      <div class="sh-block">
        <div class="sh-row-between">
          <span class="sh-lbl"><Languages size={13} /> {t('Original Languages')} ({languages.length === 0 ? t('Any') : languages.length})</span>
          {#if languages.length > 0}
            <button type="button" class="sh-link" onclick={() => { languages = []; markDirty(); }}>{t('Any Language')}</button>
          {/if}
        </div>
        <div class="sh-pills">
          {#each languageCatalog as l (l.code)}
            {@const active = languages.includes(l.code)}
            <button
              type="button"
              class="sh-pill"
              class:active
              aria-pressed={active}
              onclick={() => toggleLanguage(l.code)}
            >
              {#if active}<Check size={11} />{/if}
              <span>{displayName(l.code, 'language', l.label)}</span>
            </button>
          {/each}
        </div>
      </div>
    </section>

    <!-- 4. Quality Floor & Release Window -->
    <section class="sh-card">
      <div class="sh-card-head">
        <div>
          <h3><Star size={15} /> {t('Quality Floor & Release Window')}</h3>
          <p class="sh-sub">{t('Filter out low-rated or obscure stubs by setting rating, vote count, and year thresholds.')}</p>
        </div>
      </div>

      <div class="sh-block">
        <div class="sh-row-between">
          <label class="sh-lbl" for="sh-min-rating">{t('Minimum TMDB Rating')}</label>
          <span class="sh-num-badge tnum">{minRating > 0 ? `★ ${fmtNum(minRating, 1)}+` : t('Any Rating')}</span>
        </div>
        <div class="sh-seg-row wrap">
          {#each RATING_PRESETS as r (r)}
            <button
              type="button"
              class="sh-seg"
              class:active={minRating === r}
              aria-pressed={minRating === r}
              onclick={() => { minRating = r; markDirty(); }}
            >{r === 0 ? t('Any') : `${fmtNum(r, 1)}+`}</button>
          {/each}
        </div>
        <input
          id="sh-min-rating"
          name="sh_min_rating"
          type="range"
          min="0"
          max="9"
          step="0.5"
          class="sh-range"
          bind:value={minRating}
          oninput={markDirty}
          disabled={loading}
        />
      </div>

      <div class="sh-block">
        <div class="sh-row-between">
          <label class="sh-lbl" for="sh-min-votes">{t('Minimum Vote Count')}</label>
          <span class="sh-num-badge tnum">{minVotes > 0 ? tf('{n}+ votes', { n: fmtNum(minVotes) }) : t('No minimum')}</span>
        </div>
        <div class="sh-seg-row wrap">
          {#each VOTE_PRESETS as vp (vp.value)}
            <button
              type="button"
              class="sh-seg"
              class:active={minVotes === vp.value}
              aria-pressed={minVotes === vp.value}
              onclick={() => { minVotes = vp.value; markDirty(); }}
            >{t(vp.label)}</button>
          {/each}
        </div>
        <input
          id="sh-min-votes"
          name="sh_min_votes"
          type="number"
          min="0"
          max="10000"
          step="50"
          class="v-input sh-compact-num"
          bind:value={minVotes}
          oninput={markDirty}
          disabled={loading}
        />
      </div>

      <div class="sh-block">
        <div class="sh-row-between">
          <span class="sh-lbl">{t('Release Era or Custom Years')}</span>
          {#if era || minYear || maxYear}
            <button type="button" class="sh-link" onclick={() => { era = ''; minYear = ''; maxYear = ''; markDirty(); }}>{t('Clear Window')}</button>
          {/if}
        </div>
        <div class="sh-seg-row wrap">
          {#each ERAS as er (er.value)}
            <button
              type="button"
              class="sh-seg"
              class:active={!minYear && !maxYear && era === er.value}
              aria-pressed={!minYear && !maxYear && era === er.value}
              onclick={() => selectEra(er.value)}
            >{t(er.label)}</button>
          {/each}
        </div>
        <div class="sh-year-row">
          <label class="v-field">
            <span class="v-field-label">{t('From Year (optional)')}</span>
            <input
              id="sh-min-year"
              name="sh_min_year"
              type="number"
              min="1950"
              max="2035"
              placeholder="e.g. 2015"
              class="v-input"
              bind:value={minYear}
              oninput={() => { era = ''; markDirty(); }}
              disabled={loading}
            />
          </label>
          <label class="v-field">
            <span class="v-field-label">{t('To Year (optional)')}</span>
            <input
              id="sh-max-year"
              name="sh_max_year"
              type="number"
              min="1950"
              max="2035"
              placeholder="e.g. 2026"
              class="v-input"
              bind:value={maxYear}
              oninput={() => { era = ''; markDirty(); }}
              disabled={loading}
            />
          </label>
        </div>
      </div>
    </section>

    <!-- 5. Genres: Focus & Exclude (Full Width) -->
    <section class="sh-card sh-wide">
      <div class="sh-card-head">
        <div>
          <h3><SlidersHorizontal size={15} /> {t('Genre Tuning — Include & Exclude')}</h3>
          <p class="sh-sub">{t('Narrow Smart Hunt to favorite genres, or exclude genres you never want suggested.')}</p>
        </div>
      </div>

      <div class="sh-genre-split">
        <div class="sh-block">
          <div class="sh-row-between">
            <span class="sh-lbl">{t('Focus Genres')} ({genres.length === 0 ? t('All Included') : genres.length})</span>
            {#if genres.length > 0}
              <button type="button" class="sh-link" onclick={() => { genres = []; markDirty(); }}>{t('Include All')}</button>
            {/if}
          </div>
          <div class="sh-pills">
            {#each GENRES as g (g.id)}
              {@const active = genres.includes(g.id)}
              <button
                type="button"
                class="sh-pill"
                class:active
                aria-pressed={active}
                onclick={() => toggleIncludeGenre(g.id)}
              >
                {#if active}<Check size={11} />{/if}
                {t(g.label)}
              </button>
            {/each}
          </div>
        </div>

        <div class="sh-block">
          <div class="sh-row-between">
            <span class="sh-lbl"><Ban size={13} /> {t('Exclude Genres')} ({excludeGenres.length === 0 ? t('None') : excludeGenres.length})</span>
            {#if excludeGenres.length > 0}
              <button type="button" class="sh-link" onclick={() => { excludeGenres = []; markDirty(); }}>{t('Clear Excluded')}</button>
            {/if}
          </div>
          <div class="sh-pills">
            {#each GENRES as g (g.id)}
              {@const active = excludeGenres.includes(g.id)}
              <button
                type="button"
                class="sh-pill exclude"
                class:active
                aria-pressed={active}
                onclick={() => toggleExcludeGenre(g.id)}
              >
                {#if active}<Ban size={11} />{/if}
                {t(g.label)}
              </button>
            {/each}
          </div>
        </div>
      </div>
    </section>
      </div>
    </details>

    <!-- 6. Live Mix Preview (Full Width) -->
    <section class="sh-card sh-wide">
      <div class="sh-card-head">
        <div>
          <h3><Flame size={15} /> {t('Live Smart Hunt Preview')}</h3>
          <p class="sh-sub">
            {dirty
              ? t('Click "Save & Test Mix" above to preview your unsaved adjustments.')
              : t('A live sample generated from your saved Smart Hunt configuration.')}
          </p>
        </div>
        <button type="button" class="v-btn-ghost sm" onclick={() => (dirty ? save(false) : loadPreview(true))} disabled={previewLoading || saving || !loaded}>
          <RefreshCw size={13} class={previewLoading ? 'sh-spin' : ''} />
          {dirty ? t('Save & Preview') : t('Shuffle Preview')}
        </button>
      </div>

      {#if previewLoading && previewItems.length === 0}
        <div class="sh-preview-row" aria-busy="true">
          {#each Array(8) as _, i (i)}
            <div class="sh-prev-skel skel" aria-hidden="true"></div>
          {/each}
        </div>
      {:else if previewItems.length === 0}
        <p class="sh-preview-empty">{t('No titles matched the current combination. Try loosening country, language, year, or rating filters.')}</p>
      {:else}
        <div class="sh-preview-row">
          {#each previewItems as item (`${item.media_type}:${item.tmdb_id}`)}
            <button type="button" class="sh-prev-card" onclick={() => onInspect?.(item)}>
              <div class="sh-prev-poster">
                {#if item.poster_url}
                  <img src={item.poster_url} alt={item.title} loading="lazy" decoding="async" />
                {:else}
                  <div class="sh-prev-ph">{item.title}</div>
                {/if}
                <span class="sh-prev-type" class:tv={item.media_type === 'tv'}>{item.media_type === 'tv' ? 'TV' : 'MOVIE'}</span>
                {#if item.rating > 0}
                  <span class="sh-prev-rate tnum">★ {fmtNum(Number(item.rating), 1)}</span>
                {/if}
              </div>
              <strong class="sh-prev-title">{item.title}</strong>
              <span class="sh-prev-meta">{item.year || ''}{item.reason ? ` · ${item.reason}` : ''}</span>
            </button>
          {/each}
        </div>
      {/if}
    </section>
  </div>
</div>

<style>
  .sh-page {
    max-width: 1400px;
    margin: 0 auto;
    display: flex;
    flex-direction: column;
    gap: 14px;
    padding-bottom: 24px;
  }
  .sh-hero {
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: 12px;
    padding: 14px 18px;
    border-radius: 16px;
    background: linear-gradient(135deg, rgba(15, 23, 42, 0.92), rgba(30, 41, 59, 0.72));
    border: 1px solid rgba(148, 163, 184, 0.18);
  }
  .sh-hero-l {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 14px;
  }
  .sh-title-row {
    display: flex;
    align-items: center;
    gap: 12px;
  }
  .sh-title-row h2 {
    margin: 2px 0 0;
    font-size: 1.2rem;
    font-weight: 800;
    letter-spacing: -0.02em;
  }
  .sh-badge-ic {
    width: 38px;
    height: 38px;
    border-radius: 11px;
    display: grid;
    place-items: center;
    background: rgba(245, 158, 11, 0.16);
    border: 1px solid rgba(245, 158, 11, 0.38);
    color: #fbbf24;
    flex-shrink: 0;
  }
  .sh-hero-r {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
  }
  .sh-summary-strip {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 10px;
    padding: 10px 14px;
    border-radius: 12px;
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid var(--stroke);
  }
  .sh-sum-lbl {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.74rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    color: var(--muted);
  }
  .sh-sum-chips {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  .sh-sum-chip {
    padding: 3px 9px;
    border-radius: 999px;
    font-size: 0.75rem;
    font-weight: 600;
    background: rgba(56, 189, 248, 0.12);
    border: 1px solid rgba(56, 189, 248, 0.28);
    color: #bae6fd;
  }
  .sh-sum-chip.unsaved {
    background: rgba(245, 158, 11, 0.16);
    border-color: rgba(245, 158, 11, 0.42);
    color: #fde68a;
  }
  .sh-err {
    padding: 10px 14px;
    border-radius: 10px;
    background: var(--coral-soft);
    border: 1px solid rgba(235, 87, 87, 0.4);
    color: var(--coral);
    font-size: 0.84rem;
    font-weight: 600;
  }
  .sh-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 14px;
  }
  .sh-card {
    background: var(--surface, rgba(15, 23, 42, 0.84));
    border: 1px solid var(--stroke);
    border-radius: 16px;
    padding: 18px 20px;
    display: flex;
    flex-direction: column;
    gap: 16px;
    min-width: 0;
  }
  .sh-wide {
    grid-column: 1 / -1;
  }
  .sh-card-head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 12px;
  }
  .sh-card-head h3 {
    margin: 0;
    display: inline-flex;
    align-items: center;
    gap: 8px;
    font-size: 0.98rem;
    font-weight: 700;
  }
  .sh-sub {
    margin: 4px 0 0;
    font-size: 0.8rem;
    color: var(--muted);
    line-height: 1.4;
  }
  .sh-count-pill {
    padding: 3px 9px;
    border-radius: 999px;
    font-size: 0.74rem;
    font-weight: 700;
    background: rgba(99, 102, 241, 0.16);
    border: 1px solid rgba(129, 140, 248, 0.35);
    color: #c7d2fe;
  }
  .sh-block {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .sh-row-between {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    flex-wrap: wrap;
  }
  .sh-lbl {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.82rem;
    font-weight: 700;
    color: var(--ink);
  }
  .sh-num-badge {
    font-size: 0.78rem;
    font-weight: 700;
    color: #7dd3fc;
  }
  .sh-seg-row {
    display: flex;
    align-items: center;
    gap: 6px;
  }
  .sh-seg-row.wrap { flex-wrap: wrap; }
  .sh-seg {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 32px;
    padding: 0 12px;
    border-radius: 9px;
    border: 1px solid var(--stroke);
    background: var(--canvas);
    color: var(--muted);
    font-size: 0.78rem;
    font-weight: 600;
    cursor: pointer;
    transition: all 0.14s ease;
  }
  .sh-seg:hover { border-color: rgba(56, 189, 248, 0.45); color: var(--ink); }
  .sh-seg.active {
    background: rgba(56, 189, 248, 0.18);
    border-color: rgba(56, 189, 248, 0.55);
    color: #e0f2fe;
  }
  .sh-range {
    width: 100%;
    accent-color: #38bdf8;
    cursor: pointer;
  }
  .sh-compact-num {
    max-width: 150px;
  }
  .sh-depth-grid, .sh-pool-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 8px;
  }
  .sh-choice-tile {
    text-align: left;
    padding: 10px 12px;
    border-radius: 11px;
    border: 1px solid var(--stroke);
    background: var(--canvas);
    color: var(--ink);
    cursor: pointer;
    display: flex;
    flex-direction: column;
    gap: 4px;
    transition: all 0.14s ease;
  }
  .sh-choice-tile:hover { border-color: rgba(129, 140, 248, 0.45); }
  .sh-choice-tile.active {
    background: linear-gradient(135deg, rgba(56, 189, 248, 0.14), rgba(99, 102, 241, 0.18));
    border-color: rgba(129, 140, 248, 0.55);
  }
  .sh-tile-top {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
    color: var(--ink);
  }
  .sh-tile-top strong { font-size: 0.82rem; font-weight: 700; }
  .sh-choice-tile span {
    font-size: 0.74rem;
    color: var(--muted);
    line-height: 1.35;
  }
  .sh-hygiene {
    display: flex;
    flex-direction: column;
    gap: 8px;
    margin-top: auto;
  }
  .sh-trow {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 14px;
    padding: 10px 13px;
    border-radius: 11px;
    background: var(--canvas);
    border: 1px solid var(--stroke);
  }
  .sh-trow strong {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.83rem;
    margin-bottom: 2px;
  }
  .sh-hint {
    display: block;
    font-size: 0.75rem;
    color: var(--muted);
    line-height: 1.35;
  }
  .sh-presets {
    display: flex;
    align-items: center;
    gap: 10px;
    flex-wrap: wrap;
  }
  .sh-link {
    background: none;
    border: none;
    color: #7dd3fc;
    font-size: 0.75rem;
    font-weight: 600;
    cursor: pointer;
    padding: 0;
  }
  .sh-link:hover { text-decoration: underline; }
  @media (pointer: coarse) {
    .sh-presets { gap: 4px 6px; }
    .sh-link { min-height: 36px; padding: 0 8px; }
    .sh-range { height: 32px; }
  }
  .sh-pills {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  .sh-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 5px 10px;
    border-radius: 999px;
    font-size: 0.76rem;
    font-weight: 600;
    cursor: pointer;
    background: var(--canvas);
    border: 1px solid var(--stroke);
    color: var(--muted);
    transition: all 0.14s ease;
  }
  .sh-pill:hover { border-color: rgba(129, 140, 248, 0.45); color: var(--ink); }
  .sh-pill.active {
    background: rgba(99, 102, 241, 0.22);
    border-color: rgba(129, 140, 248, 0.58);
    color: #e0e7ff;
  }
  .sh-pill.exclude.active {
    background: rgba(239, 68, 68, 0.18);
    border-color: rgba(248, 113, 113, 0.55);
    color: #fecaca;
  }
  .sh-code {
    font-size: 0.68rem;
    font-weight: 800;
    letter-spacing: 0.04em;
    opacity: 0.8;
  }
  .sh-year-row {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 10px;
    margin-top: 4px;
  }
  .sh-genre-split {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 18px;
  }
  .sh-preview-row {
    display: flex;
    gap: 12px;
    overflow-x: auto;
    padding-bottom: 4px;
  }
  .sh-prev-card {
    flex: 0 0 124px;
    background: transparent;
    border: none;
    padding: 0;
    text-align: left;
    color: var(--ink);
    cursor: pointer;
    display: flex;
    flex-direction: column;
    gap: 5px;
  }
  .sh-prev-poster {
    position: relative;
    aspect-ratio: 2 / 3;
    border-radius: 10px;
    overflow: hidden;
    background: var(--canvas);
    border: 1px solid var(--stroke);
  }
  .sh-prev-poster img {
    width: 100%;
    height: 100%;
    object-fit: cover;
    display: block;
  }
  .sh-prev-ph {
    width: 100%;
    height: 100%;
    display: grid;
    place-items: center;
    padding: 8px;
    font-size: 0.75rem;
    color: var(--muted);
    text-align: center;
  }
  .sh-prev-type {
    position: absolute;
    top: 6px;
    left: 6px;
    padding: 2px 5px;
    border-radius: 5px;
    font-size: 0.62rem;
    font-weight: 800;
    background: rgba(15, 23, 42, 0.82);
    color: #93c5fd;
  }
  .sh-prev-type.tv { color: #c4b5fd; }
  .sh-prev-rate {
    position: absolute;
    bottom: 6px;
    right: 6px;
    padding: 2px 5px;
    border-radius: 5px;
    font-size: 0.65rem;
    font-weight: 700;
    background: rgba(15, 23, 42, 0.85);
    color: #fde68a;
  }
  .sh-prev-title {
    font-size: 0.77rem;
    font-weight: 700;
    line-height: 1.25;
    display: -webkit-box;
    -webkit-line-clamp: 1;
    line-clamp: 1;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }
  .sh-prev-meta {
    font-size: 0.69rem;
    color: var(--muted);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .sh-prev-skel {
    flex: 0 0 124px;
    aspect-ratio: 2 / 3;
    border-radius: 10px;
  }
  .sh-preview-empty {
    margin: 0;
    padding: 16px;
    border-radius: 10px;
    background: var(--canvas);
    border: 1px dashed var(--stroke);
    color: var(--muted);
    font-size: 0.84rem;
    text-align: center;
  }
  :global(.sh-spin) {
    animation: shSpin 0.9s linear infinite;
  }
  @keyframes shSpin {
    from { transform: rotate(0deg); }
    to { transform: rotate(360deg); }
  }
  @media (max-width: 980px) {
    .sh-grid, .sh-genre-split {
      grid-template-columns: 1fr;
    }
  }
  @media (max-width: 600px) {
    .sh-depth-grid, .sh-pool-grid, .sh-year-row {
      grid-template-columns: 1fr;
    }
  }
  .sh-adv-details {
    border-radius: 14px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(15, 23, 42, 0.45);
    padding: 4px;
  }
  .sh-adv-summary {
    display: flex; align-items: center; justify-content: space-between; gap: 10px;
    padding: 12px 14px; cursor: pointer; list-style: none;
    font-size: 0.86rem; font-weight: 700; color: #e2e8f0;
  }
  .sh-adv-summary::-webkit-details-marker { display: none; }
  .sh-adv-summary span:first-child { display: inline-flex; align-items: center; gap: 8px; }
  .sh-adv-hint { font-size: 0.75rem; font-weight: 600; color: #94a3b8; }
  .sh-adv-grid {
    display: grid; grid-template-columns: repeat(auto-fit, minmax(min(340px, 100%), 1fr));
    gap: 14px; padding: 6px 10px 10px;
  }
</style>
