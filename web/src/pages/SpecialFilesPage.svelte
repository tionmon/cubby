<script lang="ts">
  import { api } from '$lib/api';
  import { appStore } from '$lib/auth.svelte';
  import { classifyFile, getExtension } from '$lib/file-kind';
  import { router } from '$lib/router.svelte';
  import { baseName, formatRelativeTime, parentPath } from '$lib/format';
  import type { RecentItem, StarItem } from '$lib/types';
  import FileIcon from '../components/FileIcon.svelte';
  import Button from '$lib/ui/Button.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import Input from '$lib/ui/Input.svelte';
  import Modal from '$lib/ui/Modal.svelte';
  import {
    Star,
    Clock,
    Download,
    ExternalLink,
    FolderPlus,
    ChevronDown,
    ChevronRight,
    Pencil,
    Trash2,
    ChevronsDownUp,
    ChevronsUpDown,
    Search,
  } from '@lucide/svelte';

  interface Props {
    mode: 'stars' | 'recents';
  }
  let { mode }: Props = $props();
  let recents = $state<RecentItem[]>([]);
  let loading = $state(false);
  let loadErr = $state('');

  // Collapsible group state persisted in localStorage
  const COLLAPSE_KEY = 'cubby-star-collapsed';
  const GROUP_PAGE_SIZE = 30;
  let collapsedGroups = $state<Set<string>>(loadCollapsed());
  let starQuery = $state('');
  let groupLimits = $state<Record<string, number>>({});

  function groupVisibleLimit(key: string): number {
    return groupLimits[key] || GROUP_PAGE_SIZE;
  }

  function showMoreInGroup(key: string) {
    groupLimits = { ...groupLimits, [key]: groupVisibleLimit(key) + GROUP_PAGE_SIZE };
  }

  // Group modals
  let newGroupOpen = $state(false);
  let newGroupName = $state('');
  let renameGroupOpen = $state(false);
  let renameFrom = $state('');
  let renameTo = $state('');
  let dragOverGroup = $state<string | null>(null);

  function loadCollapsed(): Set<string> {
    try {
      const raw = localStorage.getItem(COLLAPSE_KEY);
      if (raw) return new Set(JSON.parse(raw));
    } catch {}
    return new Set();
  }

  function saveCollapsed(set: Set<string>) {
    collapsedGroups = new Set(set);
    try {
      localStorage.setItem(COLLAPSE_KEY, JSON.stringify([...set]));
    } catch {}
  }

  function toggleGroup(name: string) {
    const next = new Set(collapsedGroups);
    if (next.has(name)) next.delete(name);
    else next.add(name);
    saveCollapsed(next);
  }

  // Group sections: all defined groups + ungrouped (""), filtered by optional search keyword
  let sections = $derived.by(() => {
    const kw = starQuery.trim().toLowerCase();
    const byGroup = new Map<string, StarItem[]>();
    if (!kw) {
      for (const g of appStore.starGroups) {
        byGroup.set(g, []);
      }
    }
    const ungrouped: StarItem[] = [];
    for (const item of appStore.stars) {
      const g = (item.group_name || '').trim();
      if (kw) {
        const hay = `${baseName(item.path)} ${item.mount_id}/${item.path} ${g || '未分组'}`.toLowerCase();
        if (!hay.includes(kw)) continue;
      }
      if (!g) {
        ungrouped.push(item);
      } else {
        if (!byGroup.has(g)) byGroup.set(g, []);
        byGroup.get(g)!.push(item);
      }
    }
    const out: { key: string; label: string; isDefault: boolean; items: StarItem[] }[] = [];
    for (const [name, items] of byGroup.entries()) {
      out.push({ key: name, label: name, isDefault: false, items });
    }
    if (ungrouped.length > 0 || (!kw && out.length === 0)) {
      out.push({ key: '', label: '未分组', isDefault: true, items: ungrouped });
    }
    return out;
  });

  let allCollapsed = $derived(sections.length > 0 && sections.every((s) => collapsedGroups.has(s.key)));

  function toggleExpandCollapseAll() {
    if (allCollapsed) {
      saveCollapsed(new Set());
    } else {
      saveCollapsed(new Set(sections.map((s) => s.key)));
    }
  }

  $effect(() => {
    let cancelled = false;
    loadErr = '';
    if (mode === 'recents') {
      loading = true;
      api<{ recents: RecentItem[] }>('/api/me/recents')
        .then((r) => {
          if (!cancelled) recents = r.recents || [];
        })
        .catch((e) => {
          if (!cancelled) {
            recents = [];
            loadErr = e instanceof Error ? e.message : '加载最近访问失败';
          }
        })
        .finally(() => {
          if (!cancelled) loading = false;
        });
    } else {
      loading = false;
      void appStore.refreshStars().catch(() => {});
    }
    return () => {
      cancelled = true;
    };
  });

  function looksLikeDir(p: string): boolean {
    const clean = p.replace(/\/+$/, '');
    if (!clean || p.endsWith('/')) return true;
    const base = baseName(clean);
    if (base.startsWith('.')) return false;
    return !getExtension(base) && classifyFile(base) === 'binary';
  }

  function goFolder(mountId: string, path: string) {
    const p = parentPath(path);
    router.push(
      p
        ? `/files/${encodeURIComponent(mountId)}/${p.split('/').map(encodeURIComponent).join('/')}`
        : `/files/${encodeURIComponent(mountId)}`,
    );
  }

  async function createGroup() {
    const name = newGroupName.trim();
    if (!name) return;
    await appStore.createStarGroup(name);
    newGroupName = '';
    newGroupOpen = false;
  }

  async function submitRenameGroup() {
    const to = renameTo.trim();
    if (!to || to === renameFrom) {
      renameGroupOpen = false;
      return;
    }
    await appStore.renameStarGroup(renameFrom, to);
    renameGroupOpen = false;
  }

  async function deleteGroup(name: string) {
    if (!confirm(`确定删除分组「${name}」吗？该分组内的收藏项将保留并移至「未分组」。`)) return;
    await appStore.deleteStarGroup(name);
  }

  function startDragStar(e: DragEvent, item: StarItem) {
    e.dataTransfer?.setData('application/x-cubby-star', JSON.stringify({ mount_id: item.mount_id, path: item.path }));
    e.dataTransfer!.effectAllowed = 'move';
  }

  async function dropOnGroup(e: DragEvent, targetGroup: string) {
    e.preventDefault();
    dragOverGroup = null;
    const raw = e.dataTransfer?.getData('application/x-cubby-star');
    if (!raw) return;
    try {
      const parsed = JSON.parse(raw) as { mount_id: string; path: string };
      await appStore.moveStarToGroup(parsed.mount_id, parsed.path, targetGroup);
    } catch {}
  }
</script>

<div class="flex-1 overflow-auto p-6 max-w-4xl mx-auto w-full space-y-4">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div class="flex items-center gap-2">
      {#if mode === 'stars'}<Star size={18} />{:else}<Clock size={18} />{/if}
      <div>
        <h1 class="text-base font-semibold">{mode === 'stars' ? '我的收藏' : '最近访问'}</h1>
        {#if mode === 'stars'}
          <p class="text-xs text-muted-foreground">支持创建自定义分组、拖拽或下拉归类，以及按组折叠/展开</p>
        {/if}
      </div>
    </div>

    {#if mode === 'stars'}
      <div class="flex flex-wrap items-center gap-1.5">
        <div class="relative w-48">
          <Search size={13} class="absolute left-2.5 top-1/2 -translate-y-1/2 text-muted-foreground" />
          <Input bind:value={starQuery} placeholder="筛选收藏或分组…" class="pl-8 h-8 text-xs" />
        </div>
        <Button size="sm" variant="outline" onclick={toggleExpandCollapseAll}>
          {#if allCollapsed}
            <ChevronsUpDown size={13} /> 全部展开
          {:else}
            <ChevronsDownUp size={13} /> 全部收起
          {/if}
        </Button>
        <Button size="sm" variant="primary" onclick={() => { newGroupName = ''; newGroupOpen = true; }}>
          <FolderPlus size={13} /> 新建分组
        </Button>
      </div>
    {/if}
  </div>

  {#if loading}
    <div class="py-12 text-center text-sm text-muted-foreground">加载中…</div>
  {:else if loadErr}
    <div class="rounded-[var(--radius)] border border-red-500/20 bg-red-500/10 p-6 text-center text-sm text-destructive">
      {loadErr}
    </div>
  {:else if mode === 'stars'}
    {#if appStore.stars.length === 0 && appStore.starGroups.length === 0}
      <div class="rounded-[var(--radius)] border border-border bg-card p-12 text-center text-sm text-muted-foreground space-y-2">
        <p>还没有收藏的文件，在文件列表中点击星标即可收藏。</p>
        <p class="text-xs">你也可以先点击右上角「新建分组」整理收藏分类。</p>
      </div>
    {:else if sections.length === 0}
      <div class="rounded-[var(--radius)] border border-border bg-card p-12 text-center text-sm text-muted-foreground space-y-2">
        <p>未找到与 “{starQuery.trim()}” 匹配的收藏项。</p>
        <div>
          <Button size="sm" variant="ghost" onclick={() => (starQuery = '')}>清除筛选</Button>
        </div>
      </div>
    {:else}
      <div class="space-y-3">
        {#each sections as sec (sec.key)}
          {@const isCollapsed = collapsedGroups.has(sec.key)}
          <section
            class={[
              'rounded-[var(--radius)] border bg-card overflow-hidden transition-colors',
              dragOverGroup === sec.key ? 'border-info ring-2 ring-info/30' : 'border-border',
            ]}
            ondragover={(e) => {
              if (e.dataTransfer?.types.includes('application/x-cubby-star')) {
                e.preventDefault();
                dragOverGroup = sec.key;
              }
            }}
            ondragleave={() => {
              if (dragOverGroup === sec.key) dragOverGroup = null;
            }}
            ondrop={(e) => void dropOnGroup(e, sec.key)}
          >
            <!-- Group Header -->
            <div class="flex items-center justify-between gap-2 px-3.5 py-2.5 bg-surface/60 border-b border-border/60">
              <button
                type="button"
                onclick={() => toggleGroup(sec.key)}
                class="flex items-center gap-2 text-sm font-medium text-foreground cursor-pointer flex-1 text-left"
              >
                {#if isCollapsed}
                  <ChevronRight size={15} class="text-muted-foreground shrink-0" />
                {:else}
                  <ChevronDown size={15} class="text-muted-foreground shrink-0" />
                {/if}
                <span>{sec.label}</span>
                <Badge variant="default">{sec.items.length}</Badge>
              </button>

              {#if !sec.isDefault}
                <div class="flex items-center gap-1 shrink-0">
                  <button
                    type="button"
                    onclick={() => { renameFrom = sec.key; renameTo = sec.key; renameGroupOpen = true; }}
                    title="重命名分组"
                    class="p-1 rounded hover:bg-accent text-muted-foreground hover:text-foreground cursor-pointer"
                  >
                    <Pencil size={13} />
                  </button>
                  <button
                    type="button"
                    onclick={() => deleteGroup(sec.key)}
                    title="删除分组"
                    class="p-1 rounded hover:bg-accent text-muted-foreground hover:text-destructive cursor-pointer"
                  >
                    <Trash2 size={13} />
                  </button>
                </div>
              {/if}
            </div>

            <!-- Group Items -->
            {#if !isCollapsed}
              {#if sec.items.length === 0}
                <div class="px-4 py-5 text-center text-xs text-muted-foreground">
                  此分组暂无收藏项，可将其他收藏拖拽至此或通过右侧下拉框移入
                </div>
              {:else}
                {@const visibleLimit = groupVisibleLimit(sec.key)}
                {@const shownItems = sec.items.slice(0, visibleLimit)}
                <div class="divide-y divide-border/60">
                  {#each shownItems as item (`${item.mount_id}:${item.path}`)}
                    {@const maybeDir = looksLikeDir(item.path)}
                    <div
                      draggable="true"
                      ondragstart={(e) => startDragStar(e, item)}
                      class="flex flex-wrap items-center justify-between gap-2 px-4 py-2.5 text-sm hover:bg-accent/50"
                    >
                      <div class="flex items-center gap-2.5 min-w-0 flex-1">
                        <FileIcon name={baseName(item.path)} isDir={maybeDir} size={17} />
                        <div class="min-w-0">
                          <div class="font-medium truncate">{baseName(item.path)}</div>
                          <div class="text-xs text-muted-foreground font-mono truncate">{item.mount_id}/{item.path}</div>
                        </div>
                      </div>
                      <div class="flex items-center gap-1.5 shrink-0">
                        <select
                          aria-label="移动到分组"
                          value={item.group_name || ''}
                          onchange={(e) => void appStore.moveStarToGroup(item.mount_id, item.path, (e.currentTarget as HTMLSelectElement).value)}
                          class="h-7 rounded-md border border-border bg-background px-2 text-xs text-muted-foreground hover:text-foreground cursor-pointer"
                        >
                          <option value="">未分组</option>
                          {#each appStore.starGroups as g}
                            <option value={g}>{g}</option>
                          {/each}
                        </select>
                        <Button size="sm" variant="ghost" onclick={() => goFolder(item.mount_id, item.path)}>
                          <ExternalLink size={13} /> 目录
                        </Button>
                        {#if maybeDir}
                          <a
                            href={`/api/fs/${encodeURIComponent(item.mount_id)}/zip?path=${encodeURIComponent(item.path)}`}
                            class="p-1.5 rounded hover:bg-accent text-muted-foreground hover:text-foreground"
                            title="打包下载 ZIP"
                          >
                            <Download size={14} />
                          </a>
                        {:else}
                          <a
                            href={`/api/fs/${encodeURIComponent(item.mount_id)}/raw?path=${encodeURIComponent(item.path)}`}
                            download={baseName(item.path)}
                            class="p-1.5 rounded hover:bg-accent text-muted-foreground hover:text-foreground"
                            title="下载"
                          >
                            <Download size={14} />
                          </a>
                        {/if}
                        <Button size="sm" variant="ghost" onclick={() => appStore.toggleStar(item.mount_id, item.path)}>
                          移除
                        </Button>
                      </div>
                    </div>
                  {/each}
                </div>
                {#if sec.items.length > visibleLimit}
                  <div class="border-t border-border/60 px-4 py-2 text-center bg-surface/30">
                    <Button size="sm" variant="ghost" onclick={() => showMoreInGroup(sec.key)}>
                      显示更多（剩余 {sec.items.length - visibleLimit} 项）
                    </Button>
                  </div>
                {/if}
              {/if}
            {/if}
          </section>
        {/each}
      </div>
    {/if}
  {:else}
    {#if recents.length === 0}
      <div class="rounded-[var(--radius)] border border-border bg-card p-12 text-center text-sm text-muted-foreground">
        暂无最近访问记录。
      </div>
    {:else}
      <div class="rounded-[var(--radius)] border border-border bg-card divide-y divide-border/60">
        {#each recents as item}
          <div class="flex items-center justify-between gap-3 px-4 py-2.5 text-sm hover:bg-accent/50">
            <div class="flex items-center gap-2.5 min-w-0">
              <FileIcon name={baseName(item.path)} size={17} />
              <div class="min-w-0">
                <div class="font-medium truncate">{baseName(item.path)}</div>
                <div class="text-xs text-muted-foreground font-mono truncate">{item.mount_id}/{item.path}</div>
              </div>
            </div>
            <div class="flex items-center gap-2 shrink-0">
              <Badge variant="outline">{formatRelativeTime(item.ts)}</Badge>
              <Button size="sm" variant="ghost" onclick={() => goFolder(item.mount_id, item.path)}>所在目录</Button>
              <a href={`/api/fs/${encodeURIComponent(item.mount_id)}/raw?path=${encodeURIComponent(item.path)}`} download={baseName(item.path)} class="p-1.5 rounded hover:bg-accent" title="下载">
                <Download size={14} />
              </a>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  {/if}
</div>

<Modal bind:open={newGroupOpen} title="新建收藏分组" maxWidth="max-w-sm">
  <form onsubmit={(e) => { e.preventDefault(); void createGroup(); }} class="space-y-3">
    <Input bind:value={newGroupName} placeholder="例如：工作文档、设计素材、常用工具" autofocus required />
    <div class="flex justify-end gap-2">
      <Button variant="ghost" onclick={() => (newGroupOpen = false)}>取消</Button>
      <Button type="submit" variant="primary">创建</Button>
    </div>
  </form>
</Modal>

<Modal bind:open={renameGroupOpen} title="重命名收藏分组" maxWidth="max-w-sm">
  <form onsubmit={(e) => { e.preventDefault(); void submitRenameGroup(); }} class="space-y-3">
    <Input bind:value={renameTo} autofocus required />
    <div class="flex justify-end gap-2">
      <Button variant="ghost" onclick={() => (renameGroupOpen = false)}>取消</Button>
      <Button type="submit" variant="primary">保存</Button>
    </div>
  </form>
</Modal>
