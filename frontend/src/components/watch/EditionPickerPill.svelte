<script>
  import { Layers, Check } from '@lucide/svelte';
  import { formatBytes } from '../../lib/format.js';
  import { t } from '../../lib/i18n.svelte.js';

  let {
    slots = [],
    editions = null,
    variants = null,
    selected = null,
    selectedKey = '',
    compact = false,
    showUnavailable = false,
    alwaysShow = false,
    onSelect = null,
  } = $props();

  function itemKeyFor(raw, idx) {
    if (!raw || typeof raw !== 'object') return `slot:${idx}`;
    const root = String(raw.root_id || '').trim();
    const rel = String(raw.rel_path || raw.file_path || raw.path || '').trim();
    if (rel) return `${root}::${rel}`;
    if (raw.id !== undefined && raw.id !== null && raw.id !== '') return `id:${raw.id}`;
    return `label:${raw.label || raw.edition || raw.variant || idx}`;
  }

  function buildDisplayLabel(raw) {
    const edition = String(raw.edition || '').trim();
    const hasSpecialEdition = edition && edition.toLowerCase() !== 'standard';
    const qualityOrLabel = String(
      raw.label || raw.measured_quality || raw.variant || raw.resolution || '',
    ).trim();

    if (hasSpecialEdition && qualityOrLabel) {
      if (qualityOrLabel.toLowerCase().includes(edition.toLowerCase())) {
        return qualityOrLabel;
      }
      return `${edition} · ${qualityOrLabel}`;
    }
    if (hasSpecialEdition) return edition;
    if (qualityOrLabel) return qualityOrLabel;

    const ext = String(raw.ext || '').trim().toUpperCase();
    return ext ? `${t('Original')} (${ext})` : t('Original');
  }

  function buildMetaDetail(raw) {
    const parts = [];
    const ext = String(
      raw.ext ||
        ((raw.rel_path || raw.file_path || '').includes('.')
          ? String(raw.rel_path || raw.file_path).split('.').pop()
          : ''),
    )
      .trim()
      .toUpperCase();
    if (ext) parts.push(ext);
    const bytes = Number(raw.size_bytes ?? raw.file_size_bytes ?? 0) || 0;
    if (bytes > 0) parts.push(formatBytes(bytes));
    return parts.join(' · ');
  }

  const normalizedEditions = $derived.by(() => {
    const source = Array.isArray(editions)
      ? editions
      : Array.isArray(variants)
        ? variants
        : Array.isArray(slots)
          ? slots
          : [];

    return source
      .map((raw, idx) => {
        if (!raw || typeof raw !== 'object') return null;
        const relPath = String(raw.rel_path || raw.file_path || raw.path || '').trim();
        const available =
          raw.status === 'available' ||
          Boolean(relPath) ||
          (raw.status === undefined && raw.file_path === undefined);
        return {
          key: itemKeyFor(raw, idx),
          raw,
          label: buildDisplayLabel(raw),
          detail: buildMetaDetail(raw),
          available,
          relPath,
          rootId: String(raw.root_id || '').trim(),
        };
      })
      .filter((entry) => entry && (showUnavailable || entry.available));
  });

  const activeKey = $derived.by(() => {
    if (selectedKey) return String(selectedKey);
    if (selected && typeof selected === 'object') {
      return itemKeyFor(selected, 0);
    }
    const firstAvail = normalizedEditions.find((e) => e.available);
    return firstAvail ? firstAvail.key : normalizedEditions[0]?.key || '';
  });

  const shouldRender = $derived(
    alwaysShow ? normalizedEditions.length >= 1 : normalizedEditions.length > 1,
  );

  function handleSelect(entry, index, event) {
    event?.stopPropagation?.();
    if (!entry.available) return;
    onSelect?.(entry.raw, index);
  }

  function handleGroupKeydown(event) {
    if (event.key !== 'ArrowRight' && event.key !== 'ArrowLeft') return;
    const enabled = normalizedEditions.filter((e) => e.available);
    if (enabled.length < 2) return;
    event.preventDefault();
    const curIdx = Math.max(
      0,
      enabled.findIndex((e) => e.key === activeKey),
    );
    const dir = event.key === 'ArrowRight' ? 1 : -1;
    const next = enabled[(curIdx + dir + enabled.length) % enabled.length];
    const fullIdx = normalizedEditions.findIndex((e) => e.key === next.key);
    onSelect?.(next.raw, fullIdx);
    const buttons = event.currentTarget?.querySelectorAll?.('button:not(:disabled)');
    const nextBtnIdx = (curIdx + dir + enabled.length) % enabled.length;
    buttons?.[nextBtnIdx]?.focus?.();
  }
</script>

{#if shouldRender}
  <div
    class="epp-bar"
    class:compact
    role="radiogroup"
    tabindex="-1"
    aria-label={t('Movie edition')}
    onkeydown={handleGroupKeydown}
  >
    {#if !compact}
      <span class="epp-prefix">
        <Layers size={12} />
        <span>{t('Edition')}</span>
      </span>
    {/if}

    <div class="epp-pills">
      {#each normalizedEditions as entry, idx (entry.key)}
        {@const isActive = entry.key === activeKey}
        <button
          type="button"
          role="radio"
          class="epp-pill"
          class:active={isActive}
          aria-checked={isActive}
          disabled={!entry.available}
          title={entry.detail ? `${entry.label} (${entry.detail})` : entry.label}
          onclick={(e) => handleSelect(entry, idx, e)}
        >
          {#if isActive}
            <Check size={11} />
          {/if}
          <span class="epp-lbl">{entry.label}</span>
          {#if !compact && entry.detail}
            <span class="epp-meta tnum">{entry.detail}</span>
          {/if}
        </button>
      {/each}
    </div>
  </div>
{/if}

<style>
  .epp-bar {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    padding: 4px 6px;
    border-radius: 999px;
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid rgba(148, 163, 184, 0.18);
    max-width: 100%;
  }

  .epp-bar.compact {
    padding: 2px 3px;
    gap: 4px;
    background: rgba(9, 13, 22, 0.84);
  }

  .epp-prefix {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding-left: 6px;
    font-size: 0.72rem;
    font-weight: 700;
    letter-spacing: 0.06em;
    text-transform: uppercase;
    color: #a5b4fc;
  }

  .epp-pills {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    flex-wrap: wrap;
  }

  .epp-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 4px 10px;
    border-radius: 999px;
    border: 1px solid transparent;
    background: rgba(30, 41, 59, 0.55);
    color: #cbd5e1;
    font-size: 0.76rem;
    font-weight: 600;
    cursor: pointer;
    transition: background 0.14s ease, color 0.14s ease, border-color 0.14s ease;
  }

  .epp-bar.compact .epp-pill {
    padding: 2px 8px;
    font-size: 0.7rem;
  }

  .epp-pill:hover:not(:disabled) {
    background: rgba(51, 65, 85, 0.85);
    color: #f8fafc;
  }

  .epp-pill.active {
    background: rgba(79, 70, 229, 0.34);
    border-color: rgba(129, 140, 248, 0.6);
    color: #eef2ff;
  }

  .epp-pill:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .epp-meta {
    font-size: 0.68rem;
    font-weight: 500;
    color: #94a3b8;
  }

  .epp-pill.active .epp-meta {
    color: #c7d2fe;
  }

  @media (pointer: coarse) {
    .epp-pill,
    .epp-bar.compact .epp-pill {
      min-height: 40px;
    }
  }
</style>
