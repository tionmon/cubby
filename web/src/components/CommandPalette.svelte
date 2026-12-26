<script lang="ts">
  import { api } from '$lib/api';
  import { appStore } from '$lib/auth.svelte';
  import { router } from '$lib/router.svelte';
  import type { Entry, Memo, Share } from '$lib/types';
  import { Search, HardDrive, StickyNote, Share2, File, KeyRound, FolderInput } from '@lucide/svelte';

  interface Props {
    open?: boolean;
    onAction?: (action: 'code' | 'dropzone' | 'memo') => void;
  }

  let { open = $bindable(false), onAction }: Props = $props();
  let query = $state('');
  let inputEl = $state<HTMLInputElement | null>(null);
  let loading = $state(false);
  let memos = $state<Memo[]>([]);
  let shares = $state<Share[]>([]);
  let files = $state<Entry[]>([]);
  let searchSeq = 0;

  $effect(() => {
    if (open) {
      queueMicrotask(() => inputEl?.focus());
    } else {
      searchSeq++;
      loading = false;
      query = '';
      memos = [];
      shares = [];
      files = [];
    }
  });

  $effect(() => {
    const q = query.trim();
    if (!open || !q) {
      searchSeq++;
      loading = false;
      memos = [];
      shares = [];
      files = [];
      return;
    }
    const reqId = ++searchSeq;
    const t = setTimeout(async () => {
      loading = true;
      try {
        const res = await api<{ memos: Memo[]; shares: Share[]; files: Entry[] }>(
          `/api/search?q=${encodeURIComponent(q)}`,
        );
        if (!open || reqId !== searchSeq) return;
        memos = res.memos || [];
        shares = res.shares || [];
        files = res.files || [];
      } catch {
        if (!open || reqId !== searchSeq) return;
      } finally {
        if (reqId === searchSeq) loading = false;
      }
    }, 180);
    return () => {
      clearTimeout(t);
    };
  });

  function handleKey(e: KeyboardEvent) {
    if (e.key === 'Escape' && open) {
      open = false;
    }
  }

  function buildFolderUrl(mid: string, parent: string): string {
    const clean = parent.replace(/^\/+|\/+$/g, '');
    const encodedMount = encodeURIComponent(mid);
    if (!clean) return `/files/${encodedMount}`;
    return `/files/${encodedMount}/${clean.split('/').filter(Boolean).map(encodeURIComponent).join('/')}`;
  }

  function go(p: string) {
    open = false;
    router.push(p);
  }
</script>

<svelte:window onkeydown={handleKey} />

{#if open}
  <div
    class="fixed inset-0 z-50 flex items-start justify-center bg-black/45 pt-[12vh] px-4 backdrop-blur-[2px]"
    role="dialog"
    aria-modal="true"
    tabindex="-1"
    onclick={(e) => {
      if (e.target === e.currentTarget) open = false;
    }}
    onkeydown={(e) => {
      if (e.key === 'Escape') open = false;
    }}
  >
    <div class="w-full max-w-xl rounded-[var(--radius)] border border-border bg-card shadow-2xl ring-4 ring-neutral-200/80 dark:ring-neutral-800/80 overflow-hidden">
      <div class="flex items-center gap-2.5 border-b border-border px-4 h-12">
        <Search size={16} class="text-muted-foreground shrink-0" />
        <input
          bind:this={inputEl}
          bind:value={query}
          placeholder="搜索笔记、文件、分享，或快速跳转挂载目录…"
          class="flex-1 bg-transparent text-sm outline-none placeholder:text-muted-foreground"
        />
        <kbd class="rounded border border-border px-1.5 py-0.5 text-[10px] font-mono text-muted-foreground">ESC</kbd>
      </div>

      <div class="max-h-96 overflow-y-auto p-2 text-xs space-y-3">
        {#if !query.trim()}
          <div>
            <div class="px-2 py-1 text-[10px] font-medium uppercase text-muted-foreground">快捷动作</div>
            <button
              type="button"
              onclick={() => { open = false; onAction?.('code'); }}
              class="w-full flex items-center gap-2.5 px-2.5 py-2 rounded-md hover:bg-accent cursor-pointer text-left"
            >
              <KeyRound size={14} /> 新建取件码（文件/文本快递）
            </button>
            <button
              type="button"
              onclick={() => { open = false; onAction?.('dropzone'); }}
              class="w-full flex items-center gap-2.5 px-2.5 py-2 rounded-md hover:bg-accent cursor-pointer text-left"
            >
              <FolderInput size={14} /> 新建反向分享收集箱
            </button>
            <button
              type="button"
              onclick={() => { open = false; onAction?.('memo'); }}
              class="w-full flex items-center gap-2.5 px-2.5 py-2 rounded-md hover:bg-accent cursor-pointer text-left"
            >
              <StickyNote size={14} /> 写一条新笔记
            </button>
          </div>
          {#if appStore.mounts.length > 0}
            <div>
              <div class="px-2 py-1 text-[10px] font-medium uppercase text-muted-foreground">跳转到存储</div>
              {#each appStore.mounts as m}
                <button
                  type="button"
                  onclick={() => go(`/files/${encodeURIComponent(m.id)}`)}
                  class="w-full flex items-center justify-between px-2.5 py-2 rounded-md hover:bg-accent cursor-pointer text-left"
                >
                  <span class="flex items-center gap-2"><HardDrive size={14} /> {m.name}</span>
                  <span class="text-muted-foreground font-mono">{m.driver}</span>
                </button>
              {/each}
            </div>
          {/if}
        {:else if loading}
          <div class="py-8 text-center text-muted-foreground">搜索中…</div>
        {:else if memos.length === 0 && shares.length === 0 && files.length === 0}
          <div class="py-8 text-center text-muted-foreground">未找到与 “{query}” 匹配的内容</div>
        {:else}
          {#if files.length > 0}
            <div>
              <div class="px-2 py-1 text-[10px] font-medium uppercase text-muted-foreground">文件 ({files.length})</div>
              {#each files as f}
                {@const colonIdx = f.path.indexOf(':')}
                {@const mid = colonIdx > 0 ? f.path.slice(0, colonIdx) : appStore.mounts[0]?.id || 'home'}
                {@const rel = colonIdx > 0 ? f.path.slice(colonIdx + 1) : f.path}
                {@const parent = rel.includes('/') ? rel.slice(0, rel.lastIndexOf('/')) : ''}
                <button
                  type="button"
                  onclick={() => go(buildFolderUrl(mid, parent))}
                  class="w-full flex items-center justify-between gap-2 px-2.5 py-2 rounded-md hover:bg-accent cursor-pointer text-left"
                >
                  <span class="flex items-center gap-2 min-w-0">
                    <File size={14} class="shrink-0 text-muted-foreground" />
                    <span class="truncate font-medium">{f.name}</span>
                  </span>
                  <span class="text-muted-foreground truncate max-w-44 font-mono text-[11px]">{mid}/{rel}</span>
                </button>
              {/each}
            </div>
          {/if}
          {#if memos.length > 0}
            <div>
              <div class="px-2 py-1 text-[10px] font-medium uppercase text-muted-foreground">笔记 ({memos.length})</div>
              {#each memos as m}
                <button
                  type="button"
                  onclick={() => go(`/memos?q=${encodeURIComponent(query)}`)}
                  class="w-full flex items-center gap-2 px-2.5 py-2 rounded-md hover:bg-accent cursor-pointer text-left"
                >
                  <StickyNote size={14} class="shrink-0 text-muted-foreground" />
                  <span class="truncate">{m.content.split('\n')[0]}</span>
                </button>
              {/each}
            </div>
          {/if}
          {#if shares.length > 0}
            <div>
              <div class="px-2 py-1 text-[10px] font-medium uppercase text-muted-foreground">分享 ({shares.length})</div>
              {#each shares as sh}
                <button
                  type="button"
                  onclick={() => go('/shares')}
                  class="w-full flex items-center justify-between gap-2 px-2.5 py-2 rounded-md hover:bg-accent cursor-pointer text-left"
                >
                  <span class="flex items-center gap-2 truncate"><Share2 size={14} /> {sh.title}</span>
                  {#if sh.code_formatted}<span class="font-mono text-muted-foreground">{sh.code_formatted}</span>{/if}
                </button>
              {/each}
            </div>
          {/if}
        {/if}
      </div>
    </div>
  </div>
{/if}
