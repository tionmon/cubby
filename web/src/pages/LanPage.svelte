<script lang="ts">
  import type { Component } from 'svelte';
  import { api, apiDelete, apiPost, apiPut } from '$lib/api';
  import { appStore } from '$lib/auth.svelte';
  import { copyToClipboard } from '$lib/clipboard';
  import { formatBytes, formatRelativeTime } from '$lib/format';
  import type { Entry, Peer, PendingLANRequest } from '$lib/types';
  import Button from '$lib/ui/Button.svelte';
  import Input from '$lib/ui/Input.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import Modal from '$lib/ui/Modal.svelte';
  import FileIcon from '../components/FileIcon.svelte';
  import {
    Radio,
    Smartphone,
    Laptop,
    Send,
    Plus,
    Check,
    X,
    Settings2,
    RefreshCw,
    Trash2,
    Copy,
    FolderOpen,
    Upload,
    MessageSquareText,
    ChevronRight,
    Wifi,
    WifiOff,
    Globe,
    ExternalLink,
  } from '@lucide/svelte';

  interface LANSettings {
    enabled: boolean;
    alias: string;
    port: number;
    pin: string;
    auto_accept: boolean;
    inbox_mount: string;
    inbox_dir: string;
  }

  interface ActiveTransfer {
    id: string;
    direction: 'send' | 'receive';
    peer: string;
    file: string;
    loaded: number;
    total: number;
  }

  interface HistoryLog {
    ts: number;
    direction: 'send' | 'receive' | 'info';
    text: string;
    preview?: string;
  }

  let peers = $state<Peer[]>([]);
  let lanTab = $state<'localsend' | 'webdrop'>('localsend');
  let WebDropViewComp = $state<Component<any> | null>(null);
  let webDropLoading = $state(false);
  let webDropErr = $state('');

  $effect(() => {
    if (lanTab === 'webdrop' && !WebDropViewComp && !webDropLoading) {
      webDropLoading = true;
      webDropErr = '';
      void import('../components/WebDropView.svelte')
        .then((mod) => {
          WebDropViewComp = mod.default;
        })
        .catch((e) => {
          webDropErr = e instanceof Error ? e.message : '加载网页快传组件失败';
        })
        .finally(() => {
          webDropLoading = false;
        });
    }
  });
  let pending = $state<PendingLANRequest[]>([]);
  let fingerprint = $state('');
  let running = $state(false);
  let multicast = $state(false);
  let lanIPs = $state<string[]>([]);
  let sseConnected = $state(false);
  let nowSec = $state(Math.floor(Date.now() / 1000));

  // Separate server settings vs editable form state so SSE refreshes never wipe edits!
  let formInitialized = $state(false);
  let committedAlias = $state('Cubby');
  let committedPort = $state('53317');
  let form = $state<{ enabled: boolean; alias: string; port: string; pin: string; auto_accept: boolean; inbox_mount: string; inbox_dir: string }>({
    enabled: false,
    alias: 'Cubby',
    port: '53317',
    pin: '',
    auto_accept: false,
    inbox_mount: 'store',
    inbox_dir: '/inbox/localsend',
  });
  let savingSettings = $state(false);
  let settingsMsg = $state('');

  let transfers = $state<Record<string, ActiveTransfer>>({});
  let logs = $state<HistoryLog[]>([]);

  // Scan / Manual peer
  let scanning = $state(false);
  let manualIP = $state('');
  let manualPort = $state('53317');
  let addingPeer = $state(false);
  let errMsg = $state('');
  let okMsg = $state('');
  let copiedKey = $state('');

  // Overhauled Send Modal (3 tabs: Mount File Picker / Local Browser Upload / Text Message)
  let sendOpen = $state(false);
  let targetPeer = $state<Peer | null>(null);
  let sendTab = $state<'mount' | 'upload' | 'text'>('mount');
  let sendPIN = $state('');
  let sending = $state(false);
  let sendErr = $state('');

  // Tab 1: Interactive Storage File Picker
  let pickerMount = $state('');
  let pickerDir = $state('');
  let pickerEntries = $state<Entry[]>([]);
  let pickerLoading = $state(false);
  let pickerErr = $state('');
  let pickerSeq = 0;
  let pickedPaths = $state<Set<string>>(new Set());

  // Tab 2: Local Browser Files
  let localUploadFiles = $state<File[]>([]);

  // Tab 3: Plain Text Message
  let sendTextContent = $state('');

  let isAdmin = $derived(appStore.user?.role === 'admin');
  let activeTransfersList = $derived(Object.values(transfers));

  async function loadDevices(syncForm = false) {
    try {
      const res = await api<{
        devices: Peer[];
        pending: PendingLANRequest[];
        fingerprint: string;
        settings: LANSettings;
        running: boolean;
        multicast: boolean;
        lan_ips: string[];
      }>('/api/lan/devices');
      peers = res.devices || [];
      pending = res.pending || [];
      fingerprint = res.fingerprint || '';
      running = !!res.running;
      multicast = !!res.multicast;
      lanIPs = res.lan_ips || [];
      if (res.settings) {
        committedAlias = res.settings.alias || 'Cubby';
        committedPort = String(res.settings.port || 53317);
        if (!formInitialized || syncForm) {
          form = {
            enabled: res.settings.enabled,
            alias: res.settings.alias || 'Cubby',
            port: String(res.settings.port || 53317),
            pin: res.settings.pin || '',
            auto_accept: !!res.settings.auto_accept,
            inbox_mount: res.settings.inbox_mount || 'store',
            inbox_dir: res.settings.inbox_dir || '/inbox/localsend',
          };
          formInitialized = true;
        }
      }
    } catch (e) {
      errMsg = e instanceof Error ? e.message : '加载设备状态失败';
    }
  }

  $effect(() => {
    void loadDevices(true);
    const clock = setInterval(() => {
      const now = Math.floor(Date.now() / 1000);
      nowSec = now;
      if (pending.some((req) => 60 - (now - req.created_at) <= 0)) {
        pending = pending.filter((req) => 60 - (now - req.created_at) > 0);
      }
    }, 1000);

    let hasOpenedOnce = false;
    let hadSseError = false;
    const es = new EventSource('/api/lan/events');
    es.onopen = () => {
      sseConnected = true;
      if (hasOpenedOnce || hadSseError) {
        transfers = {};
        void loadDevices(false);
      }
      hasOpenedOnce = true;
      hadSseError = false;
    };
    es.onerror = () => {
      sseConnected = false;
      hadSseError = true;
    };

    es.addEventListener('init', (e) => {
      sseConnected = true;
      try {
        const d = JSON.parse((e as MessageEvent).data);
        if (d.devices) peers = d.devices;
        if (d.pending) pending = d.pending;
      } catch {}
    });
    es.addEventListener('peers', (e) => {
      try {
        peers = JSON.parse((e as MessageEvent).data) || [];
      } catch {}
    });
    es.addEventListener('incoming_request', (e) => {
      try {
        const req = JSON.parse((e as MessageEvent).data) as PendingLANRequest;
        pending = [req, ...pending.filter((p) => p.id !== req.id)];
      } catch {}
    });
    es.addEventListener('transfer_progress', (e) => {
      try {
        const d = JSON.parse((e as MessageEvent).data) as ActiveTransfer;
        transfers = { ...transfers, [d.id]: d };
      } catch {}
    });
    es.addEventListener('transfer_done', (e) => {
      try {
        const d = JSON.parse((e as MessageEvent).data);
        // Clean matching active transfer bar
        const nextT = { ...transfers };
        for (const k of Object.keys(nextT)) {
          if (nextT[k].file === d.file && nextT[k].direction === d.direction) delete nextT[k];
        }
        transfers = nextT;
        const dirText = d.direction === 'receive' ? `已接收来自 ${d.sender || '设备'}` : `已发送给 ${d.peer || '设备'}`;
        const dir: HistoryLog['direction'] = d.direction === 'receive' ? 'receive' : 'send';
        logs = [
          {
            ts: Math.floor(Date.now() / 1000),
            direction: dir,
            text: `${dirText}：${d.file} (${formatBytes(d.size)})`,
            preview: d.preview,
          },
          ...logs,
        ].slice(0, 30);
        void appStore.refreshInboxCount();
      } catch {}
    });
    es.addEventListener('transfer_error', (e) => {
      try {
        const d = JSON.parse((e as MessageEvent).data) as {
          id?: string;
          session?: string;
          direction?: 'send' | 'receive';
          peer?: string;
          sender?: string;
          file?: string;
          error?: string;
        };
        const nextT = { ...transfers };
        if (d.id && nextT[d.id]) {
          delete nextT[d.id];
        } else {
          for (const k of Object.keys(nextT)) {
            const matchSession = d.session && k.startsWith(`${d.session}:`);
            const matchFile = d.file && nextT[k].file === d.file && (!d.direction || nextT[k].direction === d.direction);
            if (matchSession || matchFile) delete nextT[k];
          }
        }
        transfers = nextT;
        const who = d.sender || d.peer || '设备';
        const what = d.file ? `「${d.file}」` : '文件';
        const reason = d.error || '传输失败或已中断';
        errMsg = `传输失败（${who} · ${what}）：${reason}`;
        logs = [
          {
            ts: Math.floor(Date.now() / 1000),
            direction: 'info' as const,
            text: `传输失败 · ${what} (${who})：${reason}`,
          },
          ...logs,
        ].slice(0, 30);
      } catch {}
    });

    return () => {
      clearInterval(clock);
      es.close();
    };
  });

  async function scanLAN() {
    scanning = true;
    errMsg = '';
    okMsg = '';
    try {
      await apiPost('/api/lan/scan');
      await new Promise((r) => setTimeout(r, 700));
      await loadDevices(false);
      okMsg = peers.length > 0 ? `扫描完成，当前在线 ${peers.length} 台设备` : '已发送局域网组播广播（暂未收到其他设备响应）';
      setTimeout(() => (okMsg = ''), 3000);
    } catch (e) {
      errMsg = e instanceof Error ? e.message : '扫描失败';
    } finally {
      scanning = false;
    }
  }

  async function saveSettings() {
    if (!isAdmin) return;
    savingSettings = true;
    errMsg = '';
    settingsMsg = '';
    try {
      const portNum = parseInt(String(form.port).trim(), 10);
      if (!Number.isFinite(portNum) || portNum < 1 || portNum > 65535) {
        throw new Error('端口号必须在 1 - 65535 之间');
      }
      const payload: LANSettings = {
        enabled: !!form.enabled,
        alias: form.alias.trim() || 'Cubby',
        port: portNum,
        pin: form.pin.trim(),
        auto_accept: !!form.auto_accept,
        inbox_mount: form.inbox_mount || 'store',
        inbox_dir: form.inbox_dir || '/inbox/localsend',
      };
      await apiPut<LANSettings>('/api/lan/settings', payload);
      await loadDevices(true);
      settingsMsg = '配置已保存并应用 ✓';
      setTimeout(() => (settingsMsg = ''), 2500);
    } catch (e) {
      errMsg = e instanceof Error ? e.message : '保存失败';
    } finally {
      savingSettings = false;
    }
  }

  async function addPeerManual() {
    const ip = manualIP.trim();
    if (!ip) return;
    addingPeer = true;
    errMsg = '';
    okMsg = '';
    try {
      const portNum = parseInt(String(manualPort).trim(), 10) || 53317;
      const peer = await apiPost<Peer>('/api/lan/devices', { ip, port: portNum });
      manualIP = '';
      await loadDevices(false);
      okMsg = `已成功配对设备「${peer.alias}」(${peer.ip}:${peer.port})`;
      setTimeout(() => (okMsg = ''), 3500);
    } catch (e) {
      errMsg = e instanceof Error ? e.message : '连接设备失败（请确认对方已打开 LocalSend App 且处于同一网络）';
    } finally {
      addingPeer = false;
    }
  }

  async function removePeer(peer: Peer) {
    errMsg = '';
    try {
      await apiDelete(`/api/lan/devices/${encodeURIComponent(peer.id)}`);
      peers = peers.filter((p) => p.id !== peer.id);
    } catch (e) {
      errMsg = e instanceof Error ? e.message : '移除设备失败';
    }
  }

  async function respond(id: string, accept: boolean) {
    errMsg = '';
    try {
      await apiPost(`/api/lan/requests/${id}/${accept ? 'accept' : 'reject'}`);
      pending = pending.filter((p) => p.id !== id);
    } catch (e) {
      errMsg = e instanceof Error ? e.message : (accept ? '接收传输请求失败' : '拒绝传输请求失败');
      await loadDevices(false);
    }
  }

  // --- Send Modal Helpers ---
  async function loadPickerDir(mountId: string, dir: string) {
    if (!mountId) return;
    const seq = ++pickerSeq;
    pickerLoading = true;
    pickerErr = '';
    try {
      const res = await api<{ entries: Entry[] }>(
        `/api/fs/${encodeURIComponent(mountId)}/list?path=${encodeURIComponent(dir)}&limit=300`,
      );
      if (seq !== pickerSeq) return;
      pickerEntries = res.entries || [];
      pickerDir = dir;
    } catch (e) {
      if (seq !== pickerSeq) return;
      pickerEntries = [];
      pickerErr = e instanceof Error ? e.message : '读取目录失败';
    } finally {
      if (seq === pickerSeq) pickerLoading = false;
    }
  }

  function openSendModal(peer: Peer) {
    targetPeer = peer;
    sendTab = 'mount';
    sendPIN = '';
    sendErr = '';
    pickerErr = '';
    pickedPaths = new Set();
    localUploadFiles = [];
    sendTextContent = '';
    pickerMount = appStore.mounts[0]?.id || '';
    pickerDir = '';
    sendOpen = true;
    if (pickerMount) void loadPickerDir(pickerMount, '');
  }

  function togglePickedPath(p: string) {
    const next = new Set(pickedPaths);
    if (next.has(p)) next.delete(p);
    else next.add(p);
    pickedPaths = next;
  }

  async function executeSend() {
    if (!targetPeer) return;
    sending = true;
    sendErr = '';
    try {
      if (sendTab === 'mount') {
        const paths = [...pickedPaths];
        if (paths.length === 0) throw new Error('请至少勾选一个文件');
        await apiPost('/api/lan/send', {
          peer_id: targetPeer.id,
          mount_id: pickerMount,
          paths,
          pin: sendPIN.trim(),
        });
      } else if (sendTab === 'upload') {
        if (localUploadFiles.length === 0) throw new Error('请先选择要发送的本地文件');
        const fd = new FormData();
        fd.append('peer_id', targetPeer.id);
        if (sendPIN.trim()) fd.append('pin', sendPIN.trim());
        for (const f of localUploadFiles) fd.append('file', f);
        const res = await fetch('/api/lan/send-upload', {
          method: 'POST',
          credentials: 'same-origin',
          headers: { 'X-Cubby': '1' },
          body: fd,
        });
        if (!res.ok) {
          const j = await res.json().catch(() => ({}));
          throw new Error(j.error || `发送失败 (${res.status})`);
        }
      } else {
        if (!sendTextContent.trim()) throw new Error('请输入要发送的文本内容');
        await apiPost('/api/lan/send-text', {
          peer_id: targetPeer.id,
          text: sendTextContent,
          pin: sendPIN.trim(),
        });
      }
      sendOpen = false;
      okMsg = `已发送给「${targetPeer.alias}」`;
      setTimeout(() => (okMsg = ''), 3000);
    } catch (e) {
      sendErr = e instanceof Error ? e.message : '发送失败';
    } finally {
      sending = false;
    }
  }

  async function copyInfo(key: string, val: string) {
    if (await copyToClipboard(val)) {
      copiedKey = key;
      setTimeout(() => (copiedKey = ''), 1500);
    }
  }
</script>

<div class="flex-1 overflow-auto p-6 max-w-5xl mx-auto w-full space-y-5">
  <!-- Top Mode Switcher: LocalSend Native vs Zero-Install WebDrop -->
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div class="inline-flex flex-wrap items-center gap-1 rounded-[var(--radius)] bg-muted p-1 text-xs">
      <button
        type="button"
        onclick={() => (lanTab = 'localsend')}
        class={[
          'flex items-center gap-1.5 px-3 py-1.5 rounded-md font-medium cursor-pointer transition-colors',
          lanTab === 'localsend' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground',
        ]}
      >
        <Radio size={13} /> LocalSend 原生快传
      </button>
      <button
        type="button"
        onclick={() => (lanTab = 'webdrop')}
        class={[
          'flex items-center gap-1.5 px-3 py-1.5 rounded-md font-medium cursor-pointer transition-colors',
          lanTab === 'webdrop' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground',
        ]}
      >
        <Globe size={13} /> 免装网页快传（浏览器直连）
      </button>
    </div>

    <a
      href="/drop"
      target="_blank"
      rel="noopener"
      class="inline-flex items-center gap-1.5 rounded-[var(--radius)] border border-border bg-card px-2.5 py-1.5 text-xs text-muted-foreground hover:text-foreground hover:bg-accent transition-colors"
    >
      打开独立页 /drop <ExternalLink size={12} />
    </a>
  </div>

  {#if lanTab === 'webdrop'}
    {#if WebDropViewComp}
      <WebDropViewComp initialRoom="lan" />
    {:else if webDropErr}
      <div class="rounded-[var(--radius)] border border-red-500/20 bg-red-500/10 p-6 text-center text-sm text-destructive">
        {webDropErr}
      </div>
    {:else}
      <div class="rounded-[var(--radius)] border border-border bg-card p-10 text-center text-sm text-muted-foreground">
        正在加载免装网页快传…
      </div>
    {/if}
  {:else}
  <!-- Header & Live Status Badges -->
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div>
      <h1 class="text-base font-semibold flex items-center gap-2">
        <Radio size={17} class={running ? 'text-success' : 'text-muted-foreground'} />
        局域网快传（LocalSend v2.2）
      </h1>
      <p class="text-xs text-muted-foreground mt-0.5">
        支持手机/电脑官方 LocalSend App 互传文件与文本；接收的内容自动汇入统一收件箱
      </p>
    </div>
    <div class="flex flex-wrap items-center gap-1.5">
      <Badge variant={running ? 'success' : 'outline'}>
        {running ? '服务运行中' : '服务已停用'}
      </Badge>
      <Badge variant={multicast ? 'info' : 'outline'}>
        {multicast ? '多网卡组播已开启' : '组播未就绪'}
      </Badge>
      <Badge variant={sseConnected ? 'outline' : 'warning'}>
        {#if sseConnected}<Wifi size={10} /> 实时同步{:else}<WifiOff size={10} /> 连接中{/if}
      </Badge>
      <Button size="sm" variant="primary" disabled={scanning || !running} onclick={scanLAN}>
        <RefreshCw size={13} class={scanning ? 'animate-spin' : ''} /> {scanning ? '扫描中…' : '扫描设备'}
      </Button>
    </div>
  </div>

  <!-- Server Address Info Strip (helpful for phone manual connect!) -->
  <div class="rounded-[var(--radius)] border border-border bg-card px-4 py-3 flex flex-wrap items-center justify-between gap-3 text-xs">
    <div class="flex flex-wrap items-center gap-3">
      <span class="text-muted-foreground">本机设备名：<strong class="text-foreground">{committedAlias}</strong></span>
      {#if lanIPs.length > 0}
        <span class="text-muted-foreground flex items-center gap-1.5">
          局域网地址：
          {#each lanIPs as ip}
            {@const endpoint = `${ip}:${committedPort}`}
            <button
              type="button"
              onclick={() => copyInfo(endpoint, endpoint)}
              class="inline-flex items-center gap-1 rounded border border-border bg-muted/60 px-2 py-0.5 font-mono text-foreground hover:bg-accent cursor-pointer"
              title="点击复制（可在手机 LocalSend 中按此 IP 添加）"
            >
              {endpoint}
              {#if copiedKey === endpoint}<Check size={11} class="text-success" />{:else}<Copy size={11} />{/if}
            </button>
          {/each}
        </span>
      {/if}
    </div>
    {#if fingerprint}
      <button
        type="button"
        onclick={() => copyInfo('fp', fingerprint)}
        class="inline-flex items-center gap-1 text-muted-foreground hover:text-foreground font-mono cursor-pointer"
        title="点击复制证书指纹"
      >
        指纹 {fingerprint.slice(0, 12)}
        {#if copiedKey === 'fp'}<Check size={11} class="text-success" />{:else}<Copy size={11} />{/if}
      </button>
    {/if}
  </div>

  <!-- Feedback Alerts -->
  {#if errMsg}
    <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3.5 py-2 text-xs text-destructive flex items-center justify-between">
      <span>{errMsg}</span>
      <button type="button" onclick={() => (errMsg = '')} class="cursor-pointer opacity-70 hover:opacity-100">✕</button>
    </div>
  {/if}
  {#if okMsg}
    <div class="rounded-md bg-emerald-500/10 border border-emerald-500/20 px-3.5 py-2 text-xs text-success flex items-center justify-between">
      <span>{okMsg}</span>
      <button type="button" onclick={() => (okMsg = '')} class="cursor-pointer opacity-70 hover:opacity-100">✕</button>
    </div>
  {/if}

  <!-- Incoming Pending Requests with Live 60s Countdown -->
  {#if pending.length > 0}
    <div class="space-y-2">
      {#each pending as req (req.id)}
        {@const remain = Math.max(0, 60 - (nowSec - req.created_at))}
        <div class="rounded-[var(--radius)] border border-info/40 bg-blue-500/5 p-4 flex flex-wrap items-center justify-between gap-3 text-xs">
          <div class="space-y-1">
            <div class="text-sm font-medium text-foreground flex items-center gap-2">
              <span>收到来自 <strong>{req.sender.alias || req.sender_ip}</strong> 的传输请求</span>
              <Badge variant="info">剩余 {remain}s</Badge>
            </div>
            <div class="text-muted-foreground">
              {req.files.length} 个文件：{req.files.map((f) => `${f.fileName} (${formatBytes(f.size)})`).join('、')}
            </div>
          </div>
          <div class="flex items-center gap-2">
            <Button size="sm" variant="outline" onclick={() => respond(req.id, false)}><X size={13} /> 拒绝</Button>
            <Button size="sm" variant="primary" onclick={() => respond(req.id, true)}><Check size={13} /> 接收至收件箱</Button>
          </div>
        </div>
      {/each}
    </div>
  {/if}

  <!-- Active Real-time Transfers -->
  {#if activeTransfersList.length > 0}
    <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-2.5 text-xs">
      <div class="font-semibold">正在传输 ({activeTransfersList.length})</div>
      {#each activeTransfersList as t (t.id)}
        {@const pct = t.total > 0 ? Math.min(100, Math.round((t.loaded / t.total) * 100)) : 0}
        <div class="space-y-1">
          <div class="flex items-center justify-between">
            <span>{t.direction === 'receive' ? '接收' : '发送'} · <strong>{t.file}</strong> ({t.peer})</span>
            <span class="font-mono text-muted-foreground">{formatBytes(t.loaded)} / {formatBytes(t.total)} ({pct}%)</span>
          </div>
          <div class="h-1.5 rounded-full bg-muted overflow-hidden">
            <div class="h-full bg-info transition-all duration-150" style={`width:${pct}%`}></div>
          </div>
        </div>
      {/each}
    </div>
  {/if}

  <div class="grid grid-cols-1 lg:grid-cols-[1fr_300px] gap-5">
    <!-- Left Column: Discovered Devices + History -->
    <div class="space-y-4">
      <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3.5">
        <div class="flex items-center justify-between">
          <h2 class="text-sm font-semibold">局域网设备 ({peers.length})</h2>
          <span class="text-[11px] text-muted-foreground">每 25 秒自动发现</span>
        </div>

        {#if peers.length === 0}
          <div class="py-10 text-center text-xs text-muted-foreground space-y-1.5">
            <p class="text-foreground font-medium">暂未发现局域网设备</p>
            <p>请在手机或电脑打开官方 LocalSend App 并点击上方「扫描设备」。</p>
            <p>若路由器开启 AP 隔离或跨子网，可在下方直接输入对方设备 IP 配对。</p>
          </div>
        {:else}
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
            {#each peers as peer (peer.id)}
              <div class="rounded-lg border border-border p-3 flex items-center justify-between gap-2 hover:border-ring transition-colors">
                <div class="flex items-center gap-2.5 min-w-0">
                  {#if peer.device_type === 'mobile'}
                    <Smartphone size={18} class="text-info shrink-0" />
                  {:else}
                    <Laptop size={18} class="text-muted-foreground shrink-0" />
                  {/if}
                  <div class="min-w-0">
                    <div class="text-sm font-medium truncate">{peer.alias || '未命名设备'}</div>
                    <div class="text-[11px] text-muted-foreground font-mono truncate">
                      {peer.ip}:{peer.port} · {peer.device_model || peer.protocol.toUpperCase()}
                    </div>
                  </div>
                </div>
                <div class="flex items-center gap-1 shrink-0">
                  <Button size="sm" variant="primary" onclick={() => openSendModal(peer)}>
                    <Send size={12} /> 发送
                  </Button>
                  <button
                    type="button"
                    onclick={() => removePeer(peer)}
                    title="移除设备"
                    class="p-1.5 rounded hover:bg-accent text-muted-foreground hover:text-destructive cursor-pointer"
                  >
                    <Trash2 size={13} />
                  </button>
                </div>
              </div>
            {/each}
          </div>
        {/if}

        <!-- Manual Peer IP Fallback -->
        <form onsubmit={(e) => { e.preventDefault(); void addPeerManual(); }} class="flex items-center gap-2 pt-3 border-t border-border">
          <div class="flex-1 min-w-0">
            <Input bind:value={manualIP} placeholder="手动配对设备 IP（如 192.168.1.50）" class="text-xs h-8" />
          </div>
          <div class="w-24 shrink-0">
            <Input bind:value={manualPort} placeholder="53317" inputmode="numeric" class="text-xs h-8 font-mono text-center" />
          </div>
          <Button type="submit" size="sm" variant="secondary" class="shrink-0 whitespace-nowrap" disabled={addingPeer || !manualIP.trim()}>
            <Plus size={13} /> {addingPeer ? '连接中…' : '配对'}
          </Button>
        </form>
      </div>

      {#if logs.length > 0}
        <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-2 text-xs">
          <div class="flex items-center justify-between">
            <span class="font-semibold">最近传输记录</span>
            <button type="button" onclick={() => (logs = [])} class="text-muted-foreground hover:text-foreground cursor-pointer">清空</button>
          </div>
          <div class="divide-y divide-border/60">
            {#each logs as log}
              <div class="py-2 space-y-1">
                <div class="flex items-center justify-between gap-2">
                  <span class="text-foreground">{log.text}</span>
                  <span class="text-[11px] text-muted-foreground shrink-0">{formatRelativeTime(log.ts)}</span>
                </div>
                {#if log.preview}
                  <div class="flex items-center justify-between gap-2 rounded bg-muted/60 px-2.5 py-1.5 font-mono text-[11px]">
                    <span class="truncate">{log.preview}</span>
                    <button type="button" onclick={() => copyInfo(log.preview!, log.preview!)} class="shrink-0 underline cursor-pointer">
                      {copiedKey === log.preview ? '已复制 ✓' : '复制'}
                    </button>
                  </div>
                {/if}
              </div>
            {/each}
          </div>
        </div>
      {/if}
    </div>

    <!-- Right Column: Service Settings -->
    <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3 text-xs h-fit">
      <div class="font-semibold text-sm flex items-center gap-1.5"><Settings2 size={14} /> 服务设置</div>
      <label class="flex items-center justify-between cursor-pointer">
        <span>启用 LocalSend 服务</span>
        <input type="checkbox" bind:checked={form.enabled} disabled={!isAdmin} />
      </label>
      <div>
        <label class="block text-muted-foreground mb-1" for="ls-alias">本机显示名称</label>
        <Input id="ls-alias" bind:value={form.alias} disabled={!isAdmin} />
      </div>
      <div class="grid grid-cols-2 gap-2">
        <div>
          <label class="block text-muted-foreground mb-1" for="ls-port">监听端口</label>
          <Input id="ls-port" bind:value={form.port} inputmode="numeric" disabled={!isAdmin} />
        </div>
        <div>
          <label class="block text-muted-foreground mb-1" for="ls-pin">接收 PIN（可选）</label>
          <Input id="ls-pin" bind:value={form.pin} placeholder="留空免 PIN" disabled={!isAdmin} />
        </div>
      </div>
      <label class="flex items-center justify-between cursor-pointer">
        <span>自动接收（无需弹窗确认）</span>
        <input type="checkbox" bind:checked={form.auto_accept} disabled={!isAdmin} />
      </label>
      {#if settingsMsg}
        <div class="text-success font-medium">{settingsMsg}</div>
      {/if}
      {#if isAdmin}
        <Button size="sm" variant="primary" class="w-full" disabled={savingSettings} onclick={saveSettings}>
          {savingSettings ? '保存中…' : '保存并应用'}
        </Button>
      {:else}
        <div class="text-muted-foreground">仅管理员可修改服务设置</div>
      {/if}
    </div>
  </div>
  {/if}
</div>

<!-- Overhauled Send Modal (3 tabs: Storage File Picker / Direct Upload / Text) -->
<Modal bind:open={sendOpen} title={`发送到 ${targetPeer?.alias || ''}`} description={targetPeer ? `${targetPeer.ip}:${targetPeer.port}` : ''} maxWidth="max-w-lg">
  <div class="space-y-4 text-xs">
    <!-- Mode Tabs -->
    <div class="grid grid-cols-3 gap-1 rounded-[var(--radius)] bg-muted p-1">
      <button
        type="button"
        onclick={() => { sendTab = 'mount'; sendErr = ''; }}
        class={['flex items-center justify-center gap-1.5 py-1.5 rounded-md font-medium cursor-pointer', sendTab === 'mount' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground']}
      ><FolderOpen size={13} /> 存储文件</button>
      <button
        type="button"
        onclick={() => { sendTab = 'upload'; sendErr = ''; }}
        class={['flex items-center justify-center gap-1.5 py-1.5 rounded-md font-medium cursor-pointer', sendTab === 'upload' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground']}
      ><Upload size={13} /> 本地直发</button>
      <button
        type="button"
        onclick={() => { sendTab = 'text'; sendErr = ''; }}
        class={['flex items-center justify-center gap-1.5 py-1.5 rounded-md font-medium cursor-pointer', sendTab === 'text' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground']}
      ><MessageSquareText size={13} /> 纯文本</button>
    </div>

    {#if sendTab === 'mount'}
      <!-- Interactive Mount File Picker -->
      <div class="space-y-2">
        <div class="flex items-center gap-2">
          <select
            value={pickerMount}
            onchange={(e) => {
              pickerMount = (e.currentTarget as HTMLSelectElement).value;
              pickedPaths = new Set();
              void loadPickerDir(pickerMount, '');
            }}
            class="h-8 rounded-md border border-input bg-background px-2 text-xs"
          >
            {#each appStore.mounts as m}
              <option value={m.id}>{m.name} ({m.id})</option>
            {/each}
          </select>
          <div class="flex items-center gap-1 text-muted-foreground overflow-x-auto whitespace-nowrap min-w-0 flex-1">
            <button type="button" onclick={() => loadPickerDir(pickerMount, '')} class="hover:text-foreground cursor-pointer shrink-0">根目录</button>
            {#if pickerDir}
              {#each pickerDir.split('/') as seg, i}
                <ChevronRight size={12} class="shrink-0" />
                <button
                  type="button"
                  onclick={() => loadPickerDir(pickerMount, pickerDir.split('/').slice(0, i + 1).join('/'))}
                  class="hover:text-foreground shrink-0 cursor-pointer"
                >{seg}</button>
              {/each}
            {/if}
          </div>
          {#if pickedPaths.size > 0}
            <Badge variant="info">已选 {pickedPaths.size}</Badge>
          {/if}
        </div>

        <div class="rounded-lg border border-border max-h-56 overflow-y-auto divide-y divide-border/50">
          {#if pickerLoading}
            <div class="py-8 text-center text-muted-foreground">读取目录中…</div>
          {:else if pickerErr}
            <div class="py-8 px-3 text-center text-destructive">{pickerErr}</div>
          {:else if pickerEntries.length === 0}
            <div class="py-8 text-center text-muted-foreground">空目录</div>
          {:else}
            {#each pickerEntries as entry (entry.path)}
              {#if entry.is_dir}
                <button
                  type="button"
                  onclick={() => loadPickerDir(pickerMount, entry.path)}
                  class="w-full flex items-center justify-between gap-2 px-3 py-2 hover:bg-accent/60 text-left cursor-pointer"
                >
                  <span class="flex items-center gap-2 truncate"><FileIcon name={entry.name} isDir={true} size={15} /> {entry.name}</span>
                  <ChevronRight size={13} class="text-muted-foreground shrink-0" />
                </button>
              {:else}
                <label class="flex items-center justify-between gap-2 px-3 py-2 hover:bg-accent/60 cursor-pointer">
                  <span class="flex items-center gap-2 min-w-0">
                    <input
                      type="checkbox"
                      checked={pickedPaths.has(entry.path)}
                      onchange={() => togglePickedPath(entry.path)}
                    />
                    <FileIcon name={entry.name} mime={entry.mime} size={15} />
                    <span class="truncate">{entry.name}</span>
                  </span>
                  <span class="font-mono text-muted-foreground shrink-0">{formatBytes(entry.size)}</span>
                </label>
              {/if}
            {/each}
          {/if}
        </div>
      </div>
    {:else if sendTab === 'upload'}
      <div class="space-y-2">
        <label class="flex flex-col items-center justify-center rounded-lg border-2 border-dashed border-border p-6 text-center hover:border-ring cursor-pointer">
          <Upload size={20} class="text-muted-foreground mb-1.5" />
          <span class="font-medium text-foreground">点击选择本地文件直发到对方设备</span>
          <span class="text-muted-foreground mt-0.5">支持一次多选文件</span>
          <input
            type="file"
            multiple
            class="hidden"
            onchange={(e) => {
              const input = e.currentTarget as HTMLInputElement;
              const added = Array.from(input.files || []);
              if (added.length > 0) {
                localUploadFiles = [...localUploadFiles, ...added];
              }
              input.value = '';
            }}
          />
        </label>
        {#if localUploadFiles.length > 0}
          <div class="rounded border border-border divide-y divide-border/50 max-h-32 overflow-y-auto">
            {#each localUploadFiles as f, idx}
              <div class="flex items-center justify-between px-2.5 py-1.5">
                <span class="truncate">{f.name} ({formatBytes(f.size)})</span>
                <button type="button" onclick={() => (localUploadFiles = localUploadFiles.filter((_, i) => i !== idx))} class="text-muted-foreground hover:text-destructive cursor-pointer">✕</button>
              </div>
            {/each}
          </div>
        {/if}
      </div>
    {:else}
      <div>
        <textarea
          bind:value={sendTextContent}
          rows="4"
          placeholder="输入要发送到手机/电脑的文本、网址或代码片段…"
          class="w-full rounded-[var(--radius)] border border-input bg-background p-2.5 text-sm outline-none focus:ring-2 focus:ring-ring"
        ></textarea>
      </div>
    {/if}

    <div>
      <label class="block text-muted-foreground mb-1" for="send-pin">对方设备 PIN 码（如已设置）</label>
      <Input id="send-pin" bind:value={sendPIN} placeholder="未设置请留空" />
    </div>

    {#if sendErr}
      <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-2 text-destructive">{sendErr}</div>
    {/if}

    <div class="flex justify-end gap-2">
      <Button variant="ghost" onclick={() => (sendOpen = false)}>取消</Button>
      <Button variant="primary" disabled={sending} onclick={executeSend}>
        {sending ? '发送中…' : '立即发送'}
      </Button>
    </div>
  </div>
</Modal>
