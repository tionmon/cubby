<script lang="ts">
  import type { ViewerProps } from './registry';
  import Button from '$lib/ui/Button.svelte';

  let { url, name }: ViewerProps = $props();
  let srcdoc = $state('');
  let raw = $state('');
  let showSource = $state(false);
  let loading = $state(true);
  let error = $state('');

  $effect(() => {
    const srcUrl = url;
    let cancelled = false;
    loading = true;
    error = '';
    (async () => {
      try {
        const [res, dompurifyMod] = await Promise.all([
          fetch(srcUrl, { credentials: 'same-origin' }),
          import('dompurify'),
        ]);
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const text = await res.text();
        if (cancelled) return;
        raw = text;
        // Strict DOMPurify sanitization before putting into sandbox iframe WITHOUT allow-same-origin!
        const cleaned = dompurifyMod.default.sanitize(text, {
          USE_PROFILES: { html: true, svg: true, svgFilters: true },
          FORBID_TAGS: ['script', 'object', 'embed', 'form'],
          FORBID_ATTR: ['onerror', 'onload', 'onclick', 'onmouseover'],
        });
        srcdoc = `<!doctype html><html><head><meta charset="utf-8"><style>body{margin:16px;font-family:system-ui,sans-serif;}</style></head><body>${cleaned}</body></html>`;
        loading = false;
      } catch (e) {
        if (!cancelled) {
          error = e instanceof Error ? e.message : '加载失败';
          loading = false;
        }
      }
    })();
    return () => {
      cancelled = true;
    };
  });
</script>

<div class="flex flex-col h-full w-full">
  <div class="flex items-center justify-between border-b border-border px-3 py-1.5 bg-surface/60 text-xs">
    <span class="text-muted-foreground">安全沙箱预览（已剥离脚本并禁用同源权限）</span>
    <Button size="sm" variant="ghost" onclick={() => (showSource = !showSource)}>
      {showSource ? '沙箱视图' : '查看源码'}
    </Button>
  </div>
  {#if loading}
    <div class="py-16 text-center text-sm text-muted-foreground">正在安全净化内容…</div>
  {:else if error}
    <div class="py-16 text-center text-sm text-destructive">{error}</div>
  {:else if showSource}
    <pre class="flex-1 overflow-auto p-4 text-xs font-mono bg-background whitespace-pre-wrap">{raw}</pre>
  {:else}
    <!-- Strictly sandbox="" with NO allow-same-origin and NO allow-scripts -->
    <iframe title={name} sandbox="" {srcdoc} class="flex-1 w-full bg-white border-0"></iframe>
  {/if}
</div>
