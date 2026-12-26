<script lang="ts">
  import type { Snippet } from 'svelte';

  interface Props {
    open?: boolean;
    side?: 'left' | 'right';
    onClose?: () => void;
    children?: Snippet;
  }

  let { open = $bindable(false), side = 'left', onClose, children }: Props = $props();

  function close() {
    open = false;
    onClose?.();
  }
</script>

{#if open}
  <div
    class={['fixed inset-0 z-50 flex bg-black/45 backdrop-blur-[1px]', side === 'right' && 'justify-end']}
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
    <div class="h-full w-72 max-w-[85vw] bg-sidebar border-r border-sidebar-border shadow-xl overflow-y-auto">
      {@render children?.()}
    </div>
  </div>
{/if}
