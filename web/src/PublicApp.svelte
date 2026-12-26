<script lang="ts">
  import type { Component } from 'svelte';
  import { api, apiPost } from '$lib/api';
  import { router } from '$lib/router.svelte';
  import { theme } from '$lib/theme.svelte';
  import { formatPickupCode, normalizePickupCode } from '$lib/pickup-code';
  import { formatBytes, formatDateTime } from '$lib/format';
  import type { Entry, GuestPolicy, Memo, Share, ShareItem } from '$lib/types';
  import Button from '$lib/ui/Button.svelte';
  import Input from '$lib/ui/Input.svelte';
  import Badge from '$lib/ui/Badge.svelte';

  // Determine public page mode from URL: /c, /send, /drop, /s/{token}, /d/{token}, /m/{uid}
  let seg0 = $derived(router.segments[0] || 'c');
  let mode = $derived(router.path === '/drop' || router.path.startsWith('/drop/') ? 'drop' : seg0);
  let token = $derived(router.segments[1] || '');
  let dropInitialRoom = $derived(router.query.get('room') || (mode === 'drop' ? router.segments[1] : '') || 'lan');

  // Shared state
  let guestPolicy = $state<GuestPolicy>({ upload_enabled: false, max_file_size: 104857600, max_expire_seconds: 86400, quota: 2147483648 });
  let guestPolicyLoaded = $state(false);
  let error = $state('');
  let loading = $state(false);
  let copiedKey = $state('');

  // Lazy preview modal, QR & WebDrop components (keeps p.html core <= 40 KB brotli!)
  let PreviewModalComp = $state<Component<any> | null>(null);
  let QRComp = $state<Component<any> | null>(null);
  let WebDropViewComp = $state<Component<any> | null>(null);
  let webDropErr = $state('');
  let canPreview = $state<(name: string, mime?: string) => boolean>(() => false);
  let previewState = $state<{ open: boolean; name: string; url: string; downloadUrl: string; mime?: string }>({
    open: false, name: '', url: '', downloadUrl: '',
  });

  // --- /c Pickup & /send Guest Send ---
  let pickupTab = $state<'pickup' | 'send'>('pickup');
  let codeInput = $state('');
  let activeCode = $state('');
  let pickedShare = $state<Share | null>(null);
  let pickedMdHtml = $state('');
  let pickedTextMode = $state<'markdown' | 'raw'>('markdown');
  let pickedMdEl = $state<HTMLDivElement | null>(null);

  // Guest send form
  let guestTitle = $state('');
  let guestText = $state('');
  let guestSender = $state('');
  let guestFiles = $state<File[]>([]);
  let guestSent = $state<Share | null>(null);

  // --- /s/{token} Share view ---
  let shareData = $state<Share | null>(null);
  let shareMdHtml = $state('');
  let shareTextMode = $state<'markdown' | 'raw'>('markdown');
  let shareMdEl = $state<HTMLDivElement | null>(null);
  let unlockPass = $state('');
  let dirEntries = $state<Entry[]>([]);
  let dirSubpath = $state('');

  // --- /d/{token} Dropzone ---
  let dropInfo = $state<{ id: string; title: string; minimal: boolean; locked: boolean; max_file_size?: number } | null>(null);
  let dropSender = $state('');
  let dropNote = $state('');
  let dropFiles = $state<File[]>([]);
  let dropDelivered = $state(false);
  let dropDragging = $state(false);

  // --- /m/{uid} Public Memo ---
  let pubMemo = $state<Memo | null>(null);
  let pubMemoHtml = $state('');
  let pubMemoMode = $state<'markdown' | 'raw'>('markdown');
  let pubMemoEl = $state<HTMLDivElement | null>(null);

  let mdSeq = 0;

  $effect(() => {
    api<{ guest: GuestPolicy }>('/api/auth/me')
      .then((me) => {
        if (me.guest) guestPolicy = me.guest;
      })
      .catch(() => {})
      .finally(() => {
        guestPolicyLoaded = true;
      });
  });

  $effect(() => {
    if (!guestPolicy.upload_enabled && pickupTab === 'send') {
      pickupTab = 'pickup';
    } else if (guestPolicyLoaded && guestPolicy.upload_enabled && seg0 === 'send') {
      pickupTab = 'send';
    }
  });

  $effect(() => {
    if (mode === 'drop') {
      if (!WebDropViewComp) {
        webDropErr = '';
        void import('./components/WebDropView.svelte')
          .then((mod) => {
            WebDropViewComp = mod.default;
          })
          .catch((e) => {
            webDropErr = e instanceof Error ? e.message : '加载网页快传失败';
          });
      }
    } else if (seg0 === 'c') {
      const qCode = router.query.get('code');
      if (qCode) {
        const clean = normalizePickupCode(qCode).slice(0, 12);
        if (clean.length >= 4) {
          codeInput = formatPickupCode(clean);
          activeCode = clean;
          void doPickup(clean);
        }
      }
    } else if (seg0 === 's' && token) {
      void loadShare(token);
    } else if (seg0 === 'd' && token) {
      void loadDropzone(token);
    } else if (seg0 === 'm' && token) {
      void loadPublicMemo(token);
    }
  });

  // Reactive Markdown hydration: runs after DOM mount and re-runs on Raw <-> Markdown or theme change
  $effect(() => {
    const dark = theme.resolved === 'dark';
    const targets: HTMLElement[] = [];
    if (pubMemoMode === 'markdown' && pubMemoHtml && pubMemoEl) targets.push(pubMemoEl);
    if (pickedTextMode === 'markdown' && pickedMdHtml && pickedMdEl) targets.push(pickedMdEl);
    if (shareTextMode === 'markdown' && shareMdHtml && shareMdEl) targets.push(shareMdEl);
    if (targets.length === 0) return;
    let cancelled = false;
    void import('$lib/markdown').then(({ hydrateMarkdownContainer }) => {
      if (cancelled) return;
      for (const el of targets) {
        void hydrateMarkdownContainer(el, dark);
      }
    });
    return () => {
      cancelled = true;
    };
  });

  async function ensureQR() {
    if (!QRComp) QRComp = (await import('./components/QRCodeBox.svelte')).default;
  }

  let previewHelperLoaded = false;
  async function ensurePreviewHelper() {
    if (previewHelperLoaded) return;
    const { classifyFile, isPreviewable } = await import('$lib/file-kind');
    canPreview = (name: string, mime = '') => isPreviewable(classifyFile(name, false, mime));
    previewHelperLoaded = true;
  }

  async function renderLazyMD(text: string, targetSetter: (h: string) => void) {
    const seq = ++mdSeq;
    if (!text) {
      targetSetter('');
      return;
    }
    const { renderMarkdown } = await import('$lib/markdown');
    const html = await renderMarkdown(text);
    if (seq === mdSeq) targetSetter(html);
  }

  async function openPreview(name: string, url: string, downloadUrl: string, mime = '') {
    if (!PreviewModalComp) {
      PreviewModalComp = (await import('$lib/preview/PreviewModal.svelte')).default;
    }
    previewState = { open: true, name, url, downloadUrl, mime };
  }

  async function readFetchError(res: Response, fallback: string): Promise<string> {
    const raw = await res.text().catch(() => '');
    if (raw) {
      try {
        const j = JSON.parse(raw);
        if (j?.error) return j.error;
      } catch {
        return raw.slice(0, 200);
      }
    }
    return fallback;
  }

  // Flexible Crockford pickup code input supporting both 6-char (ABC-DEF) and 8-char (ABCD-EFGH) codes
  function handleCodeInput(e: Event) {
    const el = e.currentTarget as HTMLInputElement;
    const raw = el.value;
    let clean = normalizePickupCode(raw).slice(0, 12);
    const prevClean = normalizePickupCode(codeInput);
    if (codeInput.includes('-') && !raw.includes('-') && clean === prevClean && clean.length > 0) {
      const dashIdx = codeInput.indexOf('-');
      clean = clean.slice(0, Math.max(0, dashIdx - 1)) + clean.slice(dashIdx);
    }
    const formatted = formatPickupCode(clean);
    codeInput = formatted;
    activeCode = clean;
    if (el.value !== formatted) el.value = formatted;
    if (error) error = '';
  }

  async function doPickup(codeStr: string) {
    const clean = normalizePickupCode(codeStr).slice(0, 12);
    if (clean.length < 4) {
      error = '请输入完整取件码';
      return;
    }
    activeCode = clean;
    codeInput = formatPickupCode(clean);
    loading = true;
    error = '';
    try {
      const [sh] = await Promise.all([
        apiPost<Share>('/api/public/pickup', { code: clean }),
        ensurePreviewHelper(),
      ]);
      pickedShare = sh;
      pickedTextMode = 'markdown';
      pickedMdHtml = '';
      dirEntries = [];
      dirSubpath = '';
      if (sh.text_content && !sh.locked) {
        void renderLazyMD(sh.text_content, (h) => (pickedMdHtml = h));
      }
      if (sh.is_dir && !sh.locked) {
        await loadShareDir(sh.id, '');
      }
    } catch (e) {
      pickedShare = null;
      error = e instanceof Error ? e.message : '取件码无效或已过期';
    } finally {
      loading = false;
    }
  }

  async function doGuestSend() {
    if (!guestPolicy.upload_enabled) {
      pickupTab = 'pickup';
      error = '访客匿名寄件当前未开启';
      return;
    }
    if (!guestText.trim() && guestFiles.length === 0) {
      error = '请输入文本或选择文件';
      return;
    }
    loading = true;
    error = '';
    try {
      let sh: Share;
      const sender = guestSender.trim();
      if (guestFiles.length > 0) {
        const fd = new FormData();
        if (guestTitle) fd.append('title', guestTitle);
        if (guestText) fd.append('text', guestText);
        if (sender) fd.append('sender', sender);
        for (const f of guestFiles) fd.append('file', f);
        const res = await fetch('/api/public/send', { method: 'POST', body: fd });
        if (!res.ok) throw new Error(await readFetchError(res, `HTTP ${res.status}`));
        sh = await res.json();
      } else {
        sh = await apiPost<Share>('/api/public/send', {
          title: guestTitle,
          text: guestText,
          sender,
        });
      }
      guestSent = sh;
      void ensureQR();
    } catch (e) {
      error = e instanceof Error ? e.message : '寄件失败';
    } finally {
      loading = false;
    }
  }

  async function loadShare(tok: string) {
    loading = true;
    error = '';
    shareMdHtml = '';
    dirEntries = [];
    dirSubpath = '';
    try {
      const [sh] = await Promise.all([
        api<Share>(`/api/public/s/${encodeURIComponent(tok)}`),
        ensurePreviewHelper(),
      ]);
      shareData = sh;
      shareTextMode = 'markdown';
      if (sh.text_content && !sh.locked) {
        void renderLazyMD(sh.text_content, (h) => (shareMdHtml = h));
      }
      if (sh.is_dir && !sh.locked) {
        await loadShareDir(tok, '');
      }
    } catch (e) {
      shareData = null;
      error = e instanceof Error ? e.message : '分享不存在或已失效';
    } finally {
      loading = false;
    }
  }

  async function loadShareDir(tok: string, sub: string) {
    try {
      const res = await api<{ entries: Entry[] }>(`/api/public/s/${encodeURIComponent(tok)}/list?path=${encodeURIComponent(sub)}`);
      dirEntries = res.entries || [];
      dirSubpath = sub;
      error = '';
    } catch (e) {
      error = e instanceof Error ? e.message : '目录加载失败';
    }
  }

  async function unlockShare(tok: string, isDropzone = false) {
    loading = true;
    error = '';
    try {
      await apiPost(`/api/public/s/${encodeURIComponent(tok)}/unlock`, { password: unlockPass });
      unlockPass = '';
      if (isDropzone) await loadDropzone(tok);
      else if (pickedShare) await doPickup(activeCode || pickedShare.code || normalizePickupCode(codeInput));
      else await loadShare(tok);
    } catch (e) {
      error = e instanceof Error ? e.message : '口令错误';
    } finally {
      loading = false;
    }
  }

  async function loadDropzone(tok: string) {
    loading = true;
    error = '';
    try {
      dropInfo = await api(`/api/public/d/${encodeURIComponent(tok)}`);
    } catch (e) {
      error = e instanceof Error ? e.message : '收集箱链接无效或已关闭';
    } finally {
      loading = false;
    }
  }

  async function submitDropzone() {
    if (dropFiles.length === 0) {
      error = '请先选择或拖入要提交的文件';
      return;
    }
    loading = true;
    error = '';
    try {
      const fd = new FormData();
      if (dropSender.trim()) fd.append('sender', dropSender.trim());
      if (dropNote.trim()) fd.append('note', dropNote.trim());
      for (const f of dropFiles) fd.append('file', f);
      const res = await fetch(`/api/public/d/${encodeURIComponent(token)}/submit`, { method: 'POST', body: fd });
      if (!res.ok) throw new Error(await readFetchError(res, `提交失败 (${res.status})`));
      dropDelivered = true;
      dropFiles = [];
    } catch (e) {
      error = e instanceof Error ? e.message : '投递失败';
    } finally {
      loading = false;
    }
  }

  async function loadPublicMemo(uid: string) {
    loading = true;
    error = '';
    pubMemoHtml = '';
    pubMemoMode = 'markdown';
    try {
      const m = await api<Memo>(`/api/public/memos/${encodeURIComponent(uid)}`);
      pubMemo = m;
      await renderLazyMD(m.content, (h) => (pubMemoHtml = h));
    } catch (e) {
      error = e instanceof Error ? e.message : '笔记不存在或未公开';
    } finally {
      loading = false;
    }
  }

  async function copyVal(key: string, v: string) {
    const { copyToClipboard } = await import('$lib/clipboard');
    const ok = await copyToClipboard(v);
    if (ok) {
      copiedKey = key;
      setTimeout(() => (copiedKey = ''), 1600);
    }
  }
</script>

{#snippet unlockBox(title: string, hint: string, btnLabel: string, tok: string, isDropzone = false)}
  <form
    class="max-w-xs mx-auto py-4 space-y-3 text-center"
    onsubmit={(e) => {
      e.preventDefault();
      void unlockShare(tok, isDropzone);
    }}
  >
    <h2 class="text-base font-semibold">{title}</h2>
    <p class="text-xs text-muted-foreground">{hint}</p>
    <Input type="password" bind:value={unlockPass} placeholder="输入口令" />
    {#if error}<div class="text-xs text-destructive">{error}</div>{/if}
    <Button type="submit" variant="primary" class="w-full" disabled={loading}>{btnLabel}</Button>
  </form>
{/snippet}

{#snippet dirBrowser(shareTok: string)}
  {@const crumbs = dirSubpath ? dirSubpath.split('/').filter(Boolean) : []}
  <div class="space-y-2 text-xs">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <nav class="flex flex-wrap items-center gap-1 text-muted-foreground min-w-0" aria-label="目录导航">
        <button
          type="button"
          onclick={() => void loadShareDir(shareTok, '')}
          class={['px-1.5 py-0.5 rounded hover:bg-accent cursor-pointer', !dirSubpath ? 'font-medium text-foreground' : '']}
        >根目录</button>
        {#each crumbs as seg, idx}
          {@const segPath = crumbs.slice(0, idx + 1).join('/')}
          <span>/</span>
          <button
            type="button"
            onclick={() => void loadShareDir(shareTok, segPath)}
            class={['px-1.5 py-0.5 rounded hover:bg-accent cursor-pointer truncate max-w-36', idx === crumbs.length - 1 ? 'font-medium text-foreground' : '']}
          >{seg}</button>
        {/each}
      </nav>
      {#if dirSubpath}
        <Button size="sm" variant="ghost" onclick={() => void loadShareDir(shareTok, dirSubpath.includes('/') ? dirSubpath.slice(0, dirSubpath.lastIndexOf('/')) : '')}>
          ← 上一级
        </Button>
      {/if}
    </div>

    {#if dirEntries.length === 0}
      <div class="rounded-lg border border-border py-8 text-center text-muted-foreground">此目录为空</div>
    {:else}
      <div class="divide-y divide-border rounded-lg border border-border">
        {#each dirEntries as entry}
          {@const rawU = `/api/public/s/${encodeURIComponent(shareTok)}/raw?path=${encodeURIComponent(entry.path)}`}
          <div class="flex items-center justify-between gap-2 px-3 py-2 hover:bg-accent/50">
            <button
              type="button"
              onclick={() => {
                if (entry.is_dir) void loadShareDir(shareTok, entry.path);
                else if (canPreview(entry.name, entry.mime)) openPreview(entry.name, `${rawU}&inline=1`, rawU, entry.mime);
                else window.open(rawU, '_blank');
              }}
              class="flex-1 text-left font-medium truncate cursor-pointer"
            >
              {entry.is_dir ? '📁 ' : '📄 '}{entry.name}
            </button>
            <span class="font-mono text-muted-foreground shrink-0">{entry.is_dir ? '目录' : formatBytes(entry.size)}</span>
            {#if !entry.is_dir}
              <div class="flex items-center gap-1.5 shrink-0">
                {#if canPreview(entry.name, entry.mime)}
                  <Button size="sm" variant="ghost" onclick={() => openPreview(entry.name, `${rawU}&inline=1`, rawU, entry.mime)}>预览</Button>
                {/if}
                <a href={rawU} download={entry.name} class="px-2 py-1 rounded border border-border hover:bg-accent">下载</a>
              </div>
            {/if}
          </div>
        {/each}
      </div>
    {/if}
  </div>
{/snippet}

{#snippet shareItems(shareTok: string, items: ShareItem[])}
  <div class="divide-y divide-border rounded-lg border border-border text-xs">
    {#each items as it}
      {@const fileU = `/api/public/s/${encodeURIComponent(shareTok)}/file/${it.id}`}
      <div class="flex items-center justify-between gap-2 px-3 py-2.5">
        <div class="min-w-0">
          <div class="font-medium truncate">{it.name}</div>
          <div class="font-mono text-muted-foreground">{formatBytes(it.size)}</div>
        </div>
        <div class="flex items-center gap-1.5 shrink-0">
          {#if canPreview(it.name, it.mime)}
            <Button size="sm" variant="outline" onclick={() => openPreview(it.name, `${fileU}?inline=1`, fileU, it.mime)}>预览</Button>
          {/if}
          <a href={fileU} download={it.name} class="inline-flex h-7 items-center rounded-md bg-primary px-2.5 font-medium text-primary-foreground">下载</a>
        </div>
      </div>
    {/each}
  </div>
{/snippet}

<div class="min-h-screen flex flex-col bg-background text-foreground">
  <!-- Minimal Header -->
  <header class="flex items-center justify-between px-5 h-13 border-b border-border bg-card/80 backdrop-blur-xs">
    <a href="/c" class="flex items-center gap-2 font-semibold text-sm tracking-tight">
      <img src="/favicon.svg" alt="Cubby" class="h-6 w-6 rounded-md" />
      <span>Cubby · 格子</span>
    </a>
    <div class="flex items-center gap-2 text-xs">
      {#if mode === 'drop'}
        <a href="/c" class="text-muted-foreground hover:text-foreground px-2 py-1 rounded hover:bg-accent">取件码</a>
      {:else}
        <a href="/drop" class="text-muted-foreground hover:text-foreground px-2 py-1 rounded hover:bg-accent">网页快传</a>
      {/if}
      <a href="/" class="text-muted-foreground hover:text-foreground px-2 py-1 rounded hover:bg-accent">工作区</a>
      <button
        type="button"
        onclick={() => theme.cycle()}
        class="h-7 px-2 rounded border border-border text-muted-foreground hover:text-foreground hover:bg-accent cursor-pointer"
      >
        {theme.resolved === 'dark' ? '暗色' : '亮色'}
      </button>
    </div>
  </header>

  <main class="flex-1 flex items-center justify-center p-4 sm:p-6">
    <!-- ========== /drop: ZERO-INSTALL BROWSER WEB DROP ========== -->
    {#if mode === 'drop'}
      <div class="w-full max-w-4xl self-start my-2 space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h1 class="text-base font-semibold tracking-tight">免装网页快传</h1>
            <p class="text-xs text-muted-foreground">局域网浏览器免登录直连，支持实时文本剪贴板与临时文件快传</p>
          </div>
        </div>
        {#if WebDropViewComp}
          <WebDropViewComp
            initialRoom={dropInitialRoom}
            onRoomChange={(r: string) => router.replace(r === 'lan' ? '/drop' : `/drop?room=${encodeURIComponent(r)}`)}
          />
        {:else if webDropErr}
          <div class="rounded-[var(--radius)] border border-red-500/20 bg-red-500/10 p-6 text-center text-sm text-destructive">
            {webDropErr}
          </div>
        {:else}
          <div class="rounded-[var(--radius)] border border-border bg-card p-10 text-center text-sm text-muted-foreground">
            正在加载网页快传…
          </div>
        {/if}
      </div>

    <!-- ========== /c or /send: PICKUP & GUEST SEND ========== -->
    {:else if seg0 === 'c' || seg0 === 'send'}
      <div class={['w-full rounded-[var(--radius)] border border-border bg-card p-6 shadow-sm space-y-5', pickedShare && !pickedShare.locked ? 'max-w-2xl' : 'max-w-md']}>
        {#if guestPolicy.upload_enabled}
          <div class="grid grid-cols-2 gap-1 rounded-[var(--radius)] bg-muted p-1 text-xs">
            <button
              type="button"
              onclick={() => { pickupTab = 'pickup'; error = ''; if (seg0 === 'send') router.replace('/c'); }}
              class={['py-1.5 rounded-md font-medium cursor-pointer', pickupTab === 'pickup' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground']}
            >取件</button>
            <button
              type="button"
              onclick={() => { pickupTab = 'send'; error = ''; }}
              class={['py-1.5 rounded-md font-medium cursor-pointer', pickupTab === 'send' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground']}
            >寄件</button>
          </div>
        {:else if seg0 === 'send' && guestPolicyLoaded}
          <div class="rounded-md border border-border bg-muted/40 px-3 py-2 text-xs text-muted-foreground flex items-center justify-between gap-2">
            <span>访客匿名寄件当前未开启，已切换至取件模式。</span>
            <Button size="sm" variant="ghost" onclick={() => router.replace('/c')}>前往取件</Button>
          </div>
        {/if}

        {#if pickupTab === 'pickup'}
          {#if !pickedShare}
            <div class="text-center space-y-1.5">
              <h1 class="text-lg font-semibold tracking-tight">输入取件码</h1>
              <p class="text-xs text-muted-foreground">支持 6 位 (ABC-DEF) 或 8 位 (ABCD-EFGH)，自动纠错 I/L/O</p>
            </div>

            <form
              class="space-y-4"
              onsubmit={(e) => {
                e.preventDefault();
                void doPickup(activeCode || codeInput);
              }}
            >
              <div class="flex items-center gap-1.5">
                <input
                  value={codeInput}
                  maxlength="14"
                  autocomplete="off"
                  spellcheck="false"
                  inputmode="text"
                  placeholder="ABC-DEF / ABCD-EFGH"
                  aria-label="取件码"
                  oninput={handleCodeInput}
                  class="h-12 flex-1 min-w-0 rounded-[var(--radius)] border border-input bg-background px-3 text-center font-mono text-xl font-bold tracking-[0.2em] uppercase placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-ring"
                />
                {#if codeInput}
                  <Button size="sm" variant="ghost" onclick={() => { codeInput = ''; activeCode = ''; error = ''; }} aria-label="清空取件码">✕</Button>
                {/if}
              </div>

              {#if error}
                <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-2 text-xs text-destructive text-center">{error}</div>
              {/if}

              <Button type="submit" variant="primary" class="w-full h-9.5" disabled={loading}>
                {loading ? '正在提取…' : '立即提取'}
              </Button>
            </form>
          {:else if pickedShare.locked}
            {@render unlockBox(pickedShare.title, '此快件受访问口令保护', '解锁', pickedShare.id)}
          {:else}
            <div class="space-y-4">
              <div class="flex flex-wrap items-center justify-between gap-2 border-b border-border pb-3">
                <div>
                  <h2 class="text-base font-semibold">{pickedShare.title}</h2>
                  <div class="text-xs text-muted-foreground mt-0.5">
                    {pickedShare.max_downloads ? `已提取 ${pickedShare.downloads}/${pickedShare.max_downloads} 次` : ''}
                    {pickedShare.expires_at ? ` · 有效期至 ${formatDateTime(pickedShare.expires_at)}` : ''}
                  </div>
                </div>
                <div class="flex items-center gap-1.5">
                  {#if pickedShare.is_dir || (pickedShare.items && pickedShare.items.length > 0)}
                    <a
                      href={`/api/public/s/${encodeURIComponent(pickedShare.id)}/zip${pickedShare.is_dir && dirSubpath ? '?path=' + encodeURIComponent(dirSubpath) : ''}`}
                      class="inline-flex h-7 items-center rounded-[var(--radius)] bg-primary px-2.5 text-xs font-medium text-primary-foreground"
                    >
                      打包下载 ZIP
                    </a>
                  {/if}
                  <Button
                    size="sm"
                    variant="ghost"
                    onclick={() => {
                      pickedShare = null;
                      pickedMdHtml = '';
                      dirEntries = [];
                      dirSubpath = '';
                      codeInput = '';
                      activeCode = '';
                      error = '';
                    }}
                  >换一个码</Button>
                </div>
              </div>

              {#if error}
                <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-2 text-xs text-destructive">{error}</div>
              {/if}

              {#if pickedShare.text_content}
                <div class="rounded-lg border border-border bg-surface/50 overflow-hidden">
                  <div class="flex items-center justify-between gap-2 border-b border-border px-3 py-1.5 text-xs bg-card/60">
                    <div class="inline-flex items-center gap-1">
                      <button
                        type="button"
                        onclick={() => (pickedTextMode = 'markdown')}
                        class={['px-2 py-0.5 rounded font-medium cursor-pointer', pickedTextMode === 'markdown' ? 'bg-primary text-primary-foreground' : 'text-muted-foreground hover:text-foreground']}
                      >Markdown 渲染</button>
                      <button
                        type="button"
                        onclick={() => (pickedTextMode = 'raw')}
                        class={['px-2 py-0.5 rounded font-medium cursor-pointer', pickedTextMode === 'raw' ? 'bg-primary text-primary-foreground' : 'text-muted-foreground hover:text-foreground']}
                      >纯文本原文</button>
                    </div>
                    <Button size="sm" variant="outline" onclick={() => copyVal('picked', pickedShare!.text_content || '')}>
                      {copiedKey === 'picked' ? '已复制 ✓' : '复制原文'}
                    </Button>
                  </div>
                  <div class="p-4 max-h-[55vh] overflow-auto">
                    {#if pickedTextMode === 'markdown'}
                      {#if pickedMdHtml}
                        <div bind:this={pickedMdEl} class="cubby-md">{@html pickedMdHtml}</div>
                      {:else}
                        <pre class="whitespace-pre-wrap break-words text-xs font-mono">{pickedShare.text_content}</pre>
                      {/if}
                    {:else}
                      <pre class="text-xs font-mono whitespace-pre-wrap break-words">{pickedShare.text_content}</pre>
                    {/if}
                  </div>
                </div>
              {/if}

              {#if pickedShare.is_dir}
                {@render dirBrowser(pickedShare.id)}
              {:else if pickedShare.items && pickedShare.items.length > 0}
                {@render shareItems(pickedShare.id, pickedShare.items)}
              {/if}
            </div>
          {/if}
        {:else}
          <!-- Guest Send Tab -->
          {#if guestSent}
            {@const pUrl = `${window.location.origin}/c?code=${guestSent.code}`}
            <div class="space-y-4 text-center">
              <div class="text-xs text-muted-foreground">快件已存入，请将取件码发给对方</div>
              <div class="text-3xl font-mono font-bold tracking-[0.2em]">{guestSent.code_formatted || formatPickupCode(guestSent.code || '')}</div>
              {#if QRComp}
                {@const QR = QRComp}
                <div class="flex justify-center"><QR value={pUrl} size={168} /></div>
              {/if}
              <Button variant="primary" class="w-full" onclick={() => copyVal('guest', pUrl)}>
                {copiedKey === 'guest' ? '已复制链接 ✓' : '复制取件链接'}
              </Button>
              <Button variant="ghost" class="w-full" onclick={() => { guestSent = null; guestTitle = ''; guestText = ''; guestSender = ''; guestFiles = []; }}>继续寄件</Button>
            </div>
          {:else}
            <div class="space-y-3 text-xs">
              <div class="text-muted-foreground">单文件上限 {formatBytes(guestPolicy.max_file_size)}</div>
              <Input bind:value={guestSender} placeholder="你的称呼（可选）" />
              <textarea
                bind:value={guestText}
                rows="3"
                placeholder="输入要传递的文本或留言（支持 Markdown）…"
                class="w-full rounded-[var(--radius)] border border-input bg-background p-2.5 text-sm outline-none focus:ring-2 focus:ring-ring"
              ></textarea>
              <input
                type="file"
                multiple
                onchange={(e) => (guestFiles = Array.from((e.currentTarget as HTMLInputElement).files || []))}
                class="block w-full text-xs file:mr-2 file:rounded-md file:border file:border-border file:bg-secondary file:px-2.5 file:py-1"
              />
              {#if error}<div class="text-destructive">{error}</div>{/if}
              <Button variant="primary" class="w-full h-9" disabled={loading} onclick={doGuestSend}>
                {loading ? '上传中…' : '生成取件码'}
              </Button>
            </div>
          {/if}
        {/if}
      </div>

    <!-- ========== /s/{token}: FORMAL SHARE LINK ========== -->
    {:else if seg0 === 's'}
      <div class="w-full max-w-2xl rounded-[var(--radius)] border border-border bg-card p-6 shadow-sm space-y-4">
        {#if loading}
          <div class="py-12 text-center text-sm text-muted-foreground">载入分享中…</div>
        {:else if !shareData}
          <div class="py-12 text-center text-sm text-destructive">{error || '分享不存在或已过期'}</div>
        {:else if shareData.locked}
          {@render unlockBox(shareData.title, '需要输入口令才能查看此分享', '解锁查看', token)}
        {:else}
          <div class="flex flex-wrap items-center justify-between gap-2 border-b border-border pb-3">
            <div>
              <h1 class="text-base font-semibold">{shareData.title}</h1>
              <div class="text-xs text-muted-foreground mt-0.5">
                {shareData.expires_at ? `有效期至 ${formatDateTime(shareData.expires_at)}` : '永久有效'}
                {#if shareData.max_downloads} · 剩余 {Math.max(0, shareData.max_downloads - shareData.downloads)} 次{/if}
              </div>
            </div>
            {#if shareData.is_dir || (shareData.items && shareData.items.length > 0)}
              <a
                href={`/api/public/s/${encodeURIComponent(token)}/zip${dirSubpath ? '?path=' + encodeURIComponent(dirSubpath) : ''}`}
                class="inline-flex h-8 items-center rounded-[var(--radius)] bg-primary px-3 text-xs font-medium text-primary-foreground"
              >
                打包下载 ZIP
              </a>
            {/if}
          </div>

          {#if error}
            <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-2 text-xs text-destructive">{error}</div>
          {/if}

          {#if shareData.text_content}
            <div class="rounded-lg border border-border bg-surface/50 overflow-hidden">
              <div class="flex items-center justify-between gap-2 border-b border-border px-3 py-1.5 text-xs bg-card/60">
                <div class="inline-flex items-center gap-1">
                  <button type="button" onclick={() => (shareTextMode = 'markdown')} class={['px-2 py-0.5 rounded font-medium cursor-pointer', shareTextMode === 'markdown' ? 'bg-primary text-primary-foreground' : 'text-muted-foreground']}>Markdown 渲染</button>
                  <button type="button" onclick={() => (shareTextMode = 'raw')} class={['px-2 py-0.5 rounded font-medium cursor-pointer', shareTextMode === 'raw' ? 'bg-primary text-primary-foreground' : 'text-muted-foreground']}>纯文本原文</button>
                </div>
                <Button size="sm" variant="outline" onclick={() => copyVal('sharetxt', shareData!.text_content || '')}>
                  {copiedKey === 'sharetxt' ? '已复制 ✓' : '复制原文'}
                </Button>
              </div>
              <div class="p-4 max-h-[55vh] overflow-auto">
                {#if shareTextMode === 'markdown'}
                  {#if shareMdHtml}
                    <div bind:this={shareMdEl} class="cubby-md">{@html shareMdHtml}</div>
                  {:else}
                    <pre class="whitespace-pre-wrap break-words text-xs font-mono">{shareData.text_content}</pre>
                  {/if}
                {:else}
                  <pre class="text-xs font-mono whitespace-pre-wrap break-words">{shareData.text_content}</pre>
                {/if}
              </div>
            </div>
          {/if}

          {#if shareData.is_dir}
            {@render dirBrowser(token)}
          {:else if shareData.items && shareData.items.length > 0}
            {@render shareItems(token, shareData.items)}
          {/if}
        {/if}
      </div>

    <!-- ========== /d/{token}: MINIMAL REVERSE-SHARE DROPZONE ========== -->
    {:else if seg0 === 'd'}
      <div class="w-full max-w-md rounded-[var(--radius)] border border-border bg-card p-6 shadow-sm space-y-4">
        {#if loading && !dropInfo}
          <div class="py-10 text-center text-sm text-muted-foreground">载入中…</div>
        {:else if !dropInfo}
          <div class="py-10 text-center text-sm text-destructive">{error || '收集箱不存在或已失效'}</div>
        {:else if dropInfo.locked}
          {@render unlockBox(dropInfo.title, '请输入投递口令', '验证口令', token, true)}
        {:else if dropDelivered}
          <div class="py-8 text-center space-y-3">
            <div class="mx-auto h-11 w-11 rounded-full bg-emerald-500/15 text-success flex items-center justify-center text-xl">✓</div>
            <h2 class="text-base font-semibold">文件已送达</h2>
            <p class="text-xs text-muted-foreground">感谢投递，接收方已在收件箱收到你的文件。</p>
            <Button variant="outline" size="sm" onclick={() => (dropDelivered = false)}>继续投递其他文件</Button>
          </div>
        {:else}
          <div class="space-y-1 text-center">
            <h1 class="text-base font-semibold">{dropInfo.title}</h1>
            {#if dropInfo.max_file_size}
              <p class="text-xs text-muted-foreground">单文件限制 ≤ {formatBytes(dropInfo.max_file_size)}</p>
            {/if}
          </div>

          <label
            ondragover={(e) => { e.preventDefault(); dropDragging = true; }}
            ondragleave={() => (dropDragging = false)}
            ondrop={(e) => {
              e.preventDefault();
              dropDragging = false;
              if (e.dataTransfer?.files?.length) dropFiles = [...dropFiles, ...Array.from(e.dataTransfer.files)];
            }}
            class={[
              'flex flex-col items-center justify-center rounded-xl border-2 border-dashed p-8 text-center cursor-pointer transition-colors',
              dropDragging ? 'border-info bg-blue-500/5' : 'border-border hover:border-ring',
            ]}
          >
            <span class="text-sm font-medium">拖拽文件到此处，或点击选择</span>
            <span class="text-xs text-muted-foreground mt-1">支持多文件同时投递</span>
            <input
              type="file"
              multiple
              class="hidden"
              onchange={(e) => {
                const input = e.currentTarget as HTMLInputElement;
                if (input.files?.length) dropFiles = [...dropFiles, ...Array.from(input.files)];
                input.value = '';
              }}
            />
          </label>

          {#if dropFiles.length > 0}
            <div class="rounded-lg border border-border divide-y divide-border/60 text-xs max-h-36 overflow-auto">
              {#each dropFiles as f, idx}
                <div class="flex items-center justify-between px-3 py-1.5">
                  <span class="truncate">{f.name} ({formatBytes(f.size)})</span>
                  <button type="button" onclick={() => (dropFiles = dropFiles.filter((_, i) => i !== idx))} class="text-muted-foreground hover:text-destructive cursor-pointer">✕</button>
                </div>
              {/each}
            </div>
          {/if}

          <div class="space-y-2.5 text-xs">
            <Input bind:value={dropSender} placeholder="你的姓名或称呼（可选）" />
            <Input bind:value={dropNote} placeholder="备注说明（可选）" />
          </div>

          {#if error}<div class="text-xs text-destructive text-center">{error}</div>{/if}

          <Button variant="primary" class="w-full h-9.5" disabled={loading || dropFiles.length === 0} onclick={submitDropzone}>
            {loading ? '正在投递…' : `确认投递 (${dropFiles.length} 个文件)`}
          </Button>
        {/if}
      </div>

    <!-- ========== /m/{uid}: DIRECT PUBLIC MEMO PAGE ========== -->
    {:else if seg0 === 'm'}
      <article class="w-full max-w-3xl rounded-[var(--radius)] border border-border bg-card p-6 shadow-sm space-y-4 self-start my-4">
        {#if loading}
          <div class="py-12 text-center text-sm text-muted-foreground">加载笔记中…</div>
        {:else if !pubMemo}
          <div class="py-12 text-center text-sm text-destructive">{error || '笔记未找到或未公开'}</div>
        {:else}
          <div class="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground border-b border-border pb-3">
            <div class="flex items-center gap-2">
              <span class="font-medium text-foreground">{pubMemo.creator_name || 'Cubby'}</span>
              <span>· {formatDateTime(pubMemo.created_at)}</span>
              <Badge variant="outline">公开笔记</Badge>
            </div>
            <div class="flex items-center gap-1.5">
              <button
                type="button"
                onclick={() => (pubMemoMode = pubMemoMode === 'markdown' ? 'raw' : 'markdown')}
                class="h-7 px-2 rounded border border-border hover:bg-accent text-foreground cursor-pointer"
              >{pubMemoMode === 'markdown' ? '查看原文' : '渲染视图'}</button>
              <Button size="sm" variant="outline" onclick={() => copyVal('pubmd', pubMemo!.content)}>
                {copiedKey === 'pubmd' ? '已复制 ✓' : '复制 Markdown'}
              </Button>
              <a
                href={`/m/${pubMemo.uid}.md`}
                target="_blank"
                class="inline-flex h-7 items-center rounded border border-border px-2 hover:bg-accent text-foreground font-mono"
                title="AI Agent 可直接读取此纯文本 .md 地址"
              >.md 原文</a>
            </div>
          </div>

          {#if pubMemoMode === 'markdown'}
            {#if pubMemoHtml}
              <div bind:this={pubMemoEl} class="cubby-md">
                {@html pubMemoHtml}
              </div>
            {:else}
              <pre class="whitespace-pre-wrap break-words text-xs font-mono">{pubMemo.content}</pre>
            {/if}
          {:else}
            <pre class="text-xs font-mono whitespace-pre-wrap break-words bg-surface/60 rounded-lg border border-border p-4 overflow-auto">{pubMemo.content}</pre>
          {/if}

          {#if pubMemo.tags && pubMemo.tags.length > 0}
            <div class="flex flex-wrap gap-1.5 pt-2">
              {#each pubMemo.tags as t}
                <Badge variant="default">#{t}</Badge>
              {/each}
            </div>
          {/if}

          {#if pubMemo.attachments.length > 0}
            <div class="flex flex-wrap gap-2 pt-3 border-t border-border">
              {#each pubMemo.attachments as att}
                <a
                  href={`/api/public/memos/${pubMemo.uid}/att/${att.id}`}
                  class="inline-flex items-center gap-1.5 rounded-md border border-border bg-muted/40 px-2.5 py-1 text-xs hover:bg-accent"
                >
                  📎 {att.name} ({formatBytes(att.size)})
                </a>
              {/each}
            </div>
          {/if}
        {/if}
      </article>
    {/if}
  </main>
</div>

{#if PreviewModalComp && previewState.open}
  {@const ModalView = PreviewModalComp}
  <ModalView
    bind:open={previewState.open}
    name={previewState.name}
    url={previewState.url}
    downloadUrl={previewState.downloadUrl}
    mime={previewState.mime}
    readOnly={true}
  />
{/if}
