<script lang="ts">
  import type { Snippet } from 'svelte';

  interface Props {
    open?: boolean;
    onClose?: () => void;
    title?: string;
    description?: string;
    maxWidth?: string;
    children?: Snippet;
  }

  let {
    open = $bindable(false),
    onClose,
    title = '',
    description = '',
    maxWidth = 'max-w-lg',
    children,
  }: Props = $props();

  function close() {
    open = false;
    onClose?.();
  }

  function handleKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape' && open) close();
  }
</script>

<svelte:window onkeydown={handleKeydown} />

{#if open}
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4 backdrop-blur-[2px]"
    role="dialog"
    aria-modal="true"
    tabindex="-1"
    onclick={(e) => {
      if (e.target === e.currentTarget) close();
    }}
    onkeydown={(e) => {
      if (e.key === 'Escape') close();
    }}
  >
    <div
      class={`w-full ${maxWidth} rounded-[var(--radius)] border border-border bg-card text-card-foreground shadow-xl ring-4 ring-neutral-200/80 dark:ring-neutral-800/80 overflow-hidden`}
    >
      {#if title}
        <div class="flex items-start justify-between gap-3 border-b border-border px-5 py-3.5">
          <div>
            <h2 class="text-sm font-semibold text-foreground">{title}</h2>
            {#if description}
              <p class="mt-0.5 text-xs text-muted-foreground">{description}</p>
            {/if}
          </div>
          <button
            type="button"
            onclick={close}
            aria-label="关闭"
            class="rounded-md p-1 text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
          >
            ✕
          </button>
        </div>
      {/if}
      <div class="p-5 max-h-[80vh] overflow-y-auto">
        {@render children?.()}
      </div>
    </div>
  </div>
{/if}
