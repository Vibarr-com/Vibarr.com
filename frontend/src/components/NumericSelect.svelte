<script module>
  /** The number typed so far, or null while it is not one the box accepts yet. */
  export function typedValue(raw, min, max) {
    if (raw === '') return null;
    const n = Number(raw);
    return n >= min && n <= max ? n : null;
  }
</script>

<script>
  import { t } from '../lib/i18n.svelte.js';

  let {
    id,
    name,
    value = $bindable(0),
    options = [],
    min = 0,
    max = 100000,
    step = 1,
    unit = '',
    customLabel = 'Custom…',
    onchange = undefined,
  } = $props();

  let customMode = $state(false);
  let isPreset = $derived(options.some((o) => Number(o.value) === Number(value)));
  let showCustom = $derived(customMode || !isPreset);
  let selectValue = $derived(showCustom ? '__custom__' : String(value));

  function onSelectChange(e) {
    const raw = e.currentTarget.value;
    if (raw === '__custom__') {
      customMode = true;
      return;
    }
    customMode = false;
    value = Number(raw);
    onchange?.(value);
  }

  function clampAndCommit(input) {
    let n = input.value === '' ? min : Number(input.value);
    if (Number.isNaN(n)) n = min;
    if (n < min) n = min;
    if (n > max) n = max;
    value = n;
    input.value = String(n);
    onchange?.(value);
  }

  function onCustomInput(e) {
    const n = typedValue(e.currentTarget.value, min, max);
    if (n === null) return;
    value = n;
    onchange?.(n);
  }

  function onCustomBlur(e) {
    clampAndCommit(e.currentTarget);
  }

  function onCustomKeyDown(e) {
    if (e.key === 'Enter') {
      clampAndCommit(e.currentTarget);
    }
  }
</script>

<div class="num-sel-wrap">
  <select
    id={id}
    name={name}
    class="v-input tnum"
    value={selectValue}
    onchange={onSelectChange}
  >
    {#each options as opt}
      <option value={String(opt.value)}>{t(opt.label)}</option>
    {/each}
    <option value="__custom__">{t(customLabel)}</option>
  </select>

  {#if showCustom}
    <div class="num-custom-row">
      <input
        id={`${id}-custom`}
        name={`${name}_custom`}
        class="v-input tnum num-custom-in"
        type="number"
        {min}
        {max}
        {step}
        value={value}
        oninput={onCustomInput}
        onblur={onCustomBlur}
        onkeydown={onCustomKeyDown}
        placeholder={`${t('Enter value')} (${min}–${max})`}
      />
      {#if unit}
        <span class="num-unit">{unit}</span>
      {/if}
    </div>
  {/if}
</div>

<style>
  .num-sel-wrap {
    display: flex;
    flex-direction: column;
    gap: 8px;
    width: 100%;
  }
  .num-custom-row {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .num-custom-in {
    flex: 1;
    border-color: rgba(99, 102, 241, 0.45) !important;
  }
  .num-unit {
    font-size: 0.78rem;
    font-weight: 600;
    color: var(--muted);
    white-space: nowrap;
  }
</style>
