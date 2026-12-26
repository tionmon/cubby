<script lang="ts">
  import type { ViewerProps } from './registry';
  import { hydrateMarkdownContainer, renderMarkdown } from '$lib/markdown';
  import { theme } from '$lib/theme.svelte';
  import Button from '$lib/ui/Button.svelte';

  let { url, name, saveUrl, readOnly = false, onSaved }: ViewerProps = $props();
  let mode = $state<'render' | 'edit'>('render');
  let html = $state('');
  let loading = $state(true);
  let error = $state('');
  let articleEl = $state<HTMLElement | null>(null);
  let CodeEditorComp = $state<any>(null);
  let reloadTick = $state(0);

  $effect(() => {
    void url;
    mode = 'render';
  });

  $effect(() => {
    const srcUrl = url;
    const tick = reloadTick;
    let cancelled = false;
    loading = true;
    error = '';
    (async () => {
      try {
        const res = await fetch(srcUrl, {
          credentials: 'same-origin',
          cache: tick > 0 ? 'no-cache' : 'default',
        });
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const md = await res.text();
        if (cancelled) return;
        const rendered = await renderMarkdown(md);
        if (cancelled) return;
        html = rendered;
        loading = false;
      } catch (e) {
        if (!cancelled) {
          error = e instanceof Error ? e.message : 'Markdown 加载失败';
          loading = false;
        }
      }
    })();
    return () => {
      cancelled = true;
    };
  });

  $effect(() => {
    const el = articleEl;
    const rendered = html;
    const curMode = mode;
    const isDark = theme.resolved === 'dark';
    if (curMode !== 'render' || !el || !rendered) return;
    void hydrateMarkdownContainer(el, isDark);
  });

  function handleSaved() {
    reloadTick++;
    onSaved?.();
  }

  async function switchToEdit() {
    if (!CodeEditorComp) {
      CodeEditorComp = (await import('./CodeViewer.svelte')).default;
    }
    mode = 'edit';
  }
</script>

<div class="flex flex-col h-full w-full">
  {#if saveUrl && !readOnly}
    <div class="flex items-center justify-end gap-1.5 border-b border-border px-3 py-1.5 bg-surface/60">
      <Button size="sm" variant={mode === 'render' ? 'primary' : 'ghost'} onclick={() => (mode = 'render')}>预览</Button>
      <Button size="sm" variant={mode === 'edit' ? 'primary' : 'ghost'} onclick={switchToEdit}>编辑</Button>
    </div>
  {/if}

  {#if mode === 'edit' && CodeEditorComp}
    {@const Editor = CodeEditorComp}
    <div class="flex-1 overflow-hidden">
      <Editor {url} {name} {saveUrl} {readOnly} onSaved={handleSaved} />
    </div>
  {:else if loading}
    <div class="py-16 text-center text-sm text-muted-foreground">正在渲染 Markdown…</div>
  {:else if error}
    <div class="py-16 text-center text-sm text-destructive">{error}</div>
  {:else}
    <div class="flex-1 overflow-auto p-6 bg-background">
      <article bind:this={articleEl} class="mx-auto max-w-3xl cubby-md">
        {@html html}
      </article>
    </div>
  {/if}
</div>
