<script lang="ts">
  import type { Snippet } from 'svelte';
  import type { HTMLButtonAttributes } from 'svelte/elements';

  interface Props extends HTMLButtonAttributes {
    variant?: 'primary' | 'secondary' | 'outline' | 'ghost' | 'destructive';
    size?: 'sm' | 'md' | 'lg' | 'icon';
    children?: Snippet;
  }

  let {
    variant = 'secondary',
    size = 'md',
    class: className = '',
    type = 'button',
    children,
    ...rest
  }: Props = $props();

  const variantClasses: Record<string, string> = {
    primary: 'bg-primary text-primary-foreground hover:opacity-90 shadow-xs',
    secondary: 'bg-secondary text-secondary-foreground hover:bg-accent border border-border',
    outline: 'bg-transparent text-foreground border border-border hover:bg-accent',
    ghost: 'bg-transparent text-foreground hover:bg-accent',
    destructive: 'bg-destructive text-destructive-foreground hover:opacity-90',
  };

  const sizeClasses: Record<string, string> = {
    sm: 'h-7 px-2.5 text-xs gap-1.5 rounded-[calc(var(--radius)-2px)]',
    md: 'h-8.5 px-3 text-sm gap-2 rounded-[var(--radius)]',
    lg: 'h-10 px-4 text-sm gap-2 rounded-[var(--radius)]',
    icon: 'h-8 w-8 p-0 justify-center rounded-[calc(var(--radius)-2px)]',
  };
</script>

<button
  {type}
  class={`inline-flex items-center justify-center font-medium transition-colors select-none cursor-pointer disabled:opacity-50 disabled:pointer-events-none focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring ${variantClasses[variant]} ${sizeClasses[size]} ${className}`}
  {...rest}
>
  {@render children?.()}
</button>
