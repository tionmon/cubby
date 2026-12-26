<script lang="ts">
  import { copyToClipboard } from '$lib/clipboard';
  import { formatBytes, formatRelativeTime } from '$lib/format';
  import Button from '$lib/ui/Button.svelte';
  import Input from '$lib/ui/Input.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import QRCodeBox from './QRCodeBox.svelte';
  import {
    Wifi,
    WifiOff,
    Smartphone,
    Laptop,
    QrCode,
    Copy,
    Check,
    Send,
    Upload,
    Download,
    Users,
    Shuffle,
    MessageSquareText,
    FileText,
  } from '@lucide/svelte';

  interface DropPeer {
    id: string;
    alias: string;
    device_type: string;
    room: string;
    ip: string;
    joined_at?: number;
  }

  interface DropTextMessage {
    id: string;
    from_id: string;
    from_alias: string;
    text: string;
    ts: number;
  }

  interface DropFileOffer {
    id: string;
    from_id: string;
    from_alias: string;
    name: string;
    size: number;
    mime: string;
    token: string;
    expires_at: number;
  }

  interface Props {
    initialRoom?: string;
    onRoomChange?: (room: string) => void;
  }

  let { initialRoom = 'lan', onRoomChange }: Props = $props();

  const ALIAS_STORAGE_KEY = 'cubby-drop-alias';
  const ROOM_RE = /^[a-z0-9]{4,16}$/;
  const MAX_HISTORY = 50;

  function normalizeRoom(raw: string | undefined | null): string {
    const cleaned = (raw || '').trim().toLowerCase();
    if (!cleaned || cleaned === 'lan') return 'lan';
    return ROOM_RE.test(cleaned) ? cleaned : 'lan';
  }

  function loadStoredAlias(): string {
    if (typeof window === 'undefined') return '';
    try {
      return (window.localStorage.getItem(ALIAS_STORAGE_KEY) || '').trim();
    } catch {
      return '';
    }
  }

  function saveStoredAlias(v: string) {
    if (typeof window === 'undefined') return;
    try {
      if (v) window.localStorage.setItem(ALIAS_STORAGE_KEY, v);
      else window.localStorage.removeItem(ALIAS_STORAGE_KEY);
    } catch {}
  }

  const deviceType: 'mobile' | 'desktop' =
    typeof navigator !== 'undefined' && /Android|iPhone|iPad|iPod|Mobile/i.test(navigator.userAgent)
      ? 'mobile'
      : 'desktop';

  // Connection & room state
  let room = $state('lan');
  let roomInput = $state('');
  let roomErr = $state('');
  let lastInitialProp = '';

  let activeAlias = $state(loadStoredAlias());
  let aliasDraft = $state(loadStoredAlias());

  let status = $state<'connecting' | 'connected'>('connecting');
  let connErr = $state('');
  let selfPeer = $state<DropPeer | null>(null);
  let secret = $state('');
  let peers = $state<DropPeer[]>([]);
  let targetId = $state<string>('*');
  let showQR = $state(false);

  // Send state
  let textInput = $state('');
  let sendingText = $state(false);
  let sendingFiles = $state(false);
  let uploadingHint = $state('');
  let dragging = $state(false);
  let sendErr = $state('');
  let sendOk = $state('');

  // Received history (max 50 each)
  let receivedTexts = $state<DropTextMessage[]>([]);
  let receivedFiles = $state<DropFileOffer[]>([]);

  let copiedKey = $state('');
  let nowSec = $state(Math.floor(Date.now() / 1000));

  // Sync external initialRoom prop changes (e.g. URL query navigation)
  $effect(() => {
    const next = normalizeRoom(initialRoom);
    if (next !== lastInitialProp) {
      lastInitialProp = next;
      room = next;
      roomInput = next === 'lan' ? '' : next;
      roomErr = '';
    }
  });

  // Periodic clock for relative timestamps & expiry countdowns
  $effect(() => {
    const timer = setInterval(() => {
      nowSec = Math.floor(Date.now() / 1000);
    }, 15000);
    return () => clearInterval(timer);
  });

  // SSE room subscription (cleanly closes on unmount / room or alias change)
  $effect(() => {
    const curRoom = room;
    const curAlias = activeAlias;

    status = 'connecting';
    connErr = '';
    selfPeer = null;
    secret = '';
    peers = [];
    targetId = '*';

    const params = new URLSearchParams({
      room: curRoom,
      device: deviceType,
    });
    if (curAlias) params.set('alias', curAlias);

    const es = new EventSource(`/api/drop/events?${params.toString()}`);

    es.addEventListener('init', (e) => {
      try {
        const d = JSON.parse((e as MessageEvent).data) as {
          self: DropPeer;
          secret: string;
          peers: DropPeer[];
        };
        selfPeer = d.self;
        secret = d.secret;
        const others = (d.peers || []).filter((p) => p.id !== d.self.id);
        peers = others;
        if (targetId !== '*' && !others.some((p) => p.id === targetId)) {
          targetId = '*';
        }
        if (!aliasDraft.trim() && d.self?.alias) {
          aliasDraft = d.self.alias;
        }
        status = 'connected';
        connErr = '';
      } catch {
        connErr = '解析房间初始化数据失败';
      }
    });

    es.addEventListener('peers', (e) => {
      try {
        const list = (JSON.parse((e as MessageEvent).data) as DropPeer[]) || [];
        const myId = selfPeer?.id;
        const others = myId ? list.filter((p) => p.id !== myId) : list;
        peers = others;
        if (targetId !== '*' && !others.some((p) => p.id === targetId)) {
          targetId = '*';
        }
      } catch {}
    });

    es.addEventListener('text', (e) => {
      try {
        const msg = JSON.parse((e as MessageEvent).data) as DropTextMessage;
        receivedTexts = [msg, ...receivedTexts.filter((x) => x.id !== msg.id)].slice(0, MAX_HISTORY);
      } catch {}
    });

    es.addEventListener('file', (e) => {
      try {
        const file = JSON.parse((e as MessageEvent).data) as DropFileOffer;
        receivedFiles = [file, ...receivedFiles.filter((x) => x.id !== file.id)].slice(0, MAX_HISTORY);
      } catch {}
    });

    es.onerror = () => {
      status = 'connecting';
    };

    return () => {
      es.close();
    };
  });

  let roomUrl = $derived(
    typeof window !== 'undefined'
      ? `${window.location.origin}/drop?room=${encodeURIComponent(room)}`
      : `/drop?room=${encodeURIComponent(room)}`,
  );

  let selectedPeer = $derived(targetId === '*' ? null : peers.find((p) => p.id === targetId) || null);
  let targetLabel = $derived(selectedPeer ? selectedPeer.alias : '房间内全部设备');
  let canSend = $derived(status === 'connected' && !!selfPeer && !!secret);

  function setRoom(next: string, openQR = false) {
    roomErr = '';
    sendErr = '';
    sendOk = '';
    room = next;
    roomInput = next === 'lan' ? '' : next;
    if (openQR) showQR = true;
    onRoomChange?.(next);
  }

  function switchCustomRoom() {
    const cleaned = roomInput.trim().toLowerCase();
    if (!cleaned || cleaned === 'lan') {
      setRoom('lan');
      return;
    }
    if (!ROOM_RE.test(cleaned)) {
      roomErr = '房间号需为 lan 或 4–16 位字母/数字';
      return;
    }
    setRoom(cleaned);
  }

  function generatePrivateRoom() {
    let num = 0;
    if (typeof crypto !== 'undefined' && crypto.getRandomValues) {
      const arr = new Uint32Array(1);
      crypto.getRandomValues(arr);
      num = 100000 + (arr[0] % 900000);
    } else {
      num = 100000 + Math.floor(Math.random() * 900000);
    }
    setRoom(String(num), true);
  }

  function applyAlias() {
    const trimmed = aliasDraft.trim().slice(0, 32);
    aliasDraft = trimmed;
    saveStoredAlias(trimmed);
    if (trimmed !== activeAlias) {
      activeAlias = trimmed;
    }
  }

  async function readErrorMessage(res: Response, fallback: string): Promise<string> {
    const raw = await res.text().catch(() => '');
    if (raw) {
      try {
        const parsed = JSON.parse(raw);
        if (parsed?.error) return parsed.error;
      } catch {
        return raw.slice(0, 200);
      }
    }
    return fallback;
  }

  async function sendText() {
    if (!canSend || !selfPeer) return;
    const body = textInput.trim();
    if (!body) {
      sendErr = '请输入要发送的文本内容';
      return;
    }
    sendingText = true;
    sendErr = '';
    sendOk = '';
    try {
      const res = await fetch('/api/drop/text', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          from_id: selfPeer.id,
          secret,
          to_id: targetId,
          text: textInput,
        }),
      });
      if (!res.ok) {
        throw new Error(await readErrorMessage(res, `发送文本失败 (${res.status})`));
      }
      textInput = '';
      sendOk =
        peers.length === 0 && targetId === '*'
          ? '已发出（当前房间暂无其他在线设备）'
          : `已发送文本给「${targetLabel}」✓`;
      setTimeout(() => (sendOk = ''), 2600);
    } catch (e) {
      sendErr = e instanceof Error ? e.message : '发送文本失败';
    } finally {
      sendingText = false;
    }
  }

  async function uploadFiles(files: File[]) {
    if (files.length === 0) return;
    if (!canSend || !selfPeer) {
      sendErr = '正在连接房间，请稍候重试';
      return;
    }
    sendingFiles = true;
    sendErr = '';
    sendOk = '';
    const totalSize = files.reduce((acc, f) => acc + f.size, 0);
    uploadingHint = `正在发送 ${files.length} 个文件 (${formatBytes(totalSize)})…`;
    try {
      // IMPORTANT: streaming MultipartReader on server requires metadata fields BEFORE file parts!
      const fd = new FormData();
      fd.append('from_id', selfPeer.id);
      fd.append('secret', secret);
      fd.append('to_id', targetId);
      for (const f of files) {
        fd.append('file', f);
      }
      const res = await fetch('/api/drop/upload', {
        method: 'POST',
        body: fd,
      });
      if (!res.ok) {
        throw new Error(await readErrorMessage(res, `文件发送失败 (${res.status})`));
      }
      sendOk =
        peers.length === 0 && targetId === '*'
          ? `已上传 ${files.length} 个文件（当前房间暂无其他在线设备）`
          : `已发送 ${files.length} 个文件给「${targetLabel}」✓`;
      setTimeout(() => (sendOk = ''), 3200);
    } catch (e) {
      sendErr = e instanceof Error ? e.message : '文件发送失败';
    } finally {
      sendingFiles = false;
      uploadingHint = '';
    }
  }

  function handleFileInput(e: Event) {
    const input = e.currentTarget as HTMLInputElement;
    const files = Array.from(input.files || []);
    input.value = '';
    if (files.length > 0) void uploadFiles(files);
  }

  function handleDrop(e: DragEvent) {
    e.preventDefault();
    dragging = false;
    const files = Array.from(e.dataTransfer?.files || []);
    if (files.length > 0) void uploadFiles(files);
  }

  async function copyVal(key: string, val: string) {
    if (await copyToClipboard(val)) {
      copiedKey = key;
      setTimeout(() => (copiedKey = ''), 1600);
    }
  }

  function downloadUrl(f: DropFileOffer): string {
    return `/api/drop/download/${encodeURIComponent(f.id)}?token=${encodeURIComponent(f.token)}`;
  }

  function isExpired(f: DropFileOffer): boolean {
    return f.expires_at > 0 && f.expires_at <= nowSec;
  }

  function formatExpiryHint(expiresAt: number): string {
    const remainSec = expiresAt - nowSec;
    if (remainSec <= 0) return '已过期';
    const mins = Math.max(1, Math.ceil(remainSec / 60));
    return `剩余约 ${mins} 分钟（15 分钟有效）`;
  }
</script>

<div class="w-full space-y-4">
  <!-- Top Bar: Connection Status, Alias, Room Switcher, QR Join -->
  <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3.5 text-xs">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex flex-wrap items-center gap-2">
        <Badge variant={status === 'connected' ? 'success' : 'warning'}>
          {#if status === 'connected'}
            <Wifi size={11} /> 已连接
          {:else}
            <WifiOff size={11} /> 连接中…
          {/if}
        </Badge>
        <Badge variant="info">
          {room === 'lan' ? '局域网大厅 · lan' : `私密房间 · ${room}`}
        </Badge>
        {#if selfPeer}
          <span class="text-muted-foreground font-mono">
            本机：{selfPeer.alias}{selfPeer.ip ? ` (${selfPeer.ip})` : ''}
          </span>
        {/if}
      </div>

      <div class="flex flex-wrap items-center gap-1.5">
        <Button size="sm" variant={showQR ? 'primary' : 'outline'} onclick={() => (showQR = !showQR)}>
          <QrCode size={13} /> 扫码加入
        </Button>
        <Button size="sm" variant="outline" onclick={() => copyVal('room-url', roomUrl)}>
          {#if copiedKey === 'room-url'}
            <Check size={12} class="text-success" /> 已复制链接
          {:else}
            <Copy size={12} /> 复制房间链接
          {/if}
        </Button>
      </div>
    </div>

    <!-- Alias & Room Controls -->
    <div class="grid grid-cols-1 lg:grid-cols-3 gap-2.5 pt-2 border-t border-border/70">
      <form
        onsubmit={(e) => {
          e.preventDefault();
          applyAlias();
        }}
        class="flex items-center gap-1.5"
      >
        <div class="flex-1 min-w-0">
          <Input
            bind:value={aliasDraft}
            placeholder="本机昵称（如 我的手机）"
            aria-label="本机昵称"
            class="h-8 text-xs"
            maxlength={32}
          />
        </div>
        <Button type="submit" size="sm" variant="secondary" class="shrink-0">更新昵称</Button>
      </form>

      <div class="flex flex-wrap items-center gap-1.5 lg:col-span-2">
        <Button
          size="sm"
          variant={room === 'lan' ? 'primary' : 'outline'}
          onclick={() => setRoom('lan')}
        >
          局域网大厅 (lan)
        </Button>
        <form
          onsubmit={(e) => {
            e.preventDefault();
            switchCustomRoom();
          }}
          class="flex items-center gap-1.5 flex-1 min-w-44"
        >
          <div class="flex-1 min-w-0">
            <Input
              bind:value={roomInput}
              placeholder="输入 4–16 位房间号"
              aria-label="房间号"
              class="h-8 text-xs font-mono"
              maxlength={16}
            />
          </div>
          <Button type="submit" size="sm" variant="secondary" class="shrink-0">切换房间</Button>
        </form>
        <Button size="sm" variant="outline" onclick={generatePrivateRoom} class="shrink-0">
          <Shuffle size={12} /> 生成私密房间
        </Button>
      </div>
    </div>

    {#if roomErr}
      <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-1.5 text-destructive">
        {roomErr}
      </div>
    {/if}
    {#if connErr}
      <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-1.5 text-destructive">
        {connErr}
      </div>
    {/if}

    <!-- Collapsible QR Code Card -->
    {#if showQR}
      <div class="rounded-lg border border-border bg-muted/30 p-4 flex flex-col sm:flex-row items-center gap-4">
        <QRCodeBox value={roomUrl} size={152} />
        <div class="space-y-2 text-center sm:text-left min-w-0 flex-1">
          <div class="text-sm font-semibold">手机微信 / 相机扫码免装直连</div>
          <p class="text-muted-foreground leading-relaxed">
            无需安装任何 App，手机扫码打开即可自动进入当前房间
            <strong class="text-foreground font-mono">{room}</strong>，实时互传文本与文件。
          </p>
          <div class="flex flex-wrap items-center justify-center sm:justify-start gap-2">
            <code class="rounded bg-background border border-border px-2 py-1 font-mono text-[11px] break-all select-all">
              {roomUrl}
            </code>
            <Button size="sm" variant="primary" onclick={() => copyVal('qr-url', roomUrl)}>
              {#if copiedKey === 'qr-url'}
                <Check size={12} /> 已复制 ✓
              {:else}
                <Copy size={12} /> 复制链接
              {/if}
            </Button>
          </div>
        </div>
      </div>
    {/if}
  </div>

  <!-- Online Devices List -->
  <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3 text-xs">
    <div class="flex items-center justify-between gap-2">
      <h2 class="text-sm font-semibold flex items-center gap-1.5">
        <Users size={15} class="text-info" />
        其他在线设备 ({peers.length})
      </h2>
      <span class="text-muted-foreground">
        当前发送目标：<strong class="text-foreground">{targetLabel}</strong>
      </span>
    </div>

    <div class="flex flex-wrap gap-2">
      <button
        type="button"
        onclick={() => (targetId = '*')}
        class={[
          'flex items-center gap-2 rounded-lg border px-3 py-2 text-left transition-colors cursor-pointer',
          targetId === '*'
            ? 'border-primary bg-primary/10 text-foreground ring-1 ring-primary/30'
            : 'border-border bg-background hover:border-ring text-muted-foreground hover:text-foreground',
        ]}
      >
        <Users size={15} class={targetId === '*' ? 'text-primary' : ''} />
        <div>
          <div class="font-medium leading-tight">房间内全部设备 (*)</div>
          <div class="text-[11px] text-muted-foreground">广播给同房间 {peers.length} 台设备</div>
        </div>
      </button>

      {#each peers as peer (peer.id)}
        <button
          type="button"
          onclick={() => (targetId = peer.id)}
          class={[
            'flex items-center gap-2 rounded-lg border px-3 py-2 text-left transition-colors cursor-pointer',
            targetId === peer.id
              ? 'border-primary bg-primary/10 text-foreground ring-1 ring-primary/30'
              : 'border-border bg-background hover:border-ring text-foreground',
          ]}
        >
          {#if peer.device_type === 'mobile'}
            <Smartphone size={15} class="text-info shrink-0" />
          {:else}
            <Laptop size={15} class="text-muted-foreground shrink-0" />
          {/if}
          <div class="min-w-0">
            <div class="font-medium leading-tight truncate max-w-36">{peer.alias}</div>
            <div class="text-[11px] font-mono text-muted-foreground truncate">
              {peer.ip || peer.device_type}
            </div>
          </div>
        </button>
      {/each}
    </div>

    {#if peers.length === 0}
      <div class="rounded-md bg-muted/40 border border-dashed border-border px-3 py-2.5 text-muted-foreground">
        当前房间暂无其他在线设备。点击上方「扫码加入」用手机浏览器打开，或在另一台电脑访问同一房间即可立即互传。
      </div>
    {/if}
  </div>

  <!-- Feedback Banners -->
  {#if sendErr}
    <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3.5 py-2 text-xs text-destructive flex items-center justify-between gap-2">
      <span>{sendErr}</span>
      <button type="button" onclick={() => (sendErr = '')} class="cursor-pointer opacity-70 hover:opacity-100">✕</button>
    </div>
  {/if}
  {#if sendOk}
    <div class="rounded-md bg-emerald-500/10 border border-emerald-500/20 px-3.5 py-2 text-xs text-success flex items-center justify-between gap-2">
      <span>{sendOk}</span>
      <button type="button" onclick={() => (sendOk = '')} class="cursor-pointer opacity-70 hover:opacity-100">✕</button>
    </div>
  {/if}

  <!-- Quick Send Zone: Text + File Drop -->
  <div class="grid grid-cols-1 lg:grid-cols-2 gap-4 text-xs">
    <!-- Card 1: Send Text / Clipboard -->
    <div class="rounded-[var(--radius)] border border-border bg-card p-4 flex flex-col gap-3">
      <div class="flex items-center justify-between">
        <h3 class="text-sm font-semibold flex items-center gap-1.5">
          <MessageSquareText size={15} class="text-info" />
          发文本 / 剪贴板
        </h3>
        <span class="text-[11px] text-muted-foreground">Ctrl+Enter 快捷发送 · 上限 64 KB</span>
      </div>

      <textarea
        bind:value={textInput}
        rows="4"
        placeholder="粘贴网址、验证码、代码片段或临时文字…"
        onkeydown={(e) => {
          if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
            e.preventDefault();
            void sendText();
          }
        }}
        class="w-full flex-1 rounded-[var(--radius)] border border-input bg-background p-2.5 text-sm outline-none focus:ring-2 focus:ring-ring"
      ></textarea>

      <div class="flex items-center justify-between gap-2">
        <span class="text-muted-foreground truncate">目标：{targetLabel}</span>
        <Button
          size="sm"
          variant="primary"
          disabled={!canSend || sendingText || !textInput.trim()}
          onclick={() => void sendText()}
        >
          <Send size={12} />
          {sendingText ? '发送中…' : `发送给 ${targetLabel}`}
        </Button>
      </div>
    </div>

    <!-- Card 2: Send Files (Drag & Drop + Multi-Select) -->
    <div class="rounded-[var(--radius)] border border-border bg-card p-4 flex flex-col gap-3">
      <div class="flex items-center justify-between">
        <h3 class="text-sm font-semibold flex items-center gap-1.5">
          <Upload size={15} class="text-info" />
          发文件（支持拖拽与多选）
        </h3>
        <span class="text-[11px] text-muted-foreground">单文件 ≤ 256 MB · 临时保存 15 分钟</span>
      </div>

      <label
        ondragover={(e) => {
          e.preventDefault();
          dragging = true;
        }}
        ondragleave={() => (dragging = false)}
        ondrop={handleDrop}
        class={[
          'flex-1 flex flex-col items-center justify-center rounded-xl border-2 border-dashed p-6 text-center transition-colors',
          !canSend || sendingFiles ? 'opacity-60 pointer-events-none' : 'cursor-pointer',
          dragging ? 'border-info bg-blue-500/5' : 'border-border hover:border-ring',
        ]}
      >
        <Upload size={22} class="text-muted-foreground mb-2" />
        {#if sendingFiles}
          <span class="text-sm font-medium text-info">{uploadingHint || '正在发送文件…'}</span>
          <span class="text-muted-foreground mt-1">发送完成后对方将立即收到下载卡片</span>
        {:else}
          <span class="text-sm font-medium text-foreground">拖拽文件到此处，或点击选择文件</span>
          <span class="text-muted-foreground mt-1">支持一次多选 · 将立即发送给「{targetLabel}」</span>
        {/if}
        <input
          type="file"
          multiple
          class="hidden"
          disabled={!canSend || sendingFiles}
          onchange={handleFileInput}
        />
      </label>
    </div>
  </div>

  <!-- Received Texts & Files -->
  <div class="grid grid-cols-1 lg:grid-cols-2 gap-4 text-xs">
    <!-- Received Texts -->
    <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3">
      <div class="flex items-center justify-between">
        <h3 class="text-sm font-semibold flex items-center gap-1.5">
          <MessageSquareText size={14} class="text-muted-foreground" />
          已收到的文本 ({receivedTexts.length})
        </h3>
        {#if receivedTexts.length > 0}
          <button
            type="button"
            onclick={() => (receivedTexts = [])}
            class="text-muted-foreground hover:text-foreground cursor-pointer"
          >清空</button>
        {/if}
      </div>

      {#if receivedTexts.length === 0}
        <div class="py-8 text-center text-muted-foreground">暂无收到的文本消息</div>
      {:else}
        <div class="space-y-2.5 max-h-96 overflow-y-auto pr-0.5">
          {#each receivedTexts as msg (msg.id)}
            <div class="rounded-lg border border-border bg-surface/40 p-3 space-y-2">
              <div class="flex items-center justify-between gap-2">
                <div class="flex items-center gap-1.5 min-w-0">
                  <Badge variant="outline">{msg.from_alias}</Badge>
                  <span class="text-[11px] text-muted-foreground">{formatRelativeTime(msg.ts)}</span>
                </div>
                <Button size="sm" variant="outline" onclick={() => copyVal(`txt-${msg.id}`, msg.text)}>
                  {#if copiedKey === `txt-${msg.id}`}
                    <Check size={12} class="text-success" /> 已复制 ✓
                  {:else}
                    <Copy size={12} /> 复制
                  {/if}
                </Button>
              </div>
              <pre class="whitespace-pre-wrap break-words font-mono text-xs text-foreground select-text bg-background/70 rounded border border-border/60 p-2.5 max-h-48 overflow-auto">{msg.text}</pre>
            </div>
          {/each}
        </div>
      {/if}
    </div>

    <!-- Received Files -->
    <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3">
      <div class="flex items-center justify-between">
        <h3 class="text-sm font-semibold flex items-center gap-1.5">
          <FileText size={14} class="text-muted-foreground" />
          已收到的文件 ({receivedFiles.length})
        </h3>
        {#if receivedFiles.length > 0}
          <button
            type="button"
            onclick={() => (receivedFiles = [])}
            class="text-muted-foreground hover:text-foreground cursor-pointer"
          >清空</button>
        {/if}
      </div>

      {#if receivedFiles.length === 0}
        <div class="py-8 text-center text-muted-foreground">暂无收到的文件</div>
      {:else}
        <div class="divide-y divide-border/70 rounded-lg border border-border max-h-96 overflow-y-auto">
          {#each receivedFiles as f (f.id)}
            <div class="flex items-center justify-between gap-3 px-3 py-2.5">
              <div class="min-w-0 space-y-0.5">
                <div class="font-medium text-sm text-foreground truncate" title={f.name}>{f.name}</div>
                <div class="flex flex-wrap items-center gap-1.5 text-[11px] text-muted-foreground">
                  <Badge variant="outline">{f.from_alias}</Badge>
                  <span class="font-mono">{formatBytes(f.size)}</span>
                  <span>· {formatExpiryHint(f.expires_at)}</span>
                </div>
              </div>
              {#if isExpired(f)}
                <Badge variant="destructive" class="shrink-0">已过期</Badge>
              {:else}
                <a
                  href={downloadUrl(f)}
                  download={f.name}
                  class="inline-flex h-7 items-center gap-1 rounded-[calc(var(--radius)-2px)] bg-primary px-2.5 text-xs font-medium text-primary-foreground hover:opacity-90 shrink-0"
                >
                  <Download size={12} /> 下载
                </a>
              {/if}
            </div>
          {/each}
        </div>
      {/if}
    </div>
  </div>
</div>
