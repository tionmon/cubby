<script lang="ts">
  import { appStore } from '$lib/auth.svelte';
  import { router } from '$lib/router.svelte';
  import { theme } from '$lib/theme.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import {
    Plus,
    FolderOpen,
    Clock,
    Star,
    Trash2,
    StickyNote,
    Inbox,
    Share2,
    Radio,
    CloudDownload,
    Wifi,
    HardDrive,
    Settings,
    Sun,
    Moon,
    Monitor,
    Search,
    PanelLeftClose,
    PanelLeftOpen,
    LogOut,
    LogIn,
    Upload,
    KeyRound,
    FolderInput,
    ChevronDown,
  } from '@lucide/svelte';

  interface Props {
    collapsed?: boolean;
    onToggleCollapse?: () => void;
    onOpenCommand?: () => void;
    onNewAction?: (action: 'upload' | 'memo' | 'code' | 'dropzone') => void;
    onDropToMemo?: (mountId: string, path: string, name: string) => void;
    onDropToShare?: (mountId: string, path: string, name: string) => void;
    onNavigate?: () => void;
  }

  let {
    collapsed = false,
    onToggleCollapse,
    onOpenCommand,
    onNewAction,
    onDropToMemo,
    onDropToShare,
    onNavigate,
  }: Props = $props();

  let newMenuOpen = $state(false);
  let newMenuWrap = $state<HTMLDivElement | null>(null);
  let dragOverTarget = $state<'' | 'memo' | 'share'>('');

  $effect(() => {
    if (!newMenuOpen) return;
    const onPointerDown = (e: PointerEvent) => {
      if (newMenuWrap && !newMenuWrap.contains(e.target as Node)) {
        newMenuOpen = false;
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') newMenuOpen = false;
    };
    document.addEventListener('pointerdown', onPointerDown, true);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown, true);
      document.removeEventListener('keydown', onKeyDown);
    };
  });

  function go(path: string) {
    router.push(path);
    onNavigate?.();
  }

  function isActive(prefix: string): boolean {
    if (prefix === '/') return router.path === '/' || router.path.startsWith('/files');
    return router.path === prefix || router.path.startsWith(prefix + '/');
  }

  function isMountActive(mountId: string): boolean {
    return router.path === `/files/${mountId}` || router.path.startsWith(`/files/${mountId}/`);
  }

  function parseDraggedFile(e: DragEvent): { mountId: string; path: string; name: string } | null {
    const raw = e.dataTransfer?.getData('application/x-cubby-file');
    if (!raw) return null;
    try {
      return JSON.parse(raw);
    } catch {
      return null;
    }
  }

  function handleDrop(e: DragEvent, target: 'memo' | 'share') {
    e.preventDefault();
    dragOverTarget = '';
    const payload = parseDraggedFile(e);
    if (!payload) return;
    if (target === 'memo') onDropToMemo?.(payload.mountId, payload.path, payload.name);
    if (target === 'share') onDropToShare?.(payload.mountId, payload.path, payload.name);
  }
</script>

<aside
  class={[
    'flex flex-col h-full bg-sidebar text-sidebar-foreground border-r border-sidebar-border select-none transition-all duration-150',
    collapsed ? 'w-14' : 'w-60',
  ]}
>
  <!-- Brand + Command Trigger -->
  <div class="flex items-center justify-between gap-2 px-3 h-13 border-b border-sidebar-border shrink-0">
    {#if !collapsed}
      <button type="button" onclick={() => go('/')} class="flex items-center gap-2 text-foreground font-semibold tracking-tight cursor-pointer">
        <img src="/favicon.svg" alt="Cubby" class="h-6 w-6 rounded-md" />
        <span class="text-sm">Cubby</span>
        <span class="text-[11px] font-normal text-muted-foreground">格子</span>
      </button>
      <div class="flex items-center gap-1">
        <button
          type="button"
          onclick={onOpenCommand}
          title="全局搜索与命令 (⌘K)"
          class="inline-flex items-center gap-1 rounded-md border border-border bg-background px-1.5 py-0.5 text-[11px] font-mono text-muted-foreground hover:text-foreground cursor-pointer"
        >
          <Search size={11} /> ⌘K
        </button>
        {#if onToggleCollapse}
          <button
            type="button"
            onclick={onToggleCollapse}
            title="收起侧栏"
            class="p-1 rounded-md hover:bg-accent text-muted-foreground hover:text-foreground cursor-pointer"
          >
            <PanelLeftClose size={15} />
          </button>
        {/if}
      </div>
    {:else}
      <button
        type="button"
        onclick={onToggleCollapse}
        title="展开侧栏"
        class="mx-auto p-1.5 rounded-md hover:bg-accent text-muted-foreground hover:text-foreground cursor-pointer"
      >
        <PanelLeftOpen size={16} />
      </button>
    {/if}
  </div>

  <!-- [+ 新建] Quick Menu -->
  {#if appStore.user}
    <div bind:this={newMenuWrap} class="px-2.5 pt-2.5 pb-1 relative">
      <button
        type="button"
        aria-haspopup="menu"
        aria-expanded={newMenuOpen}
        onclick={() => (newMenuOpen = !newMenuOpen)}
        class={[
          'w-full flex items-center justify-center gap-1.5 h-8.5 rounded-[var(--radius)] bg-primary text-primary-foreground text-xs font-medium hover:opacity-90 cursor-pointer shadow-xs',
          collapsed ? 'px-0' : 'px-3 justify-between',
        ]}
      >
        <span class="flex items-center gap-1.5">
          <Plus size={14} />
          {#if !collapsed}<span>新建</span>{/if}
        </span>
        {#if !collapsed}<ChevronDown size={13} />{/if}
      </button>

      {#if newMenuOpen}
        <div
          class="absolute left-2.5 right-2.5 top-12 z-40 rounded-[var(--radius)] border border-border bg-popover text-popover-foreground shadow-lg p-1 text-xs space-y-0.5 min-w-44"
          onmouseleave={() => (newMenuOpen = false)}
          role="menu"
          tabindex="-1"
        >
          <button
            type="button"
            class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer"
            onclick={() => { newMenuOpen = false; onNewAction?.('upload'); }}
          >
            <Upload size={13} /> 上传文件
          </button>
          <button
            type="button"
            class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer"
            onclick={() => { newMenuOpen = false; onNewAction?.('memo'); }}
          >
            <StickyNote size={13} /> 新建笔记
          </button>
          <button
            type="button"
            class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer"
            onclick={() => { newMenuOpen = false; onNewAction?.('code'); }}
          >
            <KeyRound size={13} /> 生成取件码
          </button>
          <button
            type="button"
            class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer"
            onclick={() => { newMenuOpen = false; onNewAction?.('dropzone'); }}
          >
            <FolderInput size={13} /> 新建收集箱
          </button>
        </div>
      {/if}
    </div>
  {:else}
    <div class="px-2.5 pt-2.5 pb-1">
      <button
        type="button"
        onclick={() => go('/login')}
        class="w-full flex items-center justify-center gap-1.5 h-8.5 rounded-[var(--radius)] bg-primary text-primary-foreground text-xs font-medium hover:opacity-90 cursor-pointer shadow-xs"
        title="登录工作区"
      >
        <LogIn size={14} />
        {#if !collapsed}<span>登录</span>{/if}
      </button>
    </div>
  {/if}

  <!-- Nav Sections -->
  <nav class="flex-1 overflow-y-auto px-2 py-2 space-y-4 text-xs">
    <!-- Browse -->
    <div class="space-y-0.5">
      {#if !collapsed}<div class="px-2 pb-1 text-[10px] font-medium uppercase tracking-wider text-muted-foreground/80">浏览</div>{/if}
      <button
        type="button"
        onclick={() => go(appStore.mounts[0] ? `/files/${appStore.mounts[0].id}` : '/')}
        class={['w-full flex items-center gap-2.5 px-2.5 py-1.5 rounded-md cursor-pointer transition-colors', isActive('/') ? 'bg-accent text-foreground font-medium' : 'hover:bg-accent/70 hover:text-foreground']}
        title="全部文件"
      >
        <FolderOpen size={15} class="shrink-0" />
        {#if !collapsed}<span class="truncate">全部文件</span>{/if}
      </button>
      {#if appStore.user}
        <button
          type="button"
          onclick={() => go('/recents')}
          class={['w-full flex items-center gap-2.5 px-2.5 py-1.5 rounded-md cursor-pointer transition-colors', isActive('/recents') ? 'bg-accent text-foreground font-medium' : 'hover:bg-accent/70 hover:text-foreground']}
          title="最近访问"
        >
          <Clock size={15} class="shrink-0" />
          {#if !collapsed}<span class="truncate">最近</span>{/if}
        </button>
        <button
          type="button"
          onclick={() => go('/stars')}
          class={['w-full flex items-center gap-2.5 px-2.5 py-1.5 rounded-md cursor-pointer transition-colors', isActive('/stars') ? 'bg-accent text-foreground font-medium' : 'hover:bg-accent/70 hover:text-foreground']}
          title="收藏夹"
        >
          <Star size={15} class="shrink-0" />
          {#if !collapsed}<span class="truncate">收藏</span>{/if}
        </button>
        <button
          type="button"
          onclick={() => go('/trash')}
          class={['w-full flex items-center gap-2.5 px-2.5 py-1.5 rounded-md cursor-pointer transition-colors', isActive('/trash') ? 'bg-accent text-foreground font-medium' : 'hover:bg-accent/70 hover:text-foreground']}
          title="回收站"
        >
          <Trash2 size={15} class="shrink-0" />
          {#if !collapsed}<span class="truncate">回收站</span>{/if}
        </button>
      {/if}
    </div>

    <!-- Workspace -->
    {#if appStore.user}
      <div class="space-y-0.5">
        {#if !collapsed}<div class="px-2 pb-1 text-[10px] font-medium uppercase tracking-wider text-muted-foreground/80">工作区</div>{/if}
        <button
          type="button"
          onclick={() => go('/memos')}
          ondragover={(e) => { e.preventDefault(); dragOverTarget = 'memo'; }}
          ondragleave={() => (dragOverTarget = '')}
          ondrop={(e) => handleDrop(e, 'memo')}
          class={[
            'w-full flex items-center gap-2.5 px-2.5 py-1.5 rounded-md cursor-pointer transition-colors',
            dragOverTarget === 'memo' ? 'ring-2 ring-info bg-blue-500/10 text-foreground' :
            isActive('/memos') ? 'bg-accent text-foreground font-medium' : 'hover:bg-accent/70 hover:text-foreground',
          ]}
          title="笔记（可拖入文件作为附件）"
        >
          <StickyNote size={15} class="shrink-0" />
          {#if !collapsed}<span class="truncate">笔记</span>{/if}
        </button>

        <button
          type="button"
          onclick={() => go('/inbox')}
          class={['w-full flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-md cursor-pointer transition-colors', isActive('/inbox') ? 'bg-accent text-foreground font-medium' : 'hover:bg-accent/70 hover:text-foreground']}
          title="统一收件箱"
        >
          <span class="flex items-center gap-2.5 min-w-0">
            <Inbox size={15} class="shrink-0" />
            {#if !collapsed}<span class="truncate">收件箱</span>{/if}
          </span>
          {#if !collapsed && appStore.unreadInbox > 0}
            <Badge variant="info">{appStore.unreadInbox}</Badge>
          {/if}
        </button>

        <button
          type="button"
          onclick={() => go('/shares')}
          ondragover={(e) => { e.preventDefault(); dragOverTarget = 'share'; }}
          ondragleave={() => (dragOverTarget = '')}
          ondrop={(e) => handleDrop(e, 'share')}
          class={[
            'w-full flex items-center gap-2.5 px-2.5 py-1.5 rounded-md cursor-pointer transition-colors',
            dragOverTarget === 'share' ? 'ring-2 ring-info bg-blue-500/10 text-foreground' :
            isActive('/shares') ? 'bg-accent text-foreground font-medium' : 'hover:bg-accent/70 hover:text-foreground',
          ]}
          title="分享管理（可拖入文件生成取件码）"
        >
          <Share2 size={15} class="shrink-0" />
          {#if !collapsed}<span class="truncate">分享管理</span>{/if}
        </button>

        <button
          type="button"
          onclick={() => go('/lan')}
          class={['w-full flex items-center gap-2.5 px-2.5 py-1.5 rounded-md cursor-pointer transition-colors', isActive('/lan') ? 'bg-accent text-foreground font-medium' : 'hover:bg-accent/70 hover:text-foreground']}
          title="局域网快传 (LocalSend)"
        >
          <Radio size={15} class="shrink-0" />
          {#if !collapsed}<span class="truncate">局域网快传</span>{/if}
        </button>

        <button
          type="button"
          onclick={() => go('/fetch')}
          class={['w-full flex items-center gap-2.5 px-2.5 py-1.5 rounded-md cursor-pointer transition-colors', isActive('/fetch') ? 'bg-accent text-foreground font-medium' : 'hover:bg-accent/70 hover:text-foreground']}
          title="URL 拉取中心"
        >
          <CloudDownload size={15} class="shrink-0" />
          {#if !collapsed}<span class="truncate">URL 拉取</span>{/if}
        </button>
      </div>
    {/if}

    <!-- Mounts -->
    <div class="space-y-0.5">
      {#if !collapsed}<div class="px-2 pb-1 text-[10px] font-medium uppercase tracking-wider text-muted-foreground/80">存储</div>{/if}
      {#each appStore.mounts as m}
        <button
          type="button"
          onclick={() => go(`/files/${m.id}`)}
          class={['w-full flex items-center justify-between gap-1.5 px-2.5 py-1.5 rounded-md cursor-pointer transition-colors', isMountActive(m.id) ? 'bg-accent text-foreground font-medium' : 'hover:bg-accent/70 hover:text-foreground']}
          title={`${m.name} (${m.driver})`}
        >
          <span class="flex items-center gap-2 min-w-0">
            <HardDrive size={14} class="shrink-0" />
            {#if !collapsed}<span class="truncate">{m.name}</span>{/if}
          </span>
          {#if !collapsed}
            <span class="flex items-center gap-1 shrink-0">
              {#if m.source === 'env'}
                <Badge variant="outline">env</Badge>
              {/if}
              {#if m.read_only}
                <Badge variant="warning">RO</Badge>
              {/if}
            </span>
          {/if}
        </button>
      {/each}
      {#if appStore.user?.role === 'admin' && !collapsed}
        <button
          type="button"
          onclick={() => go('/settings?tab=mounts')}
          class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-md text-muted-foreground hover:bg-accent/70 hover:text-foreground cursor-pointer"
        >
          <Plus size={13} /> <span>添加挂载</span>
        </button>
      {/if}
    </div>
  </nav>

  <!-- Footer -->
  <div class="border-t border-sidebar-border p-2 space-y-1 text-xs shrink-0">
    {#if !collapsed}
      <a
        href="/c"
        class="flex items-center gap-2 px-2.5 py-1.5 rounded-md text-muted-foreground hover:bg-accent/70 hover:text-foreground"
      >
        <KeyRound size={14} /> <span>取件中心 (/c)</span>
      </a>
      <a
        href="/drop"
        class="flex items-center gap-2 px-2.5 py-1.5 rounded-md text-muted-foreground hover:bg-accent/70 hover:text-foreground"
      >
        <Wifi size={14} /> <span>免装网页快传 (/drop)</span>
      </a>
    {/if}
    <div class={['flex items-center', collapsed ? 'flex-col gap-1' : 'justify-between px-1']}>
      {#if appStore.user}
        <button
          type="button"
          onclick={() => go('/settings')}
          class={['flex items-center gap-2 px-2 py-1.5 rounded-md cursor-pointer', isActive('/settings') ? 'bg-accent text-foreground font-medium' : 'hover:bg-accent/70 hover:text-foreground']}
          title="设置与管理"
        >
          <Settings size={14} />
          {#if !collapsed}<span>设置</span>{/if}
        </button>
      {/if}

      <div class="flex items-center gap-0.5">
        <button
          type="button"
          onclick={() => theme.cycle()}
          title={`切换主题（当前：${theme.pref}）`}
          class="p-1.5 rounded-md hover:bg-accent text-muted-foreground hover:text-foreground cursor-pointer"
        >
          {#if theme.pref === 'light'}
            <Sun size={14} />
          {:else if theme.pref === 'dark'}
            <Moon size={14} />
          {:else}
            <Monitor size={14} />
          {/if}
        </button>
        {#if appStore.user}
          <button
            type="button"
            onclick={async () => { await appStore.logout(); router.push('/login'); }}
            title={`退出登录 (${appStore.user.username})`}
            class="p-1.5 rounded-md hover:bg-accent text-muted-foreground hover:text-destructive cursor-pointer"
          >
            <LogOut size={14} />
          </button>
        {/if}
      </div>
    </div>
  </div>
</aside>
