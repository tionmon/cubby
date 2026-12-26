<script lang="ts">
  import type { ViewerProps } from './registry';

  let { url }: ViewerProps = $props();
  let containerEl = $state<HTMLDivElement | null>(null);
  let loading = $state(true);
  let error = $state('');

  $effect(() => {
    const srcUrl = url;
    const host = containerEl;
    if (!host) return;
    let cancelled = false;
    loading = true;
    error = '';
    (async () => {
      try {
        const [res, docx] = await Promise.all([
          fetch(srcUrl, { credentials: 'same-origin' }),
          import('docx-preview'),
        ]);
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const buf = await res.arrayBuffer();
        if (cancelled) return;
        host.innerHTML = '';
        await docx.renderAsync(buf, host, undefined, {
          inWrapper: true,
          ignoreWidth: false,
          ignoreHeight: true,
        });
        if (cancelled) return;
        loading = false;
      } catch (e) {
        if (!cancelled) {
          error = e instanceof Error ? e.message : 'DOCX 渲染失败';
          loading = false;
        }
      }
    })();
    return () => {
      cancelled = true;
    };
  });
</script>

<div class="h-full w-full overflow-auto bg-muted/30 p-4">
  {#if loading}
    <div class="py-16 text-center text-sm text-muted-foreground">正在解析 DOCX 文档…</div>
  {/if}
  {#if error}
    <div class="py-16 text-center text-sm text-destructive">{error}</div>
  {/if}
  <div bind:this={containerEl} class="mx-auto max-w-4xl bg-white text-neutral-900 rounded-lg shadow-sm overflow-x-auto"></div>
</div>
