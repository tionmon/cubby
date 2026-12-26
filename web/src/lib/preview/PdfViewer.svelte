<script lang="ts">
  import type { ViewerProps } from './registry';
  import Button from '$lib/ui/Button.svelte';

  let { url }: ViewerProps = $props();
  let canvasEl = $state<HTMLCanvasElement | null>(null);
  let loading = $state(true);
  let error = $state('');
  let pageNum = $state(1);
  let numPages = $state(0);
  let scale = $state(1.25);

  let pdfDoc = $state.raw<{ numPages: number; getPage: (n: number) => Promise<any>; destroy?: () => void } | null>(null);
  let renderTask: { cancel: () => void; promise: Promise<void> } | null = null;
  let renderSeq = 0;

  async function renderPage(n: number, sc: number) {
    const doc = pdfDoc;
    const canvas = canvasEl;
    if (!doc || !canvas) return;
    const seq = ++renderSeq;
    const prev = renderTask;
    if (prev) {
      renderTask = null;
      try {
        prev.cancel();
      } catch {}
      await prev.promise.catch(() => {});
    }
    if (seq !== renderSeq || doc !== pdfDoc || canvas !== canvasEl) return;
    try {
      const page = await doc.getPage(n);
      if (seq !== renderSeq || doc !== pdfDoc || canvas !== canvasEl) return;
      const viewport = page.getViewport({ scale: sc });
      const ctx = canvas.getContext('2d');
      if (!ctx) return;
      const dpr = window.devicePixelRatio || 1;
      canvas.width = Math.floor(viewport.width * dpr);
      canvas.height = Math.floor(viewport.height * dpr);
      canvas.style.width = `${viewport.width}px`;
      canvas.style.height = `${viewport.height}px`;
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      const task = page.render({ canvasContext: ctx, viewport });
      renderTask = task;
      await task.promise;
      if (renderTask === task) renderTask = null;
    } catch (e: any) {
      if (e?.name === 'RenderingCancelledException') return;
      if (seq === renderSeq) {
        error = e instanceof Error ? e.message : 'PDF 渲染失败';
      }
    }
  }

  $effect(() => {
    const srcUrl = url;
    let cancelled = false;
    loading = true;
    error = '';
    numPages = 0;
    pageNum = 1;
    pdfDoc = null;
    (async () => {
      try {
        const pdfjs = await import('pdfjs-dist');
        pdfjs.GlobalWorkerOptions.workerSrc = new URL(
          'pdfjs-dist/build/pdf.worker.min.mjs',
          import.meta.url,
        ).toString();
        const doc = await pdfjs.getDocument({ url: srcUrl, withCredentials: true }).promise;
        if (cancelled) {
          (doc as { destroy?: () => void }).destroy?.();
          return;
        }
        pdfDoc = doc;
        numPages = doc.numPages;
        pageNum = 1;
        loading = false;
      } catch (e) {
        if (!cancelled) {
          error = e instanceof Error ? e.message : 'PDF 加载失败';
          loading = false;
        }
      }
    })();
    return () => {
      cancelled = true;
      renderSeq++;
      if (renderTask) {
        try {
          renderTask.cancel();
        } catch {}
        renderTask = null;
      }
      pdfDoc?.destroy?.();
      pdfDoc = null;
    };
  });

  $effect(() => {
    const doc = pdfDoc;
    const canvas = canvasEl;
    const n = pageNum;
    const sc = scale;
    if (!loading && doc && canvas) {
      void renderPage(n, sc);
    }
  });
</script>

<div class="flex flex-col h-full w-full">
  <div class="flex items-center justify-center gap-2 border-b border-border px-3 py-1.5 bg-surface/60 text-xs">
    <Button size="sm" variant="ghost" disabled={pageNum <= 1} onclick={() => pageNum--}>上一页</Button>
    <span class="font-mono text-muted-foreground">{pageNum} / {numPages || '—'}</span>
    <Button size="sm" variant="ghost" disabled={pageNum >= numPages} onclick={() => pageNum++}>下一页</Button>
    <span class="mx-2 text-border">|</span>
    <Button size="sm" variant="ghost" onclick={() => (scale = Math.max(0.5, +(scale - 0.25).toFixed(2)))}>−</Button>
    <span class="font-mono text-muted-foreground">{Math.round(scale * 100)}%</span>
    <Button size="sm" variant="ghost" onclick={() => (scale = Math.min(3, +(scale + 0.25).toFixed(2)))}>+</Button>
  </div>
  <div class="flex-1 overflow-auto flex justify-center p-4 bg-muted/30">
    {#if loading}
      <div class="py-16 text-sm text-muted-foreground">正在加载 PDF…</div>
    {:else if error}
      <div class="py-16 text-sm text-destructive">{error}</div>
    {:else}
      <canvas bind:this={canvasEl} class="shadow-md rounded bg-white"></canvas>
    {/if}
  </div>
</div>
