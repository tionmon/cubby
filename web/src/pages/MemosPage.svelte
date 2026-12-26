<script lang="ts">
  import { api, apiDelete, apiPatch, apiPost } from '$lib/api';
  import { copyToClipboard } from '$lib/clipboard';
  import { hydrateMarkdownContainer, renderMarkdown } from '$lib/markdown';
  import { router } from '$lib/router.svelte';
  import { theme } from '$lib/theme.svelte';
  import { formatBytes, formatRelativeTime } from '$lib/format';
  import type { DayCount, Memo, MemoAttachment, Share, TagCount } from '$lib/types';
  import Button from '$lib/ui/Button.svelte';
  import Input from '$lib/ui/Input.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import Modal from '$lib/ui/Modal.svelte';
  import QRCodeBox from '../components/QRCodeBox.svelte';
  import VersionHistoryModal from '../components/VersionHistoryModal.svelte';
  import {
    Send,
    Paperclip,
    Pin,
    Trash2,
    KeyRound,
    Link2,
    Globe,
    Lock,
    Users,
    Search,
    Hash,
    X,
    Pencil,
    Copy,
    Check,
    ExternalLink,
    Code2,
    Eye,
    Bot,
    History,
  } from '@lucide/svelte';

  interface Props {
    prefillAttachment?: MemoAttachment | null;
    onConsumedPrefill?: () => void;
  }
  let { prefillAttachment = null, onConsumedPrefill }: Props = $props();

  let memos = $state<Memo[]>([]);
  let nextCursor = $state(0);
  let tags = $state<TagCount[]>([]);
  let heatmap = $state<DayCount[]>([]);
  let loading = $state(true);

  // Filters
  let query = $state(router.query.get('q') || '');
  let activeQuery = $state(router.query.get('q') || '');
  let activeTag = $state('');
  let activeDate = $state('');
  let errMsg = $state('');
  let loadSeq = 0;

  // Composer
  let content = $state('');
  let composerTab = $state<'write' | 'preview'>('write');
  let composerPreviewHtml = $state('');
  let composerPreviewEl = $state<HTMLDivElement | null>(null);
  let composerAreaEl = $state<HTMLTextAreaElement | null>(null);
  let visibility = $state<'private' | 'protected' | 'public'>('private');
  let attachments = $state<MemoAttachment[]>([]);
  let posting = $state(false);
  let uploadingAtt = $state(false);
  let tagSuggest = $state<string[]>([]);
  let showCodeMenu = $state(false);
  let codeMenuEl = $state<HTMLDivElement | null>(null);

  const CODE_LANGS = ['yaml', 'python', 'javascript', 'typescript', 'go', 'bash', 'json', 'sql', 'html', 'css', 'dockerfile', 'rust', 'toml'];

  // Inline edit
  let editingId = $state<number | null>(null);
  let editText = $state('');

  // Rendered HTML cache (with highlight.js syntax highlighting!)
  let renderedMap = $state<Record<number, string>>({});
  let feedEl = $state<HTMLDivElement | null>(null);

  // Direct Link Share Modal (browser page + AI Agent raw .md link!)
  let linkModalOpen = $state(false);
  let linkMemo = $state<Memo | null>(null);
  let linkBusy = $state(false);
  let copiedKey = $state('');

  // Pickup Code Share Modal
  let sharedResult = $state<Share | null>(null);
  let shareModalOpen = $state(false);

  // Version History Modal
  let historyModalOpen = $state(false);
  let historyMemoId = $state<number | null>(null);

  $effect(() => {
    if (prefillAttachment) {
      attachments = [...attachments, prefillAttachment];
      onConsumedPrefill?.();
    }
  });

  async function renderMarkdownAll(list: Memo[]) {
    if (list.length === 0) return;
    const pairs = await Promise.all(
      list.map(async (m) => [m.id, await renderMarkdown(m.content)] as const),
    );
    const nextMap: Record<number, string> = { ...renderedMap };
    for (const [id, html] of pairs) {
      nextMap[id] = html;
    }
    renderedMap = nextMap;
  }

  $effect(() => {
    const el = feedEl;
    void renderedMap;
    void editingId;
    const isDark = theme.resolved === 'dark';
    if (!el) return;
    queueMicrotask(() => {
      if (feedEl === el) void hydrateMarkdownContainer(el, isDark);
    });
  });

  $effect(() => {
    const isDark = theme.resolved === 'dark';
    if (composerTab === 'preview') {
      let cancelled = false;
      void renderMarkdown(content).then((html) => {
        if (cancelled) return;
        composerPreviewHtml = html;
        queueMicrotask(() => {
          if (!cancelled && composerPreviewEl) void hydrateMarkdownContainer(composerPreviewEl, isDark);
        });
      });
      return () => {
        cancelled = true;
      };
    }
  });

  $effect(() => {
    const rq = router.query.get('q') || '';
    query = rq;
    activeQuery = rq;
  });

  async function loadMemos(append = false) {
    const seq = ++loadSeq;
    loading = !append;
    errMsg = '';
    try {
      const q = new URLSearchParams({ limit: '30' });
      if (activeQuery.trim()) q.set('q', activeQuery.trim());
      if (activeTag) q.set('tag', activeTag);
      if (activeDate) q.set('date', activeDate);
      if (append && nextCursor > 0) q.set('cursor', String(nextCursor));
      const res = await api<{ memos: Memo[]; next_cursor: number }>(`/api/memos?${q}`);
      if (seq !== loadSeq) return;
      const list = res.memos || [];
      memos = append ? [...memos, ...list] : list;
      nextCursor = res.next_cursor || 0;
      void renderMarkdownAll(list);
    } catch (e) {
      if (seq !== loadSeq) return;
      errMsg = e instanceof Error ? e.message : '加载笔记失败';
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  async function loadMeta() {
    try {
      const res = await api<{ tags: TagCount[]; heatmap: DayCount[] }>('/api/memos/tags');
      tags = res.tags || [];
      heatmap = res.heatmap || [];
    } catch {}
  }

  $effect(() => {
    void activeTag;
    void activeDate;
    void activeQuery;
    void loadMemos(false);
  });

  $effect(() => {
    void loadMeta();
  });

  function submitSearch() {
    const trimmed = query.trim();
    router.replace(trimmed ? `/memos?q=${encodeURIComponent(trimmed)}` : '/memos');
    if (activeQuery !== trimmed) {
      activeQuery = trimmed;
    } else {
      void loadMemos(false);
    }
  }

  function insertCodeFence(lang: string) {
    const snippet = `\n\`\`\`${lang}\n\n\`\`\`\n`;
    const el = composerAreaEl;
    if (el) {
      const start = el.selectionStart ?? content.length;
      const end = el.selectionEnd ?? content.length;
      const selected = content.slice(start, end);
      const inserted = `\n\`\`\`${lang}\n${selected}\n\`\`\`\n`;
      content = content.slice(0, start) + inserted + content.slice(end);
      queueMicrotask(() => {
        el.focus();
        const cursor = start + lang.length + 5 + selected.length;
        el.setSelectionRange(cursor, cursor);
      });
    } else {
      content = content + snippet;
    }
    showCodeMenu = false;
    composerTab = 'write';
  }

  function updateTagSuggestions() {
    const m = content.match(/#([^\s#]{1,20})$/);
    if (!m) {
      tagSuggest = [];
      return;
    }
    const prefix = m[1].toLowerCase();
    tagSuggest = tags.filter((t) => t.tag.toLowerCase().startsWith(prefix)).slice(0, 6).map((t) => t.tag);
  }

  function applyTag(tag: string) {
    content = content.replace(/#([^\s#]{1,20})$/, `#${tag} `);
    tagSuggest = [];
  }

  async function uploadFiles(files: FileList | File[]) {
    if (!files.length) return;
    uploadingAtt = true;
    errMsg = '';
    try {
      const fd = new FormData();
      for (const f of Array.from(files)) fd.append('file', f);
      const res = await fetch('/api/memos/upload', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'X-Cubby': '1' },
        body: fd,
      });
      if (!res.ok) {
        const j = await res.json().catch(() => ({}));
        throw new Error(j.error || `附件上传失败 (${res.status})`);
      }
      const data = (await res.json()) as { attachments: MemoAttachment[] };
      attachments = [...attachments, ...(data.attachments || [])];
    } catch (e) {
      errMsg = e instanceof Error ? e.message : '附件上传失败';
    } finally {
      uploadingAtt = false;
    }
  }

  function handlePaste(e: ClipboardEvent) {
    const files = e.clipboardData?.files;
    if (files && files.length > 0) {
      e.preventDefault();
      void uploadFiles(files);
    }
  }

  async function submitMemo() {
    if (!content.trim() && attachments.length === 0) return;
    posting = true;
    errMsg = '';
    try {
      await apiPost('/api/memos', { content, visibility, attachments });
      content = '';
      composerTab = 'write';
      attachments = [];
      tagSuggest = [];
      await Promise.all([loadMemos(false), loadMeta()]);
    } catch (e) {
      errMsg = e instanceof Error ? e.message : '发布笔记失败';
    } finally {
      posting = false;
    }
  }

  async function togglePin(m: Memo) {
    errMsg = '';
    try {
      await apiPatch(`/api/memos/${m.id}`, { pinned: !m.pinned });
      await loadMemos(false);
    } catch (e) {
      errMsg = e instanceof Error ? e.message : '更新置顶状态失败';
    }
  }

  async function saveEdit(m: Memo) {
    errMsg = '';
    try {
      await apiPatch(`/api/memos/${m.id}`, { content: editText });
      editingId = null;
      await Promise.all([loadMemos(false), loadMeta()]);
    } catch (e) {
      errMsg = e instanceof Error ? e.message : '保存编辑失败';
    }
  }

  async function removeMemo(m: Memo) {
    if (!confirm('确定删除这条笔记吗？')) return;
    errMsg = '';
    try {
      await apiDelete(`/api/memos/${m.id}`);
      await Promise.all([loadMemos(false), loadMeta()]);
    } catch (e) {
      errMsg = e instanceof Error ? e.message : '删除笔记失败';
    }
  }

  async function openDirectLinkShare(m: Memo) {
    linkMemo = m;
    linkModalOpen = true;
    // If memo is not yet public, automatically enable public direct link so user can copy immediately!
    if (m.visibility !== 'public') {
      linkBusy = true;
      try {
        const updated = await apiPatch<Memo>(`/api/memos/${m.id}`, { visibility: 'public' });
        linkMemo = updated;
        memos = memos.map((x) => (x.id === m.id ? updated : x));
      } catch (e) {
        errMsg = e instanceof Error ? e.message : '开启公开直链失败';
      } finally {
        linkBusy = false;
      }
    }
  }

  async function setLinkVisibility(vis: 'public' | 'private') {
    if (!linkMemo) return;
    linkBusy = true;
    try {
      const updated = await apiPatch<Memo>(`/api/memos/${linkMemo.id}`, { visibility: vis });
      linkMemo = updated;
      memos = memos.map((x) => (x.id === updated.id ? updated : x));
    } catch (e) {
      errMsg = e instanceof Error ? e.message : '修改可见性失败';
    } finally {
      linkBusy = false;
    }
  }

  async function copyKey(key: string, value: string) {
    const ok = await copyToClipboard(value);
    if (ok) {
      copiedKey = key;
      setTimeout(() => (copiedKey = ''), 1600);
    }
  }

  async function shareAsPickupCode(m: Memo) {
    errMsg = '';
    try {
      const sh = await apiPost<Share>(`/api/memos/${m.id}/share`, { expire_seconds: 86400, max_downloads: 5 });
      sharedResult = sh;
      shareModalOpen = true;
    } catch (e) {
      errMsg = e instanceof Error ? e.message : '生成取件码失败';
    }
  }

  // Build 16-week (112 days) pure-CSS calendar heatmap grid (in local timezone)
  let heatmapCells = $derived.by(() => {
    const map = new Map(heatmap.map((d) => [d.date, d.count]));
    const cells: { date: string; count: number; level: number }[] = [];
    const today = new Date();
    for (let i = 111; i >= 0; i--) {
      const d = new Date(today);
      d.setDate(today.getDate() - i);
      const localDate = `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
      const c = map.get(localDate) || 0;
      const level = c === 0 ? 0 : c === 1 ? 1 : c <= 3 ? 2 : 3;
      cells.push({ date: localDate, count: c, level });
    }
    return cells;
  });

  const levelColor = ['bg-muted', 'bg-neutral-400/50 dark:bg-neutral-600', 'bg-neutral-600 dark:bg-neutral-400', 'bg-neutral-900 dark:bg-neutral-100'];
</script>

<svelte:window
  onclick={(e) => {
    if (showCodeMenu && codeMenuEl && !codeMenuEl.contains(e.target as Node)) {
      showCodeMenu = false;
    }
  }}
  onkeydown={(e) => {
    if (showCodeMenu && e.key === 'Escape') {
      showCodeMenu = false;
    }
  }}
/>

<div class="flex-1 overflow-auto">
  <div class="max-w-5xl mx-auto p-4 sm:p-6 grid grid-cols-1 lg:grid-cols-[1fr_240px] gap-6">
    <!-- Main Timeline Column -->
    <div class="space-y-4 min-w-0">
      <!-- Composer -->
      <div class="rounded-[var(--radius)] border border-border bg-card p-3.5 space-y-2.5 shadow-2xs relative">
        <div class="flex items-center justify-between border-b border-border/60 pb-2 text-xs">
          <div class="inline-flex items-center gap-1">
            <button
              type="button"
              onclick={() => (composerTab = 'write')}
              class={['px-2 py-0.5 rounded font-medium cursor-pointer', composerTab === 'write' ? 'bg-muted text-foreground' : 'text-muted-foreground hover:text-foreground']}
            >编写</button>
            <button
              type="button"
              onclick={() => (composerTab = 'preview')}
              class={['inline-flex items-center gap-1 px-2 py-0.5 rounded font-medium cursor-pointer', composerTab === 'preview' ? 'bg-muted text-foreground' : 'text-muted-foreground hover:text-foreground']}
            ><Eye size={12} /> 预览</button>
          </div>

          <div bind:this={codeMenuEl} class="relative">
            <button
              type="button"
              onclick={() => (showCodeMenu = !showCodeMenu)}
              class="inline-flex items-center gap-1 rounded px-2 py-0.5 text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
              title="插入代码块（支持 yaml/py/js/ts/go/bash/json/sql 等）"
            >
              <Code2 size={13} /> 插入代码块
            </button>
            {#if showCodeMenu}
              <div class="absolute right-0 top-7 z-30 w-56 rounded-[var(--radius)] border border-border bg-popover p-2 shadow-lg grid grid-cols-3 gap-1">
                {#each CODE_LANGS as lang}
                  <button
                    type="button"
                    onclick={() => insertCodeFence(lang)}
                    class="rounded px-2 py-1 text-[11px] font-mono text-left hover:bg-accent cursor-pointer"
                  >{lang}</button>
                {/each}
              </div>
            {/if}
          </div>
        </div>

        {#if composerTab === 'write'}
          <textarea
            bind:this={composerAreaEl}
            bind:value={content}
            oninput={updateTagSuggestions}
            onpaste={handlePaste}
            onkeydown={(e) => {
              if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
                e.preventDefault();
                void submitMemo();
              }
            }}
            rows="4"
            placeholder="记录灵感、代码片段或文档… 支持 Markdown、```yaml / ```py / ```js / ```go 语法高亮、#标签、粘贴图片 (Ctrl+Enter 发布)"
            class="w-full resize-y bg-transparent text-sm outline-none placeholder:text-muted-foreground leading-relaxed font-sans"
          ></textarea>
        {:else}
          <div bind:this={composerPreviewEl} class="min-h-24 cubby-md py-1">
            {#if composerPreviewHtml}
              {@html composerPreviewHtml}
            {:else}
              <span class="text-xs text-muted-foreground">暂无预览内容</span>
            {/if}
          </div>
        {/if}

        {#if tagSuggest.length > 0}
          <div class="flex flex-wrap gap-1 pt-1">
            {#each tagSuggest as t}
              <button
                type="button"
                onclick={() => applyTag(t)}
                class="rounded-md border border-border bg-muted px-2 py-0.5 text-xs hover:bg-accent cursor-pointer"
              >#{t}</button>
            {/each}
          </div>
        {/if}

        {#if attachments.length > 0}
          <div class="flex flex-wrap gap-1.5 pt-1">
            {#each attachments as att, idx}
              <span class="inline-flex items-center gap-1.5 rounded-md border border-border bg-muted/60 px-2 py-1 text-xs">
                <Paperclip size={11} />
                <span class="max-w-44 truncate">{att.name}</span>
                <button type="button" onclick={() => (attachments = attachments.filter((_, i) => i !== idx))} class="hover:text-destructive cursor-pointer">
                  <X size={11} />
                </button>
              </span>
            {/each}
          </div>
        {/if}

        <div class="flex items-center justify-between gap-2 border-t border-border pt-2.5">
          <div class="flex items-center gap-1.5">
            <label class="inline-flex h-7 items-center gap-1 rounded-md border border-border px-2 text-xs text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer">
              <Paperclip size={13} /> {uploadingAtt ? '上传中…' : '附件'}
              <input
                type="file"
                multiple
                class="hidden"
                onchange={(e) => {
                  const fl = (e.currentTarget as HTMLInputElement).files;
                  if (fl?.length) void uploadFiles(fl);
                  (e.currentTarget as HTMLInputElement).value = '';
                }}
              />
            </label>

            <select
              bind:value={visibility}
              class="h-7 rounded-md border border-border bg-background px-2 text-xs text-foreground"
            >
              <option value="private">私密</option>
              <option value="protected">登录可见</option>
              <option value="public">公开直链</option>
            </select>
          </div>

          <Button size="sm" variant="primary" disabled={posting} onclick={submitMemo}>
            <Send size={12} /> {posting ? '发布中…' : '发布'}
          </Button>
        </div>
      </div>

      {#if errMsg}
        <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3.5 py-2 text-xs text-destructive flex items-center justify-between gap-2">
          <span>{errMsg}</span>
          <button type="button" onclick={() => (errMsg = '')} class="cursor-pointer opacity-70 hover:opacity-100" aria-label="关闭错误提示">✕</button>
        </div>
      {/if}

      <!-- Active Filters -->
      {#if activeTag || activeDate || activeQuery.trim()}
        <div class="flex flex-wrap items-center gap-2 text-xs">
          <span class="text-muted-foreground">当前筛选：</span>
          {#if activeQuery.trim()}
            <Badge variant="outline">
              搜索：{activeQuery.trim()}
              <button
                type="button"
                onclick={() => {
                  query = '';
                  activeQuery = '';
                  router.replace('/memos');
                }}
                class="ml-1 cursor-pointer"
              >✕</button>
            </Badge>
          {/if}
          {#if activeTag}
            <Badge variant="info">
              #{activeTag}
              <button type="button" onclick={() => (activeTag = '')} class="ml-1 cursor-pointer">✕</button>
            </Badge>
          {/if}
          {#if activeDate}
            <Badge variant="outline">
              {activeDate}
              <button type="button" onclick={() => (activeDate = '')} class="ml-1 cursor-pointer">✕</button>
            </Badge>
          {/if}
        </div>
      {/if}

      <!-- Memo Feed -->
      {#if loading}
        <div class="py-12 text-center text-sm text-muted-foreground">加载笔记中…</div>
      {:else if memos.length === 0}
        <div class="rounded-[var(--radius)] border border-border bg-card p-12 text-center text-sm text-muted-foreground">
          还没有笔记，在上方写下第一条吧。
        </div>
      {:else}
        <div bind:this={feedEl} class="space-y-3">
          {#each memos as m (m.id)}
            <article class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-2.5 transition-colors hover:border-ring/50">
              <div class="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
                <div class="flex items-center gap-2">
                  <span>{formatRelativeTime(m.created_at)}</span>
                  {#if m.pinned}<Badge variant="warning"><Pin size={10} /> 置顶</Badge>{/if}
                  {#if m.visibility === 'public'}
                    <Badge variant="success"><Globe size={10} /> 已公开</Badge>
                  {:else if m.visibility === 'protected'}
                    <span class="inline-flex items-center gap-1"><Users size={11} /> 登录可见</span>
                  {:else}
                    <span class="inline-flex items-center gap-1"><Lock size={11} /> 私密</span>
                  {/if}
                </div>

                <div class="flex items-center gap-1">
                  <button
                    type="button"
                    onclick={() => openDirectLinkShare(m)}
                    title="生成公开分享直链（支持浏览器直接打开及 AI Agent 读取 .md 原文）"
                    class="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-border bg-background text-foreground hover:bg-accent cursor-pointer"
                  >
                    <Link2 size={12} /> <span>分享直链</span>
                  </button>
                  <button
                    type="button"
                    onclick={() => shareAsPickupCode(m)}
                    title="生成临时取件码"
                    class="inline-flex items-center gap-1 px-2 py-1 rounded-md hover:bg-accent hover:text-foreground cursor-pointer"
                  >
                    <KeyRound size={12} /> <span class="hidden sm:inline">取件码</span>
                  </button>
                  <button
                    type="button"
                    onclick={() => { historyMemoId = m.id; historyModalOpen = true; }}
                    title="历史版本"
                    class="inline-flex items-center gap-1 px-2 py-1 rounded-md hover:bg-accent hover:text-foreground cursor-pointer"
                  >
                    <History size={12} /> <span class="hidden sm:inline">历史</span>
                  </button>
                  <button
                    type="button"
                    onclick={() => togglePin(m)}
                    title={m.pinned ? '取消置顶' : '置顶'}
                    class="p-1.5 rounded hover:bg-accent hover:text-foreground cursor-pointer"
                  ><Pin size={13} /></button>
                  <button
                    type="button"
                    onclick={() => { editingId = m.id; editText = m.content; }}
                    title="编辑"
                    class="p-1.5 rounded hover:bg-accent hover:text-foreground cursor-pointer"
                  ><Pencil size={13} /></button>
                  <button
                    type="button"
                    onclick={() => removeMemo(m)}
                    title="删除"
                    class="p-1.5 rounded hover:bg-accent hover:text-destructive cursor-pointer"
                  ><Trash2 size={13} /></button>
                </div>
              </div>

              {#if editingId === m.id}
                <div class="space-y-2">
                  <textarea
                    bind:value={editText}
                    rows="6"
                    class="w-full rounded-[var(--radius)] border border-input bg-background p-2.5 text-sm font-mono outline-none focus:ring-2 focus:ring-ring"
                  ></textarea>
                  <div class="flex justify-end gap-1.5">
                    <Button size="sm" variant="ghost" onclick={() => (editingId = null)}>取消</Button>
                    <Button size="sm" variant="primary" onclick={() => saveEdit(m)}>保存</Button>
                  </div>
                </div>
              {:else}
                <div class="cubby-md">
                  {#if renderedMap[m.id]}
                    {@html renderedMap[m.id]}
                  {:else}
                    <div class="whitespace-pre-wrap text-sm">{m.content}</div>
                  {/if}
                </div>
              {/if}

              {#if m.attachments.length > 0}
                <div class="flex flex-wrap gap-2 pt-1">
                  {#each m.attachments as att}
                    <a
                      href={att.id ? `/api/memos/att/${att.id}?inline=1` : `/api/fs/${encodeURIComponent(att.mount_id)}/raw?path=${encodeURIComponent(att.path)}`}
                      target="_blank"
                      class="inline-flex items-center gap-1.5 rounded-md border border-border bg-muted/40 px-2.5 py-1 text-xs hover:bg-accent"
                    >
                      <Paperclip size={12} />
                      <span class="max-w-48 truncate">{att.name}</span>
                      <span class="text-muted-foreground font-mono">{formatBytes(att.size)}</span>
                    </a>
                  {/each}
                </div>
              {/if}

              {#if m.tags.length > 0}
                <div class="flex flex-wrap gap-1 pt-0.5">
                  {#each m.tags as tag}
                    <button
                      type="button"
                      onclick={() => (activeTag = activeTag === tag ? '' : tag)}
                      class="rounded px-1.5 py-0.5 text-[11px] bg-muted text-muted-foreground hover:text-foreground cursor-pointer"
                    >#{tag}</button>
                  {/each}
                </div>
              {/if}
            </article>
          {/each}
        </div>

        {#if nextCursor > 0}
          <div class="text-center pt-2">
            <Button variant="outline" size="sm" onclick={() => loadMemos(true)}>加载更多笔记</Button>
          </div>
        {/if}
      {/if}
    </div>

    <!-- Right Rail: Search, Pure-CSS Heatmap, Tag Cloud -->
    <aside class="space-y-5">
      <form onsubmit={(e) => { e.preventDefault(); submitSearch(); }} class="relative">
        <Search size={13} class="absolute left-2.5 top-1/2 -translate-y-1/2 text-muted-foreground" />
        <Input bind:value={query} placeholder="搜索中文或关键词…" class="pl-8 text-xs h-8" />
      </form>

      <!-- Pure CSS 16-Week Calendar Heatmap -->
      <div class="rounded-[var(--radius)] border border-border bg-card p-3 space-y-2">
        <div class="flex items-center justify-between text-xs">
          <span class="font-medium">活动热力图</span>
          <span class="text-[11px] text-muted-foreground">近 16 周</span>
        </div>
        <div class="grid grid-flow-col grid-rows-7 gap-1">
          {#each heatmapCells as cell}
            <button
              type="button"
              onclick={() => (activeDate = activeDate === cell.date ? '' : cell.date)}
              title={`${cell.date}：${cell.count} 条笔记`}
              class={[
                'h-2.5 w-2.5 rounded-[2px] cursor-pointer transition-transform hover:scale-125',
                levelColor[cell.level],
                activeDate === cell.date && 'ring-1 ring-info',
              ]}
            ></button>
          {/each}
        </div>
      </div>

      <!-- Tag Cloud -->
      <div class="rounded-[var(--radius)] border border-border bg-card p-3 space-y-2">
        <div class="text-xs font-medium flex items-center gap-1.5"><Hash size={13} /> 标签 ({tags.length})</div>
        {#if tags.length === 0}
          <div class="text-xs text-muted-foreground">在笔记中输入 #标签 自动归类</div>
        {:else}
          <div class="flex flex-wrap gap-1.5">
            {#each tags as tc}
              <button
                type="button"
                onclick={() => (activeTag = activeTag === tc.tag ? '' : tc.tag)}
                class={[
                  'inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-xs cursor-pointer transition-colors',
                  activeTag === tc.tag ? 'bg-primary text-primary-foreground border-primary' : 'border-border bg-muted/40 hover:bg-accent',
                ]}
              >
                <span>#{tc.tag}</span>
                <span class="opacity-65 font-mono text-[10px]">{tc.count}</span>
              </button>
            {/each}
          </div>
        {/if}
      </div>
    </aside>
  </div>
</div>

<!-- Direct Link Share Modal (Browser View + AI Agent Raw .md) -->
<Modal bind:open={linkModalOpen} title="笔记分享直链" description="浏览器打开直接展示渲染后的笔记；AI Agent / curl 请求直接返回纯 Markdown 原文" maxWidth="max-w-lg">
  {#if linkMemo}
    {@const webUrl = `${window.location.origin}/m/${linkMemo.uid}`}
    {@const rawMdUrl = `${window.location.origin}/m/${linkMemo.uid}.md`}
    <div class="space-y-4 text-xs">
      {#if linkMemo.visibility !== 'public'}
        <div class="rounded-md border border-amber-500/30 bg-amber-500/10 p-3 flex items-center justify-between gap-2">
          <span>当前笔记为私密状态，外人无法打开直链。</span>
          <Button size="sm" variant="primary" disabled={linkBusy} onclick={() => setLinkVisibility('public')}>开启公开直链</Button>
        </div>
      {:else}
        <div class="space-y-1.5">
          <div class="font-medium text-foreground flex items-center gap-1.5"><Globe size={13} /> 网页直链（打开即显示笔记内容）</div>
          <div class="flex items-center gap-1.5">
            <Input value={webUrl} readonly class="font-mono text-xs flex-1" />
            <Button size="sm" variant="primary" onclick={() => copyKey('web', webUrl)}>
              {#if copiedKey === 'web'}<Check size={13} /> 已复制{:else}<Copy size={13} /> 复制{/if}
            </Button>
            <a href={webUrl} target="_blank" class="inline-flex h-7 items-center gap-1 rounded-md border border-border px-2 hover:bg-accent">
              <ExternalLink size={12} /> 打开
            </a>
          </div>
        </div>

        <div class="space-y-1.5">
          <div class="font-medium text-foreground flex items-center gap-1.5"><Bot size={13} /> AI Agent 纯文本直链（原始 Markdown）</div>
          <div class="flex items-center gap-1.5">
            <Input value={rawMdUrl} readonly class="font-mono text-xs flex-1" />
            <Button size="sm" variant="outline" onclick={() => copyKey('raw', rawMdUrl)}>
              {#if copiedKey === 'raw'}<Check size={13} /> 已复制{:else}<Copy size={13} /> 复制 .md{/if}
            </Button>
            <a href={rawMdUrl} target="_blank" class="inline-flex h-7 items-center gap-1 rounded-md border border-border px-2 hover:bg-accent">
              <ExternalLink size={12} /> 查看
            </a>
          </div>
          <p class="text-muted-foreground">提示：AI Agent 或 <code class="font-mono">curl</code> 直接访问网页直链或 <code class="font-mono">.md</code> 链接都会自动拿到无 HTML 噪声的纯 Markdown 原文。</p>
        </div>

        <div class="flex items-center justify-between border-t border-border pt-3">
          <Button size="sm" variant="ghost" class="text-destructive" disabled={linkBusy} onclick={() => setLinkVisibility('private')}>
            关闭公开（改回私密）
          </Button>
          <Button size="sm" variant="secondary" onclick={() => (linkModalOpen = false)}>完成</Button>
        </div>
      {/if}
    </div>
  {/if}
</Modal>

<!-- Memo-to-Pickup-Code Modal -->
<Modal bind:open={shareModalOpen} title="笔记已生成取件码" maxWidth="max-w-xs">
  {#if sharedResult}
    {@const url = `${window.location.origin}/c?code=${sharedResult.code}`}
    <div class="flex flex-col items-center gap-3 text-center">
      <div class="text-3xl font-mono font-bold tracking-[0.2em]">{sharedResult.code_formatted}</div>
      <QRCodeBox value={url} size={172} />
      <div class="flex w-full gap-1.5">
        <Button size="sm" variant="outline" class="flex-1" onclick={() => copyKey('code', sharedResult!.code_formatted || '')}>
          {#if copiedKey === 'code'}<Check size={13} /> 已复制码{:else}<Copy size={13} /> 复制码{/if}
        </Button>
        <Button size="sm" variant="primary" class="flex-1" onclick={() => copyKey('url', url)}>
          {#if copiedKey === 'url'}<Check size={13} /> 已复制链接{:else}<Copy size={13} /> 复制链接{/if}
        </Button>
      </div>
    </div>
  {/if}
</Modal>

<!-- Memo Version History Modal -->
{#if historyMemoId !== null}
  <VersionHistoryModal
    bind:open={historyModalOpen}
    mode="memo"
    memoId={historyMemoId}
    onRestored={() => {
      editingId = null;
      void Promise.all([loadMemos(false), loadMeta()]);
    }}
  />
{/if}
