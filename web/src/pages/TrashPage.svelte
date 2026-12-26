<script lang="ts">
  import { api, apiDelete, apiPost } from '$lib/api';
  import { router } from '$lib/router.svelte';
  import { formatBytes, formatDateTime, formatRelativeTime, parentPath } from '$lib/format';
  import Button from '$lib/ui/Button.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import FileIcon from '../components/FileIcon.svelte';
  import {
    Trash2,
    RotateCcw,
    RefreshCw,
    CheckCircle2,
    AlertCircle,
    FolderOpen,
    Clock,
    X,
  } from '@lucide/svelte';

  interface TrashItem {
    id: number;
    user_id: number;
    mount_id: string;
    orig_path: string;
    name: string;
    is_dir: boolean;
    size: number;
    mime: string;
    deleted_at: number;
    expires_at: number;
  }

  interface TrashListResp {
    items: TrashItem[];
    total: number;
    has_more: boolean;
    next_offset: number;
  }

  const PAGE_SIZE = 50;

  let items = $state<TrashItem[]>([]);
  let total = $state(0);
  let hasMore = $state(false);
  let nextOffset = $state(0);
  let loading = $state(true);
  let loadingMore = $state(false);
  let busyId = $state<number | null>(null);
  let emptying = $state(false);
  let error = $state('');
  let banner = $state<{ text: string; mountId?: string; dirPath?: string } | null>(null);
  let loadSeq = 0;

  async function load(append = false) {
    const seq = ++loadSeq;
    if (append) loadingMore = true;
    else loading = true;
    error = '';
    try {
      const q = new URLSearchParams({
        limit: String(PAGE_SIZE),
        offset: String(append ? nextOffset : 0),
      });
      const res = await api<TrashListResp>(`/api/trash?${q}`);
      if (seq !== loadSeq) return;
      const list = res.items || [];
      items = append ? [...items, ...list] : list;
      total = res.total ?? items.length;
      hasMore = !!res.has_more;
      nextOffset = res.next_offset ?? items.length;
    } catch (e) {
      if (seq !== loadSeq) return;
      error = e instanceof Error ? e.message : '加载回收站失败';
    } finally {
      if (seq === loadSeq) {
        loading = false;
        loadingMore = false;
      }
    }
  }

  $effect(() => {
    void load(false);
  });

  function remainingDays(expiresAt: number): { label: string; urgent: boolean } {
    if (!expiresAt) return { label: '—', urgent: false };
    const ms = (expiresAt < 1e12 ? expiresAt * 1000 : expiresAt) - Date.now();
    if (ms <= 0) return { label: '即将清理', urgent: true };
    const days = Math.ceil(ms / 86400000);
    return { label: `剩余 ${days} 天`, urgent: days <= 3 };
  }

  function fileUrl(mountId: string, dirPath: string): string {
    const clean = dirPath.replace(/^\/+|\/+$/g, '');
    return clean
      ? `/files/${encodeURIComponent(mountId)}/${clean.split('/').map(encodeURIComponent).join('/')}`
      : `/files/${encodeURIComponent(mountId)}`;
  }

  async function restoreItem(item: TrashItem) {
    busyId = item.id;
    error = '';
    try {
      const res = await apiPost<{ ok: boolean; mount_id: string; path: string }>(`/api/trash/${item.id}/restore`);
      items = items.filter((x) => x.id !== item.id);
      total = Math.max(0, total - 1);
      nextOffset = items.length;
      const restoredMount = res.mount_id || item.mount_id;
      const restoredPath = res.path || item.orig_path;
      const destDir = item.is_dir ? restoredPath : parentPath(restoredPath);
      banner = {
        text: `已还原至 ${restoredMount}/${restoredPath}`,
        mountId: restoredMount,
        dirPath: destDir,
      };
      if (items.length === 0 && hasMore) {
        void load(false);
      }
    } catch (e) {
      error = e instanceof Error ? e.message : '还原失败';
    } finally {
      busyId = null;
    }
  }

  async function deletePermanent(item: TrashItem) {
    if (!confirm(`确定彻底删除「${item.name}」吗？此操作不可恢复。`)) return;
    busyId = item.id;
    error = '';
    try {
      await apiDelete(`/api/trash/${item.id}`);
      items = items.filter((x) => x.id !== item.id);
      total = Math.max(0, total - 1);
      nextOffset = items.length;
      banner = { text: `已彻底删除「${item.name}」` };
      if (items.length === 0 && hasMore) {
        void load(false);
      }
    } catch (e) {
      error = e instanceof Error ? e.message : '彻底删除失败';
    } finally {
      busyId = null;
    }
  }

  async function emptyTrash() {
    if (total === 0 && items.length === 0) return;
    if (!confirm('确定清空回收站吗？所有项目将被彻底删除，此操作不可恢复。')) return;
    emptying = true;
    error = '';
    try {
      const res = await apiPost<{ ok: boolean; deleted?: number }>('/api/trash/empty');
      const count = res.deleted ?? total;
      items = [];
      total = 0;
      hasMore = false;
      nextOffset = 0;
      banner = { text: `回收站已清空（共彻底删除 ${count} 项）` };
    } catch (e) {
      error = e instanceof Error ? e.message : '清空回收站失败';
    } finally {
      emptying = false;
    }
  }
</script>

<div class="flex-1 overflow-auto p-6 max-w-5xl mx-auto w-full space-y-5">
  <!-- Header -->
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div>
      <div class="flex items-center gap-2">
        <h1 class="text-base font-semibold flex items-center gap-2">
          <Trash2 size={17} /> 回收站
        </h1>
        {#if !loading}
          <Badge variant="outline">共 {total} 项</Badge>
        {/if}
      </div>
      <p class="text-xs text-muted-foreground mt-0.5">
        删除的文件和目录会保留 30 天，支持随时一键还原或彻底清除
      </p>
    </div>

    <div class="flex items-center gap-2 shrink-0">
      <Button size="sm" variant="outline" disabled={loading} onclick={() => void load(false)} title="刷新">
        <RefreshCw size={13} /> 刷新
      </Button>
      <Button
        size="sm"
        variant="destructive"
        disabled={emptying || (total === 0 && items.length === 0)}
        onclick={() => void emptyTrash()}
      >
        <Trash2 size={13} /> {emptying ? '清空中…' : '清空回收站'}
      </Button>
    </div>
  </div>

  <!-- Feedback Banners -->
  {#if banner}
    <div
      role="status"
      class="rounded-[var(--radius)] border border-emerald-500/25 bg-emerald-500/10 px-3.5 py-2.5 text-xs flex flex-wrap items-center justify-between gap-2"
    >
      <div class="flex items-center gap-2 min-w-0 text-foreground">
        <CheckCircle2 size={14} class="text-success shrink-0" />
        <span class="break-all font-mono">{banner.text}</span>
      </div>
      <div class="flex items-center gap-2 shrink-0">
        {#if banner.mountId}
          <Button
            size="sm"
            variant="outline"
            onclick={() => router.push(fileUrl(banner!.mountId!, banner!.dirPath || ''))}
          >
            <FolderOpen size={12} /> 前往目录
          </Button>
        {/if}
        <button
          type="button"
          onclick={() => (banner = null)}
          class="p-1 rounded hover:bg-accent text-muted-foreground hover:text-foreground cursor-pointer"
          aria-label="关闭提示"
        >
          <X size={13} />
        </button>
      </div>
    </div>
  {/if}

  {#if error}
    <div
      role="alert"
      class="rounded-[var(--radius)] border border-red-500/25 bg-red-500/10 px-3.5 py-2.5 text-xs text-destructive flex items-center justify-between gap-2"
    >
      <div class="flex items-center gap-2 min-w-0">
        <AlertCircle size={14} class="shrink-0" />
        <span>{error}</span>
      </div>
      <button
        type="button"
        onclick={() => (error = '')}
        class="p-1 rounded hover:bg-red-500/15 cursor-pointer"
        aria-label="关闭错误"
      >
        <X size={13} />
      </button>
    </div>
  {/if}

  <!-- Content List -->
  {#if loading}
    <div class="py-12 text-center text-sm text-muted-foreground">加载中…</div>
  {:else if items.length === 0}
    <div class="rounded-[var(--radius)] border border-border bg-card p-12 text-center space-y-2">
      <Trash2 size={28} class="mx-auto text-muted-foreground/60" />
      <div class="text-sm font-medium text-foreground">回收站为空</div>
      <p class="text-xs text-muted-foreground">删除的文件和目录会暂存在这里，30 天内可随时还原。</p>
    </div>
  {:else}
    <div class="rounded-[var(--radius)] border border-border bg-card divide-y divide-border/60">
      {#each items as item (item.id)}
        {@const exp = remainingDays(item.expires_at)}
        {@const itemBusy = busyId === item.id || emptying}
        <div class="flex flex-wrap items-center justify-between gap-3 px-4 py-3 text-xs hover:bg-accent/30 transition-colors">
          <div class="flex items-start gap-3 min-w-0 flex-1">
            <div class="pt-0.5">
              <FileIcon name={item.name} isDir={item.is_dir} mime={item.mime} size={20} />
            </div>
            <div class="min-w-0 space-y-1 flex-1">
              <div class="flex items-center gap-2 flex-wrap">
                <span class="text-sm font-medium text-foreground truncate max-w-full">{item.name}</span>
                {#if item.is_dir}
                  <Badge variant="outline">目录</Badge>
                {/if}
                <Badge variant={exp.urgent ? 'warning' : 'default'}>
                  <Clock size={10} /> {exp.label}
                </Badge>
              </div>
              <div class="text-muted-foreground font-mono truncate" title={`${item.mount_id}/${item.orig_path}`}>
                原路径：{item.mount_id}/{item.orig_path}
              </div>
              <div class="flex flex-wrap items-center gap-3 text-muted-foreground">
                <span class="font-mono">{item.is_dir && item.size === 0 ? '—' : formatBytes(item.size)}</span>
                <span title={formatDateTime(item.deleted_at)}>删除于 {formatRelativeTime(item.deleted_at)}</span>
                {#if item.expires_at}
                  <span class="hidden sm:inline">将于 {formatDateTime(item.expires_at)} 过期</span>
                {/if}
              </div>
            </div>
          </div>

          <div class="flex items-center gap-1.5 shrink-0">
            <Button
              size="sm"
              variant="primary"
              disabled={itemBusy}
              onclick={() => void restoreItem(item)}
            >
              <RotateCcw size={12} /> 还原
            </Button>
            <Button
              size="sm"
              variant="outline"
              class="hover:text-destructive hover:border-destructive/40"
              disabled={itemBusy}
              onclick={() => void deletePermanent(item)}
            >
              <Trash2 size={12} /> 彻底删除
            </Button>
          </div>
        </div>
      {/each}
    </div>

    {#if hasMore}
      <div class="text-center pt-1">
        <Button size="sm" variant="outline" disabled={loadingMore} onclick={() => void load(true)}>
          {loadingMore ? '加载中…' : `加载更多（剩余 ${Math.max(0, total - items.length)} 项）`}
        </Button>
      </div>
    {/if}
  {/if}
</div>
