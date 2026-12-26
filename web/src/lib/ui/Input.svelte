<script lang="ts">
  import type { HTMLInputAttributes } from 'svelte/elements';

  interface Props extends HTMLInputAttributes {
    value?: string | number;
    ref?: HTMLInputElement | null;
  }

  let {
    value = $bindable(),
    ref = $bindable(null),
    class: className = '',
    ...rest
  }: Props = $props();
</script>

<input
  bind:this={ref}
  bind:value
  class={`h-8.5 w-full rounded-[var(--radius)] border border-input bg-background px-3 text-sm text-foreground placeholder:text-muted-foreground transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50 ${className}`}
  {...rest}
/>
