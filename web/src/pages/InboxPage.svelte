<script lang="ts">
  import { api, apiDelete, apiPost } from '$lib/api';
  import { appStore } from '$lib/auth.svelte';
  import { formatBytes, formatRelativeTime } from '$lib/format';
  import type { InboxItem } from '$lib/types';
  import Button from '$lib/ui/Button.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import Input from '$lib/ui/Input.svelte';
  import Modal from '$lib/ui/Modal.svelte';
  import FileIcon from '../components/FileIcon.svelte';
  import { Inbox, FolderOutput, StickyNote, Check, Trash2, Search } from '@lucide/svelte';

  const PAGE_SIZE = 30;
  let items = $state<InboxItem[]>([]);
  let total = $state(0);
  let hasMore = $state(false);
  let nextOffset = $state(0);
  let sourceFilter = $state<'' | 'dropzone' | 'localsend' | 'guest'>('');
  let query = $state('');
  let loading = $state(true);
  let loadingMore = $state(false);

  let archiveOpen = $state(false);
  let activeItem = $state<InboxItem | null>(null);
  let destMount = $state('');
  let destDir = $state('');
  let busy = $state(false);
  let feedback = $state('');

  let attachOpen = $state(false);
  let memoContent = $state('');

  async function load(append = false) {
    if (append) loadingMore = true;
    else loading = true;
    try {
      const q = new URLSearchParams({
        limit: String(PAGE_SIZE),
        offset: String(append ? nextOffset : 0),
      });
      if (sourceFilter) q.set('source', sourceFilter);
      if (query.trim()) q.set('q', query.trim());
      const res = await api<{ items: InboxItem[]; unread: number; total?: number; has_more?: boolean; next_offset?: number }>(`/api/inbox?${q}`);
      const list = res.items || [];
      items = append ? [...items, ...list] : list;
      total = res.total ?? items.length;
      hasMore = !!res.has_more;
      nextOffset = res.next_offset ?? items.length;
      appStore.unreadInbox = res.unread || 0;
    } finally {
      loading = false;
      loadingMore = false;
    }
  }

  $effect(() => {
    void sourceFilter;
    void load(false);
  });

  function openArchive(it: InboxItem) {
    activeItem = it;
    destMount = appStore.mounts.find((m) => !m.read_only)?.id || '';
    destDir = '';
    feedback = '';
    archiveOpen = true;
  }

  async function doArchive() {
    if (!activeItem || !destMount) return;
    busy = true;
    feedback = '';
    try {
      await apiPost(`/api/inbox/${activeItem.id}/archive`, { mount_id: destMount, dir: destDir.trim() });
      archiveOpen = false;
      await load();
    } catch (e) {
      feedback = e instanceof Error ? e.message : '归档失败';
    } finally {
      busy = false;
    }
  }

  function openAttach(it: InboxItem) {
    activeItem = it;
    memoContent = `来自收件箱：${it.name}${it.note ? '\n' + it.note : ''} #收件箱`;
    feedback = '';
    attachOpen = true;
  }

  async function doAttach() {
    if (!activeItem) return;
    busy = true;
    feedback = '';
    try {
      await apiPost(`/api/inbox/${activeItem.id}/attach`, { content: memoContent, visibility: 'private' });
      attachOpen = false;
      await load();
    } catch (e) {
      feedback = e instanceof Error ? e.message : '附加到笔记失败';
    } finally {
      busy = false;
    }
  }

  async function markRead(it: InboxItem) {
    await apiPost(`/api/inbox/${it.id}/read`);
    await load();
  }

  async function remove(it: InboxItem) {
    await apiDelete(`/api/inbox/${it.id}`);
    await load();
  }

  const sourceLabels: Record<string, string> = {
    dropzone: '收集箱',
    localsend: 'LocalSend',
    guest: '访客寄件',
  };
</script>

<div class="flex-1 overflow-auto p-6 max-w-5xl mx-auto w-full space-y-5">
  <div class="flex items-center justify-between">
    <div>
      <h1 class="text-base font-semibold flex items-center gap-2"><Inbox size={17} /> 统一收件箱</h1>
      <p class="text-xs text-muted-foreground mt-0.5">汇总收集箱投递、LocalSend 局域网空投与访客寄件，可一键归档或附加到笔记</p>
    </div>
  </div>

  <div class="flex flex-wrap items-center justify-between gap-2.5">
    <div class="inline-flex items-center gap-2">
      <div class="inline-flex rounded-[var(--radius)] bg-muted p-1 text-xs">
        {#each [['', '全部'], ['dropzone', '收集箱'], ['localsend', 'LocalSend'], ['guest', '访客寄件']] as [k, label]}
          <button
            type="button"
            onclick={() => (sourceFilter = k as any)}
            class={['px-3 py-1 rounded-md font-medium cursor-pointer transition-colors', sourceFilter === k ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground']}
          >{label}</button>
        {/each}
      </div>
      {#if !loading}
        <span class="text-xs text-muted-foreground">共 {total} 条</span>
      {/if}
    </div>

    <form onsubmit={(e) => { e.preventDefault(); void load(false); }} class="flex items-center gap-1.5">
      <div class="relative w-52">
        <Search size={13} class="absolute left-2.5 top-1/2 -translate-y-1/2 text-muted-foreground" />
        <Input bind:value={query} placeholder="搜索文件名、寄件人或备注…" class="pl-8 h-8 text-xs" />
      </div>
      <Button type="submit" size="sm" variant="secondary">搜索</Button>
      {#if query.trim()}
        <Button size="sm" variant="ghost" onclick={() => { query = ''; void load(false); }}>清除</Button>
      {/if}
    </form>
  </div>

  {#if loading}
    <div class="py-12 text-center text-sm text-muted-foreground">加载中…</div>
  {:else if items.length === 0}
    <div class="rounded-[var(--radius)] border border-border bg-card p-12 text-center text-sm text-muted-foreground">
      {query.trim() ? '未找到匹配的收件箱记录。' : '收件箱为空。收集箱投递或手机 LocalSend 传来的文件都会自动汇总到这里。'}
    </div>
  {:else}
    <div class="rounded-[var(--radius)] border border-border bg-card divide-y divide-border/60">
      {#each items as it (it.id)}
        <div class={['flex flex-wrap items-center justify-between gap-3 px-4 py-3 text-xs', !it.read && 'bg-blue-500/[0.03]']}>
          <div class="flex items-start gap-3 min-w-0 flex-1">
            <FileIcon name={it.name} mime={it.mime} size={20} />
            <div class="min-w-0 space-y-1">
              <div class="flex items-center gap-2 flex-wrap">
                <span class="text-sm font-medium text-foreground truncate">{it.name}</span>
                <Badge variant={it.source === 'localsend' ? 'info' : it.source === 'dropzone' ? 'success' : 'warning'}>
                  {sourceLabels[it.source] || it.source}
                </Badge>
                {#if !it.read}<span class="h-2 w-2 rounded-full bg-info inline-block" title="未读"></span>{/if}
              </div>
              <div class="flex flex-wrap items-center gap-3 text-muted-foreground">
                <span class="font-mono">{formatBytes(it.size)}</span>
                {#if it.sender}<span>发送者：{it.sender}</span>{/if}
                <span>{formatRelativeTime(it.created_at)}</span>
              </div>
              {#if it.note}
                <div class="text-foreground/80 bg-muted/50 rounded px-2 py-1">{it.note}</div>
              {/if}
            </div>
          </div>

          <div class="flex items-center gap-1.5 shrink-0">
            <Button size="sm" variant="primary" onclick={() => openArchive(it)}>
              <FolderOutput size={13} /> 归档到目录
            </Button>
            <Button size="sm" variant="outline" onclick={() => openAttach(it)}>
              <StickyNote size={13} /> 附加到笔记
            </Button>
            {#if !it.read}
              <Button size="icon" variant="ghost" onclick={() => markRead(it)} title="标记已读">
                <Check size={14} />
              </Button>
            {/if}
            <Button size="icon" variant="ghost" onclick={() => remove(it)} title="移除记录" class="hover:text-destructive">
              <Trash2 size={14} />
            </Button>
          </div>
        </div>
      {/each}
    </div>
    {#if hasMore}
      <div class="text-center pt-1">
        <Button size="sm" variant="outline" disabled={loadingMore} onclick={() => void load(true)}>
          {loadingMore ? '加载中…' : `加载更多（剩余 ${Math.max(0, total - items.length)} 条）`}
        </Button>
      </div>
    {/if}
  {/if}
</div>

<Modal bind:open={archiveOpen} title="归档到存储目录" maxWidth="max-w-sm">
  <div class="space-y-3 text-xs">
    <div>
      <label class="block text-muted-foreground mb-1" for="ar-mount">目标挂载</label>
      <select id="ar-mount" bind:value={destMount} class="h-8.5 w-full rounded-[var(--radius)] border border-input bg-background px-2.5 text-sm">
        {#each appStore.mounts.filter((m) => !m.read_only) as m}
          <option value={m.id}>{m.name} ({m.id})</option>
        {/each}
      </select>
    </div>
    <div>
      <label class="block text-muted-foreground mb-1" for="ar-dir">目标目录（留空则存到根目录）</label>
      <Input id="ar-dir" bind:value={destDir} placeholder="例如：documents/2026" />
    </div>
    {#if feedback}<div class="text-destructive">{feedback}</div>{/if}
    <div class="flex justify-end gap-2 pt-1">
      <Button variant="ghost" onclick={() => (archiveOpen = false)}>取消</Button>
      <Button variant="primary" disabled={busy || !destMount} onclick={doArchive}>{busy ? '归档中…' : '确认归档'}</Button>
    </div>
  </div>
</Modal>

<Modal bind:open={attachOpen} title="附加到新笔记" maxWidth="max-w-md">
  <div class="space-y-3 text-xs">
    <textarea
      bind:value={memoContent}
      rows="4"
      class="w-full rounded-[var(--radius)] border border-input bg-background p-2.5 text-sm outline-none focus:ring-2 focus:ring-ring"
    ></textarea>
    {#if feedback}<div class="text-destructive">{feedback}</div>{/if}
    <div class="flex justify-end gap-2">
      <Button variant="ghost" onclick={() => (attachOpen = false)}>取消</Button>
      <Button variant="primary" disabled={busy} onclick={doAttach}>{busy ? '保存中…' : '发布笔记'}</Button>
    </div>
  </div>
</Modal>
