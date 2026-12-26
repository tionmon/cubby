<script lang="ts">
  import type { Snippet } from 'svelte';

  interface Props {
    variant?: 'default' | 'outline' | 'info' | 'success' | 'warning' | 'destructive';
    class?: string;
    children?: Snippet;
  }

  let { variant = 'default', class: className = '', children }: Props = $props();

  const styles: Record<string, string> = {
    default: 'bg-muted text-muted-foreground border-transparent',
    outline: 'bg-transparent text-muted-foreground border-border',
    info: 'bg-blue-500/10 text-info border-blue-500/20',
    success: 'bg-emerald-500/10 text-success border-emerald-500/20',
    warning: 'bg-amber-500/10 text-warning border-amber-500/20',
    destructive: 'bg-red-500/10 text-destructive border-red-500/20',
  };
</script>

<span class={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[11px] font-medium leading-none ${styles[variant]} ${className}`}>
  {@render children?.()}
</span>
