<script lang="ts">
  import type { Component } from 'svelte';
  import { appStore } from '$lib/auth.svelte';
  import { router } from '$lib/router.svelte';
  import type { MemoAttachment } from '$lib/types';
  import Sidebar from './components/Sidebar.svelte';
  import UploadBar from './components/UploadBar.svelte';
  import Sheet from '$lib/ui/Sheet.svelte';
  import Button from '$lib/ui/Button.svelte';
  import { Menu } from '@lucide/svelte';

  let sidebarCollapsed = $state(false);
  let mobileMenuOpen = $state(false);
  let commandOpen = $state(false);

  // Lazy-loaded heavy modals
  let CommandPaletteComp = $state<Component<any> | null>(null);
  let ShareModalComp = $state<Component<any> | null>(null);
  let shareModalOpen = $state(false);
  let shareModalProps = $state<{
    initialKind: 'code' | 'link' | 'dropzone';
    initialMountId: string;
    initialPath: string;
    initialPaths: string[];
  }>({ initialKind: 'code', initialMountId: '', initialPath: '', initialPaths: [] });
  let sharesRefreshSignal = $state(0);

  // Cross-module fusion state: drag file to Memos or upload trigger
  let prefillMemoAtt = $state<MemoAttachment | null>(null);
  let uploadTrigger = $state(0);

  // Lazy page loader cache
  type PageKey = 'login' | 'explorer' | 'stars' | 'recents' | 'trash' | 'memos' | 'inbox' | 'shares' | 'lan' | 'fetch' | 'settings';
  const pageLoaders: Record<PageKey, () => Promise<{ default: Component<any> }>> = {
    login: () => import('./pages/LoginPage.svelte'),
    explorer: () => import('./pages/ExplorerPage.svelte'),
    stars: () => import('./pages/SpecialFilesPage.svelte'),
    recents: () => import('./pages/SpecialFilesPage.svelte'),
    trash: () => import('./pages/TrashPage.svelte'),
    memos: () => import('./pages/MemosPage.svelte'),
    inbox: () => import('./pages/InboxPage.svelte'),
    shares: () => import('./pages/SharesPage.svelte'),
    lan: () => import('./pages/LanPage.svelte'),
    fetch: () => import('./pages/FetchCenterPage.svelte'),
    settings: () => import('./pages/SettingsPage.svelte'),
  };
  let loadedPages = $state<Partial<Record<PageKey, Component<any>>>>({});

  $effect(() => {
    void appStore.bootstrap();
  });

  // Determine active route
  let routeInfo = $derived.by(() => {
    if (!appStore.loaded) return { page: null as PageKey | null, mountId: '', dirPath: '' };
    if (appStore.needsSetup || router.path === '/login') {
      return { page: 'login' as PageKey, mountId: '', dirPath: '' };
    }
    if (!appStore.user && appStore.mounts.length === 0) {
      return { page: 'login' as PageKey, mountId: '', dirPath: '' };
    }
    const segs = router.segments;
    if (segs[0] === 'stars') return { page: 'stars' as PageKey, mountId: '', dirPath: '' };
    if (segs[0] === 'recents') return { page: 'recents' as PageKey, mountId: '', dirPath: '' };
    if (segs[0] === 'trash') return { page: (appStore.user ? 'trash' : 'login') as PageKey, mountId: '', dirPath: '' };
    if (segs[0] === 'memos') return { page: 'memos' as PageKey, mountId: '', dirPath: '' };
    if (segs[0] === 'inbox') return { page: 'inbox' as PageKey, mountId: '', dirPath: '' };
    if (segs[0] === 'shares') return { page: 'shares' as PageKey, mountId: '', dirPath: '' };
    if (segs[0] === 'lan') return { page: 'lan' as PageKey, mountId: '', dirPath: '' };
    if (segs[0] === 'fetch') return { page: (appStore.user ? 'fetch' : 'login') as PageKey, mountId: '', dirPath: '' };
    if (segs[0] === 'settings') return { page: 'settings' as PageKey, mountId: '', dirPath: '' };

    const mountId = segs[0] === 'files' && segs[1] ? segs[1] : appStore.mounts[0]?.id || '';
    const dirPath = segs[0] === 'files' && segs.length > 2 ? segs.slice(2).join('/') : '';
    return { page: 'explorer' as PageKey, mountId, dirPath };
  });

  $effect(() => {
    const key = routeInfo.page;
    if (key && !loadedPages[key]) {
      pageLoaders[key]().then((mod) => {
        loadedPages = { ...loadedPages, [key]: mod.default };
      });
    }
  });

  async function openCommandPalette() {
    if (!CommandPaletteComp) {
      CommandPaletteComp = (await import('./components/CommandPalette.svelte')).default;
    }
    commandOpen = true;
  }

  async function openShareModal(opts: Partial<typeof shareModalProps>) {
    if (!ShareModalComp) {
      ShareModalComp = (await import('./components/ShareCreateModal.svelte')).default;
    }
    shareModalProps = {
      initialKind: opts.initialKind || 'code',
      initialMountId: opts.initialMountId || '',
      initialPath: opts.initialPath || '',
      initialPaths: opts.initialPaths || [],
    };
    shareModalOpen = true;
  }

  function handleNewAction(action: 'upload' | 'memo' | 'code' | 'dropzone') {
    mobileMenuOpen = false;
    if (action === 'upload') {
      if (routeInfo.page !== 'explorer') {
        router.push(appStore.mounts[0] ? `/files/${encodeURIComponent(appStore.mounts[0].id)}` : '/');
      }
      uploadTrigger++;
    } else if (action === 'memo') {
      router.push('/memos');
    } else if (action === 'code') {
      void openShareModal({ initialKind: 'code' });
    } else if (action === 'dropzone') {
      void openShareModal({ initialKind: 'dropzone' });
    }
  }

  function handleKey(e: KeyboardEvent) {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k' && appStore.user) {
      e.preventDefault();
      if (commandOpen) commandOpen = false;
      else void openCommandPalette();
    }
  }
</script>

<svelte:window onkeydown={handleKey} />

{#if !appStore.loaded}
  <div class="min-h-screen flex items-center justify-center bg-background text-sm text-muted-foreground">
    正在载入 Cubby…
  </div>
{:else if routeInfo.page === 'login'}
  {#if loadedPages.login}
    {@const Login = loadedPages.login}
    <Login />
  {/if}
{:else}
  <div class="h-screen w-screen overflow-hidden flex bg-background text-foreground">
    <!-- Desktop Sidebar -->
    <div class="hidden md:flex h-full shrink-0">
      <Sidebar
        collapsed={sidebarCollapsed}
        onToggleCollapse={() => (sidebarCollapsed = !sidebarCollapsed)}
        onOpenCommand={openCommandPalette}
        onNewAction={handleNewAction}
        onDropToMemo={(mountId, path, name) => {
          prefillMemoAtt = { mount_id: mountId, path, name, size: 0, mime: '' };
          router.push('/memos');
        }}
        onDropToShare={(mountId, path) => {
          void openShareModal({ initialKind: 'code', initialMountId: mountId, initialPath: path });
        }}
      />
    </div>

    <!-- Mobile Sidebar Sheet -->
    <Sheet bind:open={mobileMenuOpen}>
      <Sidebar
        onOpenCommand={() => { mobileMenuOpen = false; void openCommandPalette(); }}
        onNewAction={handleNewAction}
        onNavigate={() => (mobileMenuOpen = false)}
      />
    </Sheet>

    <!-- Main Workspace Column -->
    <div class="flex-1 flex flex-col min-w-0 h-full overflow-hidden">
      <!-- Mobile Top Bar -->
      <div class="flex md:hidden items-center justify-between border-b border-border px-3 h-12 bg-card shrink-0">
        <Button size="icon" variant="ghost" onclick={() => (mobileMenuOpen = true)} aria-label="打开导航">
          <Menu size={18} />
        </Button>
        <span class="text-sm font-semibold">Cubby · 格子</span>
        <div class="w-8"></div>
      </div>

      <!-- Active Page -->
      {#if routeInfo.page === 'explorer' && loadedPages.explorer}
        {@const Explorer = loadedPages.explorer}
        <Explorer
          mountId={routeInfo.mountId}
          dirPath={routeInfo.dirPath}
          triggerUpload={uploadTrigger}
          onConsumedUploadTrigger={() => (uploadTrigger = 0)}
          onSharePaths={(m: string, paths: string[], kind?: 'code' | 'link') =>
            openShareModal({ initialKind: kind || 'code', initialMountId: m, initialPaths: paths })}
        />
      {:else if routeInfo.page === 'stars' && loadedPages.stars}
        {@const Special = loadedPages.stars}
        <Special mode="stars" />
      {:else if routeInfo.page === 'recents' && loadedPages.recents}
        {@const Special = loadedPages.recents}
        <Special mode="recents" />
      {:else if routeInfo.page === 'trash' && loadedPages.trash}
        {@const TrashComp = loadedPages.trash}
        <TrashComp />
      {:else if routeInfo.page === 'memos' && loadedPages.memos}
        {@const Memos = loadedPages.memos}
        <Memos
          prefillAttachment={prefillMemoAtt}
          onConsumedPrefill={() => (prefillMemoAtt = null)}
        />
      {:else if routeInfo.page === 'inbox' && loadedPages.inbox}
        {@const InboxComp = loadedPages.inbox}
        <InboxComp />
      {:else if routeInfo.page === 'shares' && loadedPages.shares}
        {@const Shares = loadedPages.shares}
        <Shares
          refreshSignal={sharesRefreshSignal}
          onCreateNew={(k: 'code' | 'link' | 'dropzone') => openShareModal({ initialKind: k })}
        />
      {:else if routeInfo.page === 'lan' && loadedPages.lan}
        {@const Lan = loadedPages.lan}
        <Lan />
      {:else if routeInfo.page === 'fetch' && loadedPages.fetch}
        {@const FetchCenter = loadedPages.fetch}
        <FetchCenter />
      {:else if routeInfo.page === 'settings' && loadedPages.settings}
        {@const Settings = loadedPages.settings}
        <Settings />
      {:else}
        <div class="flex-1 flex items-center justify-center text-sm text-muted-foreground">载入中…</div>
      {/if}

      <UploadBar />
    </div>
  </div>

  {#if CommandPaletteComp}
    {@const Palette = CommandPaletteComp}
    <Palette
      bind:open={commandOpen}
      onAction={(a: 'code' | 'dropzone' | 'memo') => handleNewAction(a)}
    />
  {/if}

  {#if ShareModalComp}
    {@const ShareModal = ShareModalComp}
    <ShareModal
      bind:open={shareModalOpen}
      {...shareModalProps}
      onCreated={() => sharesRefreshSignal++}
    />
  {/if}
{/if}
