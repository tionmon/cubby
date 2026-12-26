<script lang="ts">
  import type { ViewerProps } from './registry';
  import Button from '$lib/ui/Button.svelte';

  let { url, name }: ViewerProps = $props();
  let scale = $state(1);
  let rotate = $state(0);

  $effect(() => {
    void url;
    scale = 1;
    rotate = 0;
  });

  function reset() {
    scale = 1;
    rotate = 0;
  }
</script>

<div class="flex flex-col h-full w-full">
  <div class="flex items-center justify-center gap-1.5 border-b border-border px-3 py-1.5 bg-surface/60">
    <Button size="sm" variant="ghost" onclick={() => (scale = Math.max(0.25, +(scale - 0.25).toFixed(2)))}>−</Button>
    <span class="text-xs font-mono w-12 text-center text-muted-foreground">{Math.round(scale * 100)}%</span>
    <Button size="sm" variant="ghost" onclick={() => (scale = Math.min(4, +(scale + 0.25).toFixed(2)))}>+</Button>
    <Button size="sm" variant="ghost" onclick={() => (rotate = (rotate + 90) % 360)}>旋转</Button>
    <Button size="sm" variant="ghost" onclick={reset}>重置</Button>
  </div>
  <div class="flex-1 overflow-auto flex items-center justify-center p-4 bg-muted/30">
    <img
      src={url}
      alt={name}
      class="max-w-full max-h-[75vh] object-contain transition-transform duration-150 rounded"
      style={`transform: scale(${scale}) rotate(${rotate}deg)`}
    />
  </div>
</div>
