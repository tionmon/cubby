<script lang="ts">
  import type { ViewerProps } from './registry';

  let { url, name, kind }: ViewerProps = $props();
</script>

<div class="flex items-center justify-center h-full w-full p-6 bg-muted/20">
  {#if kind === 'audio'}
    <div class="w-full max-w-md rounded-[var(--radius)] border border-border bg-card p-6 space-y-3 text-center">
      <div class="text-sm font-medium truncate">{name}</div>
      <!-- svelte-ignore a11y_media_has_caption -->
      <audio src={url} controls class="w-full"></audio>
    </div>
  {:else}
    <!-- svelte-ignore a11y_media_has_caption -->
    <video src={url} controls class="max-w-full max-h-[78vh] rounded-lg bg-black shadow-lg"></video>
  {/if}
</div>
