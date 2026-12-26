<script lang="ts">
  interface Props {
    class?: string;
  }
  let { class: className = 'h-4 w-full' }: Props = $props();
</script>

<div class={`animate-pulse rounded-[calc(var(--radius)-2px)] bg-muted ${className}`}></div>
