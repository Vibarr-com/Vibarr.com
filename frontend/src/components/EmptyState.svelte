<script>
  // The one look for "nothing here yet": icon tile, short title, one helpful line, optional actions.
  let { icon: Icon = null, title = '', text = '', children = null } = $props();
</script>

<div class="v-empty">
  {#if Icon}<div class="v-empty-ic"><Icon size={26} /></div>{/if}
  {#if title}<h4>{title}</h4>{/if}
  {#if text}<p>{text}</p>{/if}
  {#if children}<div class="v-empty-acts">{@render children()}</div>{/if}
</div>

<style>
  .v-empty {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 10px;
    padding: 48px 20px;
    text-align: center;
    color: var(--muted);
  }
  .v-empty-ic {
    width: 48px;
    height: 48px;
    border-radius: 13px;
    display: grid;
    place-items: center;
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.2), rgba(56, 189, 248, 0.14));
    border: 1px solid rgba(129, 140, 248, 0.34);
    color: var(--indigo-text);
  }
  h4 { margin: 0; font-size: 1rem; color: var(--text); }
  p { margin: 0; font-size: 0.84rem; line-height: 1.5; max-width: 480px; }
  .v-empty-acts { display: flex; gap: 10px; flex-wrap: wrap; justify-content: center; margin-top: 4px; }
</style>
