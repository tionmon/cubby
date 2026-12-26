<script lang="ts">
  import type { ViewerProps } from './registry';
  import { calcListRange } from '$lib/virtual';

  let { url, name }: ViewerProps = $props();
  let loading = $state(true);
  let error = $state('');
  let sheets = $state<{ name: string; rows: string[][] }[]>([]);
  let activeIdx = $state(0);
  let scrollTop = $state(0);
  let viewportHeight = $state(500);
  let scrollEl = $state<HTMLDivElement | null>(null);

  const ROW_H = 30;

  let activeRows = $derived(sheets[activeIdx]?.rows || []);
  let colCount = $derived(activeRows.reduce((m, r) => Math.max(m, r.length), 0));
  let range = $derived(calcListRange(activeRows.length, ROW_H, scrollTop, viewportHeight, 10));
  let visibleRows = $derived(activeRows.slice(range.startIndex, range.endIndex));

  $effect(() => {
    const srcUrl = url;
    const fileName = name;
    let cancelled = false;
    loading = true;
    error = '';
    scrollTop = 0;
    if (scrollEl) scrollEl.scrollTop = 0;
    (async () => {
      try {
        const [res, XLSX] = await Promise.all([
          fetch(srcUrl, { credentials: 'same-origin' }),
          import('xlsx'),
        ]);
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const buf = await res.arrayBuffer();
        if (cancelled) return;
        const isDelimitedText = /\.(csv|tsv)$/i.test(fileName);
        const wb = isDelimitedText
          ? XLSX.read(new TextDecoder('utf-8').decode(buf), { type: 'string' })
          : XLSX.read(buf, { type: 'array', codepage: 65001 });
        sheets = wb.SheetNames.map((sheetName) => {
          const ws = wb.Sheets[sheetName];
          const aoa = XLSX.utils.sheet_to_json<unknown[]>(ws, { header: 1, raw: false }) as unknown[][];
          return {
            name: sheetName,
            rows: aoa.map((r) => (Array.isArray(r) ? r.map((c) => (c == null ? '' : String(c))) : [])),
          };
        });
        activeIdx = 0;
        scrollTop = 0;
        if (scrollEl) scrollEl.scrollTop = 0;
        loading = false;
      } catch (e) {
        if (!cancelled) {
          error = e instanceof Error ? e.message : '表格解析失败';
          loading = false;
        }
      }
    })();
    return () => {
      cancelled = true;
    };
  });

  function colLabel(idx: number): string {
    let s = '';
    let n = idx + 1;
    while (n > 0) {
      const rem = (n - 1) % 26;
      s = String.fromCharCode(65 + rem) + s;
      n = Math.floor((n - 1) / 26);
    }
    return s;
  }
</script>

<div class="flex flex-col h-full w-full">
  {#if sheets.length > 1}
    <div class="flex items-center gap-1 border-b border-border px-3 py-1.5 bg-surface/60 overflow-x-auto">
      {#each sheets as sh, idx}
        <button
          type="button"
          onclick={() => {
            activeIdx = idx;
            scrollTop = 0;
            if (scrollEl) scrollEl.scrollTop = 0;
          }}
          class={[
            'px-2.5 py-1 rounded text-xs font-medium cursor-pointer transition-colors',
            idx === activeIdx ? 'bg-primary text-primary-foreground' : 'text-muted-foreground hover:bg-accent',
          ]}
        >
          {sh.name} ({sh.rows.length})
        </button>
      {/each}
    </div>
  {/if}

  {#if loading}
    <div class="py-16 text-center text-sm text-muted-foreground">正在解析电子表格…</div>
  {:else if error}
    <div class="py-16 text-center text-sm text-destructive">{error}</div>
  {:else if activeRows.length === 0}
    <div class="py-16 text-center text-sm text-muted-foreground">空工作表</div>
  {:else}
    <div
      bind:this={scrollEl}
      bind:clientHeight={viewportHeight}
      onscroll={(e) => (scrollTop = (e.currentTarget as HTMLDivElement).scrollTop)}
      class="flex-1 overflow-auto bg-background text-xs font-mono"
    >
      <div style={`height:${range.totalHeight + ROW_H}px; position:relative;`}>
        <table class="border-collapse w-max min-w-full">
          <thead class="sticky top-0 z-10 bg-surface border-b border-border">
            <tr style={`height:${ROW_H}px`}>
              <th class="w-12 border-r border-border px-2 text-right text-muted-foreground">#</th>
              {#each Array(colCount) as _, ci}
                <th class="min-w-28 border-r border-border px-2 text-left font-medium text-muted-foreground">{colLabel(ci)}</th>
              {/each}
            </tr>
          </thead>
          <tbody style={`transform: translateY(${range.offsetTop}px);`}>
            {#each visibleRows as row, ri}
              <tr class="border-b border-border/60 hover:bg-accent/50" style={`height:${ROW_H}px`}>
                <td class="border-r border-border px-2 text-right text-muted-foreground">{range.startIndex + ri + 1}</td>
                {#each Array(colCount) as _, ci}
                  <td class="border-r border-border/60 px-2 max-w-xs truncate">{row[ci] ?? ''}</td>
                {/each}
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </div>
  {/if}
</div>
