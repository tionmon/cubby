<script lang="ts">
  import { api, apiDelete, apiPatch } from '$lib/api';
  import { copyToClipboard } from '$lib/clipboard';
  import { buildShareDirectRawUrl, invalidateDirectRawUrlCache } from '$lib/direct-link';
  import { formatDateTime } from '$lib/format';
  import type { Share } from '$lib/types';
  import Button from '$lib/ui/Button.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import Input from '$lib/ui/Input.svelte';
  import Modal from '$lib/ui/Modal.svelte';
  import QRCodeBox from '../components/QRCodeBox.svelte';
  import { Plus, Copy, Check, QrCode, Trash2, Ban, KeyRound, Link2, FolderInput, Lock, Bot, Pencil, Search } from '@lucide/svelte';

  interface Props {
    onCreateNew?: (kind: 'code' | 'link' | 'dropzone') => void;
    refreshSignal?: number;
  }
  let { onCreateNew, refreshSignal = 0 }: Props = $props();

  const PAGE_SIZE = 30;
  let shares = $state<Share[]>([]);
  let total = $state(0);
  let hasMore = $state(false);
  let nextOffset = $state(0);
  let tab = $state<'all' | 'code' | 'link' | 'dropzone'>('all');
  let query = $state('');
  let loading = $state(true);
  let loadingMore = $state(false);
  let qrShare = $state<Share | null>(null);
  let qrOpen = $state(false);
  let copiedId = $state('');
  let slugShare = $state<Share | null>(null);
  let slugOpen = $state(false);
  let slugInput = $state('');
  let slugErr = $state('');
  let slugSaving = $state(false);

  async function load(append = false) {
    if (append) loadingMore = true;
    else loading = true;
    try {
      const q = new URLSearchParams({
        limit: String(PAGE_SIZE),
        offset: String(append ? nextOffset : 0),
      });
      if (tab !== 'all') q.set('kind', tab);
      if (query.trim()) q.set('q', query.trim());
      const res = await api<{ shares: Share[]; total?: number; has_more?: boolean; next_offset?: number }>(`/api/shares?${q}`);
      const list = res.shares || [];
      shares = append ? [...shares, ...list] : list;
      total = res.total ?? shares.length;
      hasMore = !!res.has_more;
      nextOffset = res.next_offset ?? shares.length;
    } finally {
      loading = false;
      loadingMore = false;
    }
  }

  $effect(() => {
    void refreshSignal;
    void tab;
    void load(false);
  });

  function shareUrl(sh: Share): string {
    const origin = window.location.origin;
    if (sh.kind === 'dropzone') return `${origin}/d/${sh.slug || sh.id}`;
    if (sh.kind === 'code' && sh.code) return `${origin}/c?code=${sh.code}`;
    return `${origin}/s/${sh.slug || sh.id}`;
  }

  function slugPreview(sh: Share, rawSlug: string): { label: string; url: string } {
    const origin = window.location.origin;
    const slug = encodeURIComponent(rawSlug.trim());
    if (sh.kind === 'dropzone') {
      return { label: '收集箱链接预览', url: `${origin}/d/${slug}` };
    }
    const isSingleFile = sh.kind === 'link' && !sh.is_dir && !!sh.items && sh.items.length === 1;
    if (isSingleFile) {
      return { label: '直链预览', url: `${origin}/r/${slug}` };
    }
    return { label: '分享链接预览', url: `${origin}/s/${slug}` };
  }

  async function copy(sh: Share) {
    const ok = await copyToClipboard(shareUrl(sh));
    if (ok) {
      copiedId = sh.id;
      setTimeout(() => (copiedId = ''), 1500);
    }
  }

  async function copyRaw(sh: Share) {
    const u = buildShareDirectRawUrl(sh);
    if (!u) return;
    const ok = await copyToClipboard(u);
    if (ok) {
      copiedId = `raw:${sh.id}`;
      setTimeout(() => (copiedId = ''), 1500);
    }
  }

  function openSlugModal(sh: Share) {
    slugShare = sh;
    slugInput = sh.slug || '';
    slugErr = '';
    slugOpen = true;
  }

  async function saveSlug() {
    if (!slugShare) return;
    slugSaving = true;
    slugErr = '';
    try {
      await apiPatch(`/api/shares/${slugShare.id}`, { slug: slugInput.trim() });
      invalidateDirectRawUrlCache();
      slugOpen = false;
      await load();
    } catch (e) {
      slugErr = e instanceof Error ? e.message : '保存别名失败';
    } finally {
      slugSaving = false;
    }
  }

  async function toggleRevoke(sh: Share) {
    await apiPatch(`/api/shares/${sh.id}`, { revoked: !sh.revoked });
    invalidateDirectRawUrlCache();
    await load();
  }

  async function remove(sh: Share) {
    if (!confirm(`确定删除分享 “${sh.title}” 吗？`)) return;
    await apiDelete(`/api/shares/${sh.id}`);
    invalidateDirectRawUrlCache();
    await load();
  }
</script>

<div class="flex-1 overflow-auto p-6 max-w-5xl mx-auto w-full space-y-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h1 class="text-base font-semibold">分享管理</h1>
      <p class="text-xs text-muted-foreground mt-0.5">管理取件码快递、正式分享链接与反向收集箱</p>
    </div>
    <div class="flex items-center gap-1.5">
      <Button size="sm" variant="outline" onclick={() => onCreateNew?.('dropzone')}>
        <FolderInput size={13} /> 新建收集箱
      </Button>
      <Button size="sm" variant="primary" onclick={() => onCreateNew?.('code')}>
        <Plus size={13} /> 创建分享
      </Button>
    </div>
  </div>

  <!-- Filter Tabs & Search -->
  <div class="flex flex-wrap items-center justify-between gap-2.5">
    <div class="inline-flex items-center gap-2">
      <div class="inline-flex rounded-[var(--radius)] bg-muted p-1 text-xs">
        {#each [['all', '全部'], ['code', '取件码'], ['link', '分享链接'], ['dropzone', '收集箱']] as [k, label]}
          <button
            type="button"
            onclick={() => (tab = k as any)}
            class={['px-3 py-1 rounded-md font-medium cursor-pointer transition-colors', tab === k ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground']}
          >{label}</button>
        {/each}
      </div>
      {#if !loading}
        <span class="text-xs text-muted-foreground">共 {total} 条</span>
      {/if}
    </div>

    <form onsubmit={(e) => { e.preventDefault(); void load(false); }} class="flex items-center gap-1.5">
      <div class="relative w-56">
        <Search size={13} class="absolute left-2.5 top-1/2 -translate-y-1/2 text-muted-foreground" />
        <Input bind:value={query} placeholder="搜索标题、别名、取件码、文件名…" class="pl-8 h-8 text-xs" />
      </div>
      <Button type="submit" size="sm" variant="secondary">搜索</Button>
      {#if query.trim()}
        <Button size="sm" variant="ghost" onclick={() => { query = ''; void load(false); }}>清除</Button>
      {/if}
    </form>
  </div>

  {#if loading}
    <div class="py-12 text-center text-sm text-muted-foreground">加载中…</div>
  {:else if shares.length === 0}
    <div class="rounded-[var(--radius)] border border-border bg-card p-12 text-center text-sm text-muted-foreground">
      {query.trim() ? '未找到匹配的分享记录。' : '暂无分享记录，点击右上角即可生成取件码或收集箱。'}
    </div>
  {:else}
    <div class="rounded-[var(--radius)] border border-border bg-card divide-y divide-border/60">
      {#each shares as sh (sh.id)}
        <div class="flex flex-wrap items-center justify-between gap-3 px-4 py-3 text-xs hover:bg-accent/30">
          <div class="min-w-0 flex-1 space-y-1">
            <div class="flex items-center gap-2 flex-wrap">
              {#if sh.kind === 'code'}
                <KeyRound size={14} class="text-info shrink-0" />
              {:else if sh.kind === 'dropzone'}
                <FolderInput size={14} class="text-success shrink-0" />
              {:else}
                <Link2 size={14} class="text-muted-foreground shrink-0" />
              {/if}
              <span class="text-sm font-medium text-foreground truncate">{sh.title}</span>
              {#if sh.code_formatted}
                <Badge variant="info"><span class="font-mono tracking-wider">{sh.code_formatted}</span></Badge>
              {/if}
              {#if sh.slug}
                <Badge variant="outline">/{sh.slug}</Badge>
              {/if}
              {#if sh.has_password}
                <Badge variant="outline"><Lock size={10} /> 口令</Badge>
              {/if}
              {#if sh.revoked}
                <Badge variant="destructive">已撤销</Badge>
              {/if}
            </div>
            <div class="flex flex-wrap items-center gap-3 text-muted-foreground">
              <span>{sh.kind === 'dropzone' ? '收集箱' : sh.kind === 'code' ? '快递柜' : '链接'}</span>
              {#if sh.kind !== 'dropzone'}
                <span>下载 {sh.downloads}{sh.max_downloads ? ` / ${sh.max_downloads}` : ' 次'}</span>
              {:else}
                <span>落地：{sh.mount_id}/{sh.path || ''}</span>
              {/if}
              <span>{sh.expires_at ? `过期：${formatDateTime(sh.expires_at)}` : '永不过期'}</span>
            </div>
          </div>

          <div class="flex items-center gap-1 shrink-0">
            {#if buildShareDirectRawUrl(sh)}
              <Button size="sm" variant="outline" onclick={() => copyRaw(sh)} title="复制直链 (/r/...)">
                {#if copiedId === `raw:${sh.id}`}<Check size={13} /> 已复制{:else}<Bot size={13} /> 直链{/if}
              </Button>
            {/if}
            <Button size="sm" variant="outline" onclick={() => copy(sh)}>
              {#if copiedId === sh.id}<Check size={13} /> 已复制{:else}<Copy size={13} /> 链接{/if}
            </Button>
            {#if sh.kind !== 'code'}
              <Button size="icon" variant="ghost" onclick={() => openSlugModal(sh)} title="设置短链别名 (slug)">
                <Pencil size={13} />
              </Button>
            {/if}
            <Button size="icon" variant="ghost" onclick={() => { qrShare = sh; qrOpen = true; }} title="二维码">
              <QrCode size={14} />
            </Button>
            <Button size="icon" variant="ghost" onclick={() => toggleRevoke(sh)} title={sh.revoked ? '恢复' : '撤销'}>
              <Ban size={14} />
            </Button>
            <Button size="icon" variant="ghost" onclick={() => remove(sh)} title="删除" class="hover:text-destructive">
              <Trash2 size={14} />
            </Button>
          </div>
        </div>
      {/each}
    </div>
    {#if hasMore}
      <div class="text-center pt-1">
        <Button size="sm" variant="outline" disabled={loadingMore} onclick={() => void load(true)}>
          {loadingMore ? '加载中…' : `加载更多（剩余 ${Math.max(0, total - shares.length)} 条）`}
        </Button>
      </div>
    {/if}
  {/if}
</div>

<Modal bind:open={qrOpen} title={qrShare?.title || '分享二维码'} maxWidth="max-w-xs">
  {#if qrShare}
    {@const url = shareUrl(qrShare)}
    <div class="flex flex-col items-center gap-3 text-center">
      {#if qrShare.code_formatted}
        <div class="text-2xl font-mono font-bold tracking-[0.2em]">{qrShare.code_formatted}</div>
      {/if}
      <QRCodeBox value={url} size={196} />
      <div class="text-[11px] font-mono text-muted-foreground break-all">{url}</div>
    </div>
  {/if}
</Modal>

<Modal bind:open={slugOpen} title="自定义短链别名 (Slug)" description="支持字母、数字、点、短横线与下划线（如 deploy.sh 或 init-vps），留空则恢复默认随机 ID" maxWidth="max-w-sm">
  {#if slugShare}
    <form onsubmit={(e) => { e.preventDefault(); void saveSlug(); }} class="space-y-3 text-xs">
      <Input bind:value={slugInput} placeholder="例如：deploy.sh、cover.png" class="font-mono" autofocus />
      {#if slugInput.trim()}
        {@const prev = slugPreview(slugShare, slugInput)}
        <div class="text-[11px] font-mono text-muted-foreground break-all">
          {prev.label}：{prev.url}
        </div>
      {/if}
      {#if slugErr}
        <div class="text-destructive">{slugErr}</div>
      {/if}
      <div class="flex justify-end gap-2">
        <Button variant="ghost" onclick={() => (slugOpen = false)}>取消</Button>
        <Button type="submit" variant="primary" disabled={slugSaving}>{slugSaving ? '保存中…' : '保存别名'}</Button>
      </div>
    </form>
  {/if}
</Modal>
