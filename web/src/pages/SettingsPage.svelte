<script lang="ts">
  import { api, apiDelete, apiPatch, apiPost, apiPut } from '$lib/api';
  import { appStore } from '$lib/auth.svelte';
  import { copyToClipboard } from '$lib/clipboard';
  import { router } from '$lib/router.svelte';
  import { formatBytes, formatDateTime } from '$lib/format';
  import type { User } from '$lib/types';
  import Button from '$lib/ui/Button.svelte';
  import Input from '$lib/ui/Input.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import Modal from '$lib/ui/Modal.svelte';
  import { HardDrive, Users, Key, Shield, Activity, Plus, Trash2, Copy, Check, RefreshCw, Search, Image, Download, Upload, Bot, ExternalLink, Database } from '@lucide/svelte';

  type Tab = 'mounts' | 'users' | 'tokens' | 'policy' | 'metrics';
  const VALID_TABS: Tab[] = ['mounts', 'users', 'tokens', 'policy', 'metrics'];
  let isAdmin = $derived(appStore.user?.role === 'admin');
  let tab = $state<Tab>('tokens');
  let initializedAdminDefault = false;

  $effect(() => {
    const raw = router.query.get('tab') as Tab | null;
    const validTab = raw && VALID_TABS.includes(raw) ? raw : null;
    if (!isAdmin) {
      tab = 'tokens';
      return;
    }
    if (validTab) {
      initializedAdminDefault = true;
      tab = validTab;
    } else if (!initializedAdminDefault) {
      initializedAdminDefault = true;
      tab = 'mounts';
    }
  });

  // Tokens
  let tokens = $state<{ id: number; name: string; scopes: string; last_used?: number; created_at: number }[]>([]);
  let tokName = $state('');
  let tokScopes = $state('files:read files:write shares memos mcp');
  let newPlainToken = $state('');
  let copiedTok = $state(false);
  let copiedKey = $state('');
  let tokenErr = $state('');

  // PicGo / ShareX / Typora Image Bed Config & Test Upload
  interface ImageUploadResult {
    url: string;
    markdown: string;
    filename: string;
    mount_id: string;
    path: string;
    size: number;
    width: number;
    height: number;
  }
  let writableMounts = $derived(appStore.mounts.filter((m) => !m.read_only && (m.perm & 2) !== 0));
  let imgMount = $state('');
  let imgDir = $state('images/2026/01');
  let imgMaxWidth = $state('');
  let imgStripExif = $state(true);
  let imgToken = $state('');
  let testUploading = $state(false);
  let testUploadErr = $state('');
  let testUploadRes = $state<ImageUploadResult | null>(null);

  $effect(() => {
    const list = writableMounts;
    if (list.length > 0 && !list.some((m) => m.id === imgMount)) {
      imgMount = list[0].id;
    } else if (!imgMount && appStore.mounts.length > 0) {
      imgMount = appStore.mounts[0].id;
    }
  });

  const MCP_TOOLS: { name: string; desc: string }[] = [
    { name: 'list_files', desc: '列出存储挂载或目录文件' },
    { name: 'read_text_file', desc: '读取 UTF-8 文本文件' },
    { name: 'search_files', desc: '全盘 FTS5 / 目录检索文件' },
    { name: 'get_direct_link', desc: '生成或复用直链 /r/...' },
    { name: 'search_memos', desc: '检索闪念笔记' },
    { name: 'create_memo', desc: '创建 Markdown 笔记' },
    { name: 'list_memo_tags', desc: '列出全部 #标签计数' },
    { name: 'list_stars', desc: '列出收藏文件与分组' },
    { name: 'list_inbox', desc: '查看统一收件箱投递' },
    { name: 'share_text', desc: '创建文本取件码分享' },
    { name: 'share_file', desc: '创建文件/目录分享' },
  ];

  let picgoConfigJson = $derived.by(() => {
    const origin = typeof window !== 'undefined' ? window.location.origin : '';
    const tokenVal = imgToken.trim() || 'cby_YOUR_TOKEN';
    const customBody: Record<string, string | boolean | number> = {
      mount_id: imgMount || 'home',
      dir: imgDir.trim() || 'images/2026/01',
      strip_exif: imgStripExif,
    };
    if (imgMaxWidth) customBody.max_width = Number(imgMaxWidth);
    return JSON.stringify(
      {
        url: `${origin}/api/upload/image`,
        paramName: 'file',
        jsonPath: 'url',
        customHeader: {
          Authorization: `Bearer ${tokenVal}`,
        },
        customBody,
      },
      null,
      2,
    );
  });

  let sharexConfigJson = $derived.by(() => {
    const origin = typeof window !== 'undefined' ? window.location.origin : '';
    const tokenVal = imgToken.trim() || 'cby_YOUR_TOKEN';
    const args: Record<string, string> = {
      mount_id: imgMount || 'home',
      dir: imgDir.trim() || 'images/2026/01',
      strip_exif: imgStripExif ? 'true' : 'false',
    };
    if (imgMaxWidth) args.max_width = imgMaxWidth;
    return JSON.stringify(
      {
        Version: '15.0.0',
        Name: 'Cubby Image Bed',
        DestinationType: 'ImageUploader',
        RequestMethod: 'POST',
        RequestURL: `${origin}/api/upload/image`,
        Headers: {
          Authorization: `Bearer ${tokenVal}`,
        },
        Body: 'MultipartFormData',
        FileFormName: 'file',
        Arguments: args,
        URL: '{json:url}',
      },
      null,
      2,
    );
  });

  // Admin Mounts
  function emptyMountForm() {
    return {
      id: '', name: '', driver: 'local', read_only: false, direct: false,
      path: '', endpoint: '', region: 'auto', bucket: '', access_key: '', secret_key: '', prefix: '', url: '', user: '', pass: '',
    };
  }
  let adminMounts = $state<any[]>([]);
  let mountModalOpen = $state(false);
  let mForm = $state(emptyMountForm());
  let testMsg = $state('');
  let testErr = $state(false);
  let mountErr = $state('');
  let mountsPageErr = $state('');
  let corsInfo = $state<{ ok: boolean; detail: string; sample: string } | null>(null);

  // Admin Users & ACL
  let users = $state<User[]>([]);
  let acls = $state<{ id: number; user_id: number | null; username: string; mount_id: string; path_prefix: string; perm: number }[]>([]);
  let newUser = $state({ username: '', password: '', role: 'user' });
  let newACL = $state({ user_id: '', mount_id: '', path_prefix: '/', perm: '1' });
  let userErr = $state('');
  let aclErr = $state('');

  // Policy (Guest & OIDC) — pre-populated so Svelte 5 bind:value never receives undefined
  let settingsMap = $state<Record<string, string>>({
    'guest.upload_enabled': 'false',
    'guest.max_file_size': '104857600',
    'guest.max_expire_seconds': '86400',
    'guest.quota': '2147483648',
    'oidc.enabled': 'false',
    'oidc.issuer': '',
    'oidc.client_id': '',
    'oidc.client_secret': '',
    'oidc.redirect_url': '',
    'oidc.auto_register': 'false',
    'oidc.display_name': 'OIDC',
  });
  let policySaved = $state(false);
  let policyErr = $state('');

  // Metrics, Full-Disk FTS5 Index & Audit
  let metrics = $state<any>(null);
  let indexStats = $state<{ total_entries: number; last_indexed: number; indexing: boolean } | null>(null);
  let reindexing = $state(false);
  let indexMsg = $state('');
  let indexErr = $state('');
  let audits = $state<any[]>([]);
  let auditAction = $state('');
  let auditQuery = $state('');
  let auditCursor = $state(0);
  let auditHasMore = $state(false);
  let auditLoadingMore = $state(false);
  let tabErr = $state('');

  async function loadAudit(append = false) {
    if (append) auditLoadingMore = true;
    try {
      const q = new URLSearchParams({ limit: '50' });
      if (append && auditCursor > 0) q.set('before_id', String(auditCursor));
      if (auditAction) q.set('action', auditAction);
      if (auditQuery.trim()) q.set('q', auditQuery.trim());
      const ar = await api<{ audit: any[]; next_cursor?: number; has_more?: boolean }>(`/api/admin/audit?${q}`);
      const list = ar.audit || [];
      audits = append ? [...audits, ...list] : list;
      auditCursor = ar.next_cursor || 0;
      auditHasMore = !!ar.has_more;
    } catch (e) {
      tabErr = e instanceof Error ? e.message : '加载审计日志失败';
    } finally {
      auditLoadingMore = false;
    }
  }

  async function loadTab(t: Tab) {
    tabErr = '';
    try {
      if (t === 'tokens') {
        const r = await api<{ tokens: any[] }>('/api/me/tokens');
        tokens = r.tokens || [];
      } else if (t === 'mounts' && isAdmin) {
        const r = await api<{ mounts: any[] }>('/api/admin/mounts');
        adminMounts = r.mounts || [];
      } else if (t === 'users' && isAdmin) {
        const [ur, ar] = await Promise.all([
          api<{ users: User[] }>('/api/admin/users'),
          api<{ rules: any[] }>('/api/admin/acl'),
        ]);
        users = ur.users || [];
        acls = ar.rules || [];
      } else if (t === 'policy' && isAdmin) {
        const r = await api<{ guest: any; settings: Record<string, string> }>('/api/admin/settings');
        settingsMap = {
          'guest.upload_enabled': String(r.guest?.upload_enabled ?? false),
          'guest.max_file_size': String(r.guest?.max_file_size ?? 104857600),
          'guest.max_expire_seconds': String(r.guest?.max_expire_seconds ?? 86400),
          'guest.quota': String(r.guest?.quota ?? 2147483648),
          'oidc.enabled': 'false',
          'oidc.issuer': '',
          'oidc.client_id': '',
          'oidc.client_secret': '',
          'oidc.redirect_url': '',
          'oidc.auto_register': 'false',
          'oidc.display_name': 'OIDC',
          ...(r.settings || {}),
        };
      } else if (t === 'metrics' && isAdmin) {
        const [mr, ir] = await Promise.all([
          api<any>('/api/admin/metrics'),
          api<{ total_entries: number; last_indexed: number; indexing: boolean }>('/api/index/stats').catch(() => null),
          loadAudit(false),
        ]);
        metrics = mr;
        if (ir) indexStats = ir;
      }
    } catch (e) {
      tabErr = e instanceof Error ? e.message : '加载配置数据失败';
    }
  }

  $effect(() => {
    void loadTab(tab);
  });

  // Poll index stats gently while background reindexing is active on the metrics tab
  $effect(() => {
    if (tab !== 'metrics' || !isAdmin || !indexStats?.indexing) return;
    const timer = setInterval(async () => {
      try {
        indexStats = await api<{ total_entries: number; last_indexed: number; indexing: boolean }>('/api/index/stats');
      } catch {}
    }, 2500);
    return () => clearInterval(timer);
  });

  async function copySettingVal(key: string, val: string) {
    if (await copyToClipboard(val)) {
      copiedKey = key;
      setTimeout(() => (copiedKey = ''), 1600);
    }
  }

  function downloadShareXConfig() {
    const blob = new Blob([sharexConfigJson], { type: 'application/json;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = 'cubby-image-bed.sxcu';
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(url);
  }

  async function handleTestImageUpload(e: Event) {
    const input = e.currentTarget as HTMLInputElement;
    const file = input.files?.[0];
    input.value = '';
    if (!file) return;
    testUploading = true;
    testUploadErr = '';
    try {
      const fd = new FormData();
      if (imgMount) fd.append('mount_id', imgMount);
      if (imgDir.trim()) fd.append('dir', imgDir.trim());
      fd.append('strip_exif', imgStripExif ? 'true' : 'false');
      if (imgMaxWidth) fd.append('max_width', imgMaxWidth);
      fd.append('file', file);
      const res = await fetch('/api/upload/image', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'X-Cubby': '1' },
        body: fd,
      });
      if (!res.ok) {
        let msg = `上传失败 (${res.status})`;
        const raw = await res.text().catch(() => '');
        if (raw) {
          try {
            const j = JSON.parse(raw);
            if (j?.error) msg = j.error;
          } catch {
            msg = raw.slice(0, 200);
          }
        }
        throw new Error(msg);
      }
      testUploadRes = (await res.json()) as ImageUploadResult;
    } catch (err) {
      testUploadErr = err instanceof Error ? err.message : '测试图片上传失败';
    } finally {
      testUploading = false;
    }
  }

  async function triggerReindex() {
    if (!isAdmin || reindexing) return;
    reindexing = true;
    indexErr = '';
    indexMsg = '';
    try {
      await apiPost('/api/index/reindex');
      indexMsg = '已触发全盘索引重建，正在后台扫描…';
      const st = await api<{ total_entries: number; last_indexed: number; indexing: boolean }>('/api/index/stats').catch(() => null);
      if (st) indexStats = st;
      else if (indexStats) indexStats = { ...indexStats, indexing: true };
      setTimeout(() => (indexMsg = ''), 3000);
    } catch (e) {
      indexErr = e instanceof Error ? e.message : '触发重建索引失败';
    } finally {
      reindexing = false;
    }
  }

  async function createToken() {
    if (!tokName.trim()) return;
    tokenErr = '';
    try {
      const res = await apiPost<{ token: string }>('/api/me/tokens', {
        name: tokName.trim(),
        scopes: tokScopes.trim().split(/\s+/).filter(Boolean),
      });
      newPlainToken = res.token;
      if (res.token) imgToken = res.token;
      tokName = '';
      await loadTab('tokens');
    } catch (e) {
      tokenErr = e instanceof Error ? e.message : '生成 Token 失败';
    }
  }

  async function deleteToken(id: number) {
    tokenErr = '';
    try {
      await apiDelete(`/api/me/tokens/${id}`);
      await loadTab('tokens');
    } catch (e) {
      tokenErr = e instanceof Error ? e.message : '删除 Token 失败';
    }
  }

  function openAddMountModal() {
    mForm = emptyMountForm();
    testMsg = '';
    testErr = false;
    mountErr = '';
    mountModalOpen = true;
  }

  function buildMountConfig(): Record<string, string> {
    if (mForm.driver === 'local') return { path: mForm.path };
    if (mForm.driver === 's3') {
      return {
        endpoint: mForm.endpoint, region: mForm.region, bucket: mForm.bucket,
        access_key: mForm.access_key, secret_key: mForm.secret_key, prefix: mForm.prefix,
      };
    }
    return { url: mForm.url, user: mForm.user, pass: mForm.pass, prefix: mForm.prefix };
  }

  async function testMount() {
    testMsg = '测试连接中…';
    testErr = false;
    mountErr = '';
    try {
      const r = await apiPost<{ ok: boolean; error?: string }>('/api/admin/mounts/test', {
        driver: mForm.driver, direct: mForm.direct, config: buildMountConfig(),
      });
      if (r.ok) {
        testMsg = '连接成功 ✓';
        testErr = false;
      } else {
        testMsg = `失败：${r.error || '未知错误'}`;
        testErr = true;
      }
    } catch (e) {
      testMsg = `失败：${e instanceof Error ? e.message : '连接测试请求失败'}`;
      testErr = true;
    }
  }

  async function saveMount() {
    mountErr = '';
    if (!mForm.id.trim()) {
      mountErr = '请输入挂载 ID';
      return;
    }
    try {
      await apiPost('/api/admin/mounts', {
        id: mForm.id.trim(),
        name: mForm.name.trim() || mForm.id.trim(),
        driver: mForm.driver,
        read_only: mForm.read_only,
        direct: mForm.direct,
        config: buildMountConfig(),
      });
      mountModalOpen = false;
      mForm = emptyMountForm();
      await Promise.all([loadTab('mounts'), appStore.refreshMounts()]);
    } catch (e) {
      mountErr = e instanceof Error ? e.message : '保存挂载失败';
    }
  }

  async function checkCORS(id: string) {
    mountsPageErr = '';
    try {
      corsInfo = await apiPost<{ ok: boolean; detail: string; sample: string }>(`/api/admin/mounts/${encodeURIComponent(id)}/cors`);
    } catch (e) {
      mountsPageErr = e instanceof Error ? e.message : 'CORS 检查失败';
    }
  }

  async function deleteMount(id: string) {
    if (!confirm(`确定删除挂载 ${id} 吗？`)) return;
    mountsPageErr = '';
    try {
      await apiDelete(`/api/admin/mounts/${encodeURIComponent(id)}`);
      await Promise.all([loadTab('mounts'), appStore.refreshMounts()]);
    } catch (e) {
      mountsPageErr = e instanceof Error ? e.message : '删除挂载失败';
    }
  }

  async function createUser() {
    if (!newUser.username.trim() || !newUser.password) return;
    userErr = '';
    try {
      await apiPost('/api/admin/users', { ...newUser, username: newUser.username.trim() });
      newUser = { username: '', password: '', role: 'user' };
      await loadTab('users');
    } catch (e) {
      userErr = e instanceof Error ? e.message : '创建用户失败';
    }
  }

  async function toggleUserDisabled(u: User) {
    userErr = '';
    try {
      await apiPatch(`/api/admin/users/${u.id}`, { disabled: !u.disabled });
      await loadTab('users');
    } catch (e) {
      userErr = e instanceof Error ? e.message : '更新用户状态失败';
    }
  }

  async function deleteUser(u: User) {
    if (!confirm(`确定删除用户「${u.username}」吗？此操作不可恢复。`)) return;
    userErr = '';
    try {
      await apiDelete(`/api/admin/users/${u.id}`);
      await loadTab('users');
    } catch (e) {
      userErr = e instanceof Error ? e.message : '删除用户失败';
    }
  }

  async function createACL() {
    aclErr = '';
    try {
      await apiPost('/api/admin/acl', {
        user_id: newACL.user_id ? Number(newACL.user_id) : null,
        mount_id: newACL.mount_id || appStore.mounts[0]?.id || 'home',
        path_prefix: newACL.path_prefix || '/',
        perm: Number(newACL.perm) || 1,
      });
      await loadTab('users');
    } catch (e) {
      aclErr = e instanceof Error ? e.message : '创建 ACL 规则失败';
    }
  }

  async function deleteACL(id: number) {
    aclErr = '';
    try {
      await apiDelete(`/api/admin/acl/${id}`);
      await loadTab('users');
    } catch (e) {
      aclErr = e instanceof Error ? e.message : '删除 ACL 规则失败';
    }
  }

  async function savePolicy() {
    policyErr = '';
    policySaved = false;
    try {
      await apiPut('/api/admin/settings', settingsMap);
      policySaved = true;
      await appStore.bootstrap();
      setTimeout(() => (policySaved = false), 2000);
    } catch (e) {
      policyErr = e instanceof Error ? e.message : '保存全局设置失败';
    }
  }
</script>

<div class="flex-1 overflow-auto p-6 max-w-5xl mx-auto w-full space-y-5">
  <div>
    <h1 class="text-base font-semibold">设置与系统管理</h1>
    <p class="text-xs text-muted-foreground mt-0.5">管理多存储连接、路径级 ACL、API Token、访客策略、OIDC 与实时资源监控</p>
  </div>

  <!-- Tabs -->
  <div class="flex flex-wrap gap-1 rounded-[var(--radius)] bg-muted p-1 text-xs w-fit">
    {#if isAdmin}
      <button type="button" onclick={() => (tab = 'mounts')} class={['flex items-center gap-1.5 px-3 py-1.5 rounded-md font-medium cursor-pointer', tab === 'mounts' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground']}>
        <HardDrive size={13} /> 存储挂载
      </button>
      <button type="button" onclick={() => (tab = 'users')} class={['flex items-center gap-1.5 px-3 py-1.5 rounded-md font-medium cursor-pointer', tab === 'users' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground']}>
        <Users size={13} /> 用户与 ACL
      </button>
    {/if}
    <button type="button" onclick={() => (tab = 'tokens')} class={['flex items-center gap-1.5 px-3 py-1.5 rounded-md font-medium cursor-pointer', tab === 'tokens' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground']}>
      <Key size={13} /> API Token / MCP
    </button>
    {#if isAdmin}
      <button type="button" onclick={() => (tab = 'policy')} class={['flex items-center gap-1.5 px-3 py-1.5 rounded-md font-medium cursor-pointer', tab === 'policy' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground']}>
        <Shield size={13} /> 访客与 OIDC
      </button>
      <button type="button" onclick={() => (tab = 'metrics')} class={['flex items-center gap-1.5 px-3 py-1.5 rounded-md font-medium cursor-pointer', tab === 'metrics' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground']}>
        <Activity size={13} /> 监控与审计
      </button>
    {/if}
  </div>

  {#if tabErr}
    <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3.5 py-2 text-xs text-destructive flex items-center justify-between gap-2">
      <span>{tabErr}</span>
      <button type="button" onclick={() => (tabErr = '')} class="cursor-pointer opacity-70 hover:opacity-100">✕</button>
    </div>
  {/if}

  <!-- TAB: Mounts -->
  {#if tab === 'mounts' && isAdmin}
    <div class="space-y-4">
      <div class="flex justify-between items-center gap-3">
        <span class="text-xs text-muted-foreground">支持本地目录、S3 兼容对象存储（AWS/R2/MinIO/OSS/COS/B2）与上游 WebDAV；环境变量 STORAGE_N_* 挂载标记为 env 且只读配置。</span>
        <Button size="sm" variant="primary" onclick={openAddMountModal}>
          <Plus size={13} /> 添加挂载
        </Button>
      </div>

      {#if mountsPageErr}
        <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-2 text-xs text-destructive flex items-center justify-between gap-2">
          <span>{mountsPageErr}</span>
          <button type="button" onclick={() => (mountsPageErr = '')} class="cursor-pointer opacity-70 hover:opacity-100">✕</button>
        </div>
      {/if}

      <div class="rounded-[var(--radius)] border border-border bg-card divide-y divide-border/60 text-xs">
        {#each adminMounts as m}
          <div class="flex flex-wrap items-center justify-between gap-3 px-4 py-3">
            <div class="space-y-1">
              <div class="flex items-center gap-2">
                <span class="text-sm font-medium">{m.name}</span>
                <Badge variant="outline">{m.driver}</Badge>
                <Badge variant="default">{m.id}</Badge>
                {#if m.source === 'env'}<Badge variant="info">env</Badge>{/if}
                {#if m.source === 'cli'}<Badge variant="info">cli</Badge>{/if}
                {#if m.read_only}<Badge variant="warning">只读</Badge>{/if}
                {#if m.direct}<Badge variant="success">预签名直传</Badge>{/if}
              </div>
              <div class="text-muted-foreground font-mono">
                {m.config?.path || m.config?.bucket || m.config?.url || ''}
              </div>
            </div>
            <div class="flex items-center gap-1.5">
              {#if m.driver === 's3'}
                <Button size="sm" variant="outline" onclick={() => checkCORS(m.id)}>CORS 自检</Button>
              {/if}
              {#if m.source === 'db'}
                <Button size="icon" variant="ghost" onclick={() => deleteMount(m.id)} class="hover:text-destructive"><Trash2 size={14} /></Button>
              {/if}
            </div>
          </div>
        {/each}
      </div>

      {#if corsInfo}
        <div class="rounded-[var(--radius)] border border-border bg-card p-4 text-xs space-y-2">
          <div class="font-semibold">{corsInfo.ok ? 'S3 CORS 检查通过 ✓' : 'S3 CORS 检查提示'}</div>
          <p class="text-muted-foreground">{corsInfo.detail}</p>
          <div class="text-muted-foreground">推荐桶 CORS JSON 示例：</div>
          <pre class="rounded bg-muted p-2.5 overflow-x-auto font-mono text-[11px]">{corsInfo.sample}</pre>
        </div>
      {/if}
    </div>

  <!-- TAB: Users & ACL -->
  {:else if tab === 'users' && isAdmin}
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-5 text-xs">
      <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3">
        <div class="text-sm font-semibold">用户账号</div>
        <div class="divide-y divide-border/60">
          {#each users as u}
            <div class="flex items-center justify-between py-2">
              <div>
                <span class="font-medium text-sm">{u.username}</span>
                <Badge variant={u.role === 'admin' ? 'info' : 'outline'} class="ml-2">{u.role}</Badge>
                {#if u.disabled}<Badge variant="destructive" class="ml-1">已禁用</Badge>{/if}
              </div>
              {#if u.id !== appStore.user?.id}
                <div class="flex items-center gap-1">
                  <Button size="sm" variant="ghost" onclick={() => void toggleUserDisabled(u)}>
                    {u.disabled ? '启用' : '禁用'}
                  </Button>
                  <Button size="icon" variant="ghost" onclick={() => void deleteUser(u)} class="hover:text-destructive" title="删除用户">
                    <Trash2 size={13} />
                  </Button>
                </div>
              {/if}
            </div>
          {/each}
        </div>
        {#if userErr}
          <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-1.5 text-destructive">{userErr}</div>
        {/if}
        <form onsubmit={(e) => { e.preventDefault(); void createUser(); }} class="pt-3 border-t border-border grid grid-cols-3 gap-2">
          <Input bind:value={newUser.username} placeholder="用户名" />
          <Input type="password" bind:value={newUser.password} placeholder="初始密码" />
          <div class="flex gap-1">
            <select bind:value={newUser.role} class="h-8.5 rounded-md border border-input bg-background px-1.5 text-xs">
              <option value="user">user</option>
              <option value="admin">admin</option>
            </select>
            <Button type="submit" size="sm" variant="primary">添加</Button>
          </div>
        </form>
      </div>

      <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3">
        <div class="text-sm font-semibold">路径级 ACL 规则（最长前缀匹配）</div>
        <div class="divide-y divide-border/60">
          {#each acls as r}
            <div class="flex items-center justify-between py-2">
              <div class="font-mono">
                <Badge variant="outline">{r.username || '匿名'}</Badge>
                <span class="ml-1.5">{r.mount_id}:{r.path_prefix}</span>
                <Badge variant="default" class="ml-1.5">perm={r.perm}</Badge>
              </div>
              <Button size="icon" variant="ghost" onclick={() => void deleteACL(r.id)}>
                <Trash2 size={13} />
              </Button>
            </div>
          {/each}
        </div>
        {#if aclErr}
          <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-1.5 text-destructive">{aclErr}</div>
        {/if}
        <form onsubmit={(e) => { e.preventDefault(); void createACL(); }} class="pt-3 border-t border-border grid grid-cols-2 gap-2">
          <select bind:value={newACL.user_id} class="h-8.5 rounded-md border border-input bg-background px-2 text-xs">
            <option value="">匿名访客</option>
            {#each users as u}<option value={String(u.id)}>{u.username}</option>{/each}
          </select>
          <select bind:value={newACL.mount_id} class="h-8.5 rounded-md border border-input bg-background px-2 text-xs">
            {#each appStore.mounts as m}<option value={m.id}>{m.id}</option>{/each}
          </select>
          <Input bind:value={newACL.path_prefix} placeholder="/public" />
          <div class="flex gap-1">
            <select bind:value={newACL.perm} class="h-8.5 flex-1 rounded-md border border-input bg-background px-2 text-xs">
              <option value="1">只读 (1)</option>
              <option value="3">读写 (3)</option>
              <option value="15">全部 (15)</option>
            </select>
            <Button type="submit" size="sm" variant="primary">添加</Button>
          </div>
        </form>
      </div>
    </div>

  <!-- TAB: API Tokens & WebDAV / MCP -->
  {:else if tab === 'tokens'}
    <div class="space-y-4 text-xs">
      <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3">
        <div class="text-sm font-semibold">API Token（用于 curl、WebDAV 与 AI MCP 客户端）</div>
        <form onsubmit={(e) => { e.preventDefault(); void createToken(); }} class="grid grid-cols-1 sm:grid-cols-[180px_1fr_auto] gap-2">
          <Input bind:value={tokName} placeholder="备注名（如 Claude MCP）" required />
          <Input bind:value={tokScopes} placeholder="files:read files:write shares memos mcp" />
          <Button type="submit" variant="primary" size="sm">生成 Token</Button>
        </form>

        {#if tokenErr}
          <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-1.5 text-destructive">{tokenErr}</div>
        {/if}

        {#if newPlainToken}
          <div class="rounded-md border border-emerald-500/30 bg-emerald-500/10 p-3 space-y-1.5">
            <div class="font-semibold text-success">新 Token 仅显示一次，请立即保存：</div>
            <div class="flex items-center gap-2">
              <code class="flex-1 font-mono break-all select-all">{newPlainToken}</code>
              <Button size="sm" variant="primary" onclick={async () => { if (await copyToClipboard(newPlainToken)) { copiedTok = true; setTimeout(() => (copiedTok = false), 1500); } }}>
                {#if copiedTok}<Check size={12} /> 已复制{:else}<Copy size={12} /> 复制{/if}
              </Button>
            </div>
          </div>
        {/if}

        <div class="divide-y divide-border/60">
          {#each tokens as t}
            <div class="flex items-center justify-between py-2.5">
              <div>
                <div class="font-medium text-sm">{t.name}</div>
                <div class="text-muted-foreground font-mono">{t.scopes}</div>
              </div>
              <Button size="icon" variant="ghost" onclick={() => deleteToken(t.id)} class="hover:text-destructive"><Trash2 size={14} /></Button>
            </div>
          {/each}
        </div>
      </div>

      <!-- Card: PicGo / ShareX / Typora One-Click Image Bed Config -->
      <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-4">
        <div class="flex flex-wrap items-start justify-between gap-2">
          <div>
            <div class="text-sm font-semibold flex items-center gap-1.5">
              <Image size={15} class="text-info" />
              PicGo / ShareX / Typora 一键图床配置
            </div>
            <p class="text-muted-foreground mt-0.5">
              上传图片至任意可写挂载并自动签发可撤销直链 <code class="font-mono">/r/&#123;token&#125;/&#123;filename&#125;</code>（支持 EXIF/GPS 清理与等比缩放）
            </p>
          </div>
          <label
            class={[
              'inline-flex h-7 items-center gap-1.5 rounded-[calc(var(--radius)-2px)] bg-primary px-2.5 text-xs font-medium text-primary-foreground hover:opacity-90 cursor-pointer shrink-0',
              testUploading ? 'opacity-60 pointer-events-none' : '',
            ]}
          >
            <Upload size={12} />
            {testUploading ? '上传测试中…' : '立即上传测试图片'}
            <input
              type="file"
              accept="image/png,image/jpeg,image/webp,image/gif"
              class="hidden"
              disabled={testUploading}
              onchange={handleTestImageUpload}
            />
          </label>
        </div>

        <!-- Config Parameters -->
        <div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-2.5">
          <div>
            <label class="block text-muted-foreground mb-1" for="img-mount">目标挂载（可写）</label>
            <select
              id="img-mount"
              bind:value={imgMount}
              class="h-8.5 w-full rounded-[var(--radius)] border border-input bg-background px-2 text-xs"
            >
              {#if writableMounts.length === 0}
                <option value="">暂无可写挂载</option>
              {:else}
                {#each writableMounts as m}
                  <option value={m.id}>{m.name} ({m.id})</option>
                {/each}
              {/if}
            </select>
          </div>
          <div>
            <label class="block text-muted-foreground mb-1" for="img-dir">存储目录</label>
            <Input id="img-dir" bind:value={imgDir} placeholder="images/2026/01" class="text-xs font-mono" />
          </div>
          <div>
            <label class="block text-muted-foreground mb-1" for="img-maxw">最大宽度缩放</label>
            <select
              id="img-maxw"
              bind:value={imgMaxWidth}
              class="h-8.5 w-full rounded-[var(--radius)] border border-input bg-background px-2 text-xs"
            >
              <option value="">原图不缩放</option>
              <option value="1920">1920px</option>
              <option value="1280">1280px</option>
            </select>
          </div>
          <div>
            <label class="block text-muted-foreground mb-1" for="img-tok">API Token（用于生成配置）</label>
            <Input id="img-tok" bind:value={imgToken} placeholder="cby_YOUR_TOKEN" class="text-xs font-mono" />
          </div>
        </div>

        <label class="inline-flex items-center gap-2 cursor-pointer select-none">
          <input type="checkbox" bind:checked={imgStripExif} />
          <span>自动清除 GPS/EXIF 元数据（推荐开启，保护拍摄定位隐私）</span>
        </label>

        {#if testUploadErr}
          <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-2 text-destructive flex items-center justify-between gap-2">
            <span>{testUploadErr}</span>
            <button type="button" onclick={() => (testUploadErr = '')} class="cursor-pointer opacity-70 hover:opacity-100">✕</button>
          </div>
        {/if}

        {#if testUploadRes}
          <div class="rounded-lg border border-emerald-500/30 bg-emerald-500/5 p-3 flex flex-col sm:flex-row items-start sm:items-center gap-3">
            <img
              src={testUploadRes.url}
              alt={testUploadRes.filename}
              class="h-16 w-16 rounded-md border border-border object-cover bg-background shrink-0"
            />
            <div class="flex-1 min-w-0 space-y-1.5">
              <div class="flex flex-wrap items-center gap-2">
                <span class="font-medium text-success">测试上传成功 ✓</span>
                <span class="font-mono text-muted-foreground">
                  {testUploadRes.mount_id}:{testUploadRes.path} · {formatBytes(testUploadRes.size)}
                  {#if testUploadRes.width && testUploadRes.height} · {testUploadRes.width}×{testUploadRes.height}{/if}
                </span>
              </div>
              <div class="flex flex-wrap items-center gap-1.5">
                <code class="flex-1 min-w-0 truncate rounded bg-background border border-border px-2 py-1 font-mono text-[11px] select-all">
                  {testUploadRes.url}
                </code>
                <Button size="sm" variant="outline" onclick={() => copySettingVal('img-url', testUploadRes!.url)}>
                  {#if copiedKey === 'img-url'}<Check size={12} class="text-success" /> 已复制{:else}<Copy size={12} /> 复制直链{/if}
                </Button>
                <Button size="sm" variant="primary" onclick={() => copySettingVal('img-md', testUploadRes!.markdown)}>
                  {#if copiedKey === 'img-md'}<Check size={12} /> 已复制 Markdown{:else}<Copy size={12} /> 复制 Markdown{/if}
                </Button>
              </div>
            </div>
          </div>
        {/if}

        <!-- Generated Live JSON Configs: PicGo & ShareX -->
        <div class="grid grid-cols-1 lg:grid-cols-2 gap-3">
          <div class="rounded-lg border border-border bg-surface/40 p-3 space-y-2 flex flex-col">
            <div class="flex items-center justify-between gap-2">
              <div class="font-medium text-foreground">PicGo <span class="font-mono text-muted-foreground">(picgo-plugin-web-uploader)</span></div>
              <Button size="sm" variant="outline" onclick={() => copySettingVal('picgo', picgoConfigJson)}>
                {#if copiedKey === 'picgo'}<Check size={12} class="text-success" /> 已复制{:else}<Copy size={12} /> 一键复制{/if}
              </Button>
            </div>
            <pre class="flex-1 rounded bg-muted p-2.5 font-mono text-[11px] overflow-x-auto select-all">{picgoConfigJson}</pre>
          </div>

          <div class="rounded-lg border border-border bg-surface/40 p-3 space-y-2 flex flex-col">
            <div class="flex items-center justify-between gap-2">
              <div class="font-medium text-foreground">ShareX <span class="font-mono text-muted-foreground">(.sxcu 自定义上传器)</span></div>
              <div class="flex items-center gap-1.5">
                <Button size="sm" variant="outline" onclick={() => copySettingVal('sharex', sharexConfigJson)}>
                  {#if copiedKey === 'sharex'}<Check size={12} class="text-success" /> 已复制{:else}<Copy size={12} /> 一键复制{/if}
                </Button>
                <Button size="sm" variant="secondary" onclick={downloadShareXConfig}>
                  <Download size={12} /> 下载 .sxcu
                </Button>
              </div>
            </div>
            <pre class="flex-1 rounded bg-muted p-2.5 font-mono text-[11px] overflow-x-auto select-all">{sharexConfigJson}</pre>
          </div>
        </div>
      </div>

      <!-- Card: AI Agent Ecosystem (/llms.txt & MCP) -->
      <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3.5">
        <div>
          <div class="text-sm font-semibold flex items-center gap-1.5">
            <Bot size={15} class="text-info" />
            AI Agent 生态（/llms.txt &amp; MCP 增强）
          </div>
          <p class="text-muted-foreground mt-0.5">
            AI Agent 仅需 1 次 GET 请求读取 <code class="font-mono">/llms.txt</code> 即可发现全部公开笔记与直链脚本，或通过 Bearer Token 接入 Streamable HTTP MCP 服务端。
          </p>
        </div>

        <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div class="rounded-lg border border-border bg-surface/40 p-3 space-y-2">
            <div class="font-medium text-foreground">AI 公开索引（llms.txt）</div>
            <div class="flex items-center gap-1.5">
              <code class="flex-1 min-w-0 truncate rounded bg-background border border-border px-2 py-1 font-mono text-[11px] select-all">
                {window.location.origin}/llms.txt
              </code>
              <Button size="sm" variant="outline" onclick={() => copySettingVal('llms', `${window.location.origin}/llms.txt`)}>
                {#if copiedKey === 'llms'}<Check size={12} class="text-success" /> 已复制{:else}<Copy size={12} /> 复制{/if}
              </Button>
              <a
                href="/llms.txt"
                target="_blank"
                rel="noopener"
                class="inline-flex h-7 items-center gap-1 rounded-[calc(var(--radius)-2px)] border border-border bg-background px-2 text-xs hover:bg-accent shrink-0"
              >
                打开查看 <ExternalLink size={11} />
              </a>
            </div>
            <div class="text-[11px] text-muted-foreground">
              仅暴露「公开笔记 (.md)」与无口令有效文本直链，绝不泄露私密文件或目录结构。
            </div>
          </div>

          <div class="rounded-lg border border-border bg-surface/40 p-3 space-y-2">
            <div class="font-medium text-foreground">MCP Streamable HTTP 端点</div>
            <div class="flex items-center gap-1.5">
              <code class="flex-1 min-w-0 truncate rounded bg-background border border-border px-2 py-1 font-mono text-[11px] select-all">
                {window.location.origin}/mcp
              </code>
              <Button size="sm" variant="outline" onclick={() => copySettingVal('mcp', `${window.location.origin}/mcp`)}>
                {#if copiedKey === 'mcp'}<Check size={12} class="text-success" /> 已复制{:else}<Copy size={12} /> 复制{/if}
              </Button>
            </div>
            <div class="text-[11px] text-muted-foreground">
              Header：<code class="font-mono">Authorization: Bearer &lt;API_TOKEN&gt;</code>（需包含 <code class="font-mono">mcp</code> scope）
            </div>
          </div>
        </div>

        <div class="space-y-1.5">
          <div class="text-muted-foreground font-medium">已内置 MCP Tools ({MCP_TOOLS.length})</div>
          <div class="flex flex-wrap gap-1.5">
            {#each MCP_TOOLS as tool}
              <span
                title={tool.desc}
                class="inline-flex items-center rounded-md border border-border bg-muted/60 px-2 py-0.5 font-mono text-[11px] text-foreground"
              >
                {tool.name}
              </span>
            {/each}
          </div>
        </div>
      </div>

      <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-2">
        <div class="font-semibold text-sm">客户端接入示例</div>
        <pre class="rounded bg-muted p-3 font-mono text-[11px] overflow-x-auto"># WebDAV / curl 上传与流式打包下载
curl -T video.mp4 -u {appStore.user?.username}:cby_YOUR_TOKEN {window.location.origin}/dav/{appStore.mounts[0]?.id || 'home'}/video.mp4
curl -u {appStore.user?.username}:cby_YOUR_TOKEN "{window.location.origin}/dav/{appStore.mounts[0]?.id || 'home'}?zip" -o archive.zip

# MCP Streamable HTTP 端点
URL: {window.location.origin}/mcp
Authorization: Bearer cby_YOUR_TOKEN</pre>
      </div>
    </div>

  <!-- TAB: Guest Policy & OIDC -->
  {:else if tab === 'policy' && isAdmin}
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-5 text-xs">
      <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3">
        <div class="text-sm font-semibold">访客匿名寄件策略</div>
        <label class="flex items-center justify-between cursor-pointer">
          <span>开启匿名访客寄件（默认关闭；匿名取件始终可用）</span>
          <input
            type="checkbox"
            checked={settingsMap['guest.upload_enabled'] === 'true'}
            onchange={(e) => (settingsMap['guest.upload_enabled'] = String((e.currentTarget as HTMLInputElement).checked))}
          />
        </label>
        <div>
          <label class="block text-muted-foreground mb-1" for="g-maxf">单文件上限（字节，默认 104857600 = 100 MiB）</label>
          <Input id="g-maxf" bind:value={settingsMap['guest.max_file_size']} />
        </div>
        <div>
          <label class="block text-muted-foreground mb-1" for="g-exp">最长有效期（秒，默认 86400 = 24h）</label>
          <Input id="g-exp" bind:value={settingsMap['guest.max_expire_seconds']} />
        </div>
        <div>
          <label class="block text-muted-foreground mb-1" for="g-quota">匿名总配额（字节，默认 2147483648 = 2 GiB）</label>
          <Input id="g-quota" bind:value={settingsMap['guest.quota']} />
        </div>
      </div>

      <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3">
        <div class="text-sm font-semibold">OIDC 单点登录（兼容 Pocket ID / Authentik）</div>
        <label class="flex items-center justify-between cursor-pointer">
          <span>启用 OIDC 登录</span>
          <input
            type="checkbox"
            checked={settingsMap['oidc.enabled'] === 'true'}
            onchange={(e) => (settingsMap['oidc.enabled'] = String((e.currentTarget as HTMLInputElement).checked))}
          />
        </label>
        <Input bind:value={settingsMap['oidc.issuer']} placeholder="Issuer URL (https://id.example.com)" />
        <Input bind:value={settingsMap['oidc.client_id']} placeholder="Client ID" />
        <Input type="password" bind:value={settingsMap['oidc.client_secret']} placeholder="Client Secret" />
        <Input bind:value={settingsMap['oidc.redirect_url']} placeholder={`回调地址 (${window.location.origin}/api/auth/oidc/callback)`} />
        <label class="flex items-center justify-between cursor-pointer">
          <span>首次 OIDC 登录自动创建用户</span>
          <input
            type="checkbox"
            checked={settingsMap['oidc.auto_register'] === 'true'}
            onchange={(e) => (settingsMap['oidc.auto_register'] = String((e.currentTarget as HTMLInputElement).checked))}
          />
        </label>
      </div>
    </div>
    <div class="flex items-center gap-3">
      <Button variant="primary" size="sm" onclick={savePolicy}>保存全局设置</Button>
      {#if policySaved}<span class="text-xs text-success">已保存 ✓</span>{/if}
      {#if policyErr}<span class="text-xs text-destructive">{policyErr}</span>{/if}
    </div>

  <!-- TAB: Metrics & Audit -->
  {:else if tab === 'metrics' && isAdmin}
    <div class="space-y-4">
      <div class="flex justify-end">
        <Button size="sm" variant="outline" onclick={() => loadTab('metrics')}><RefreshCw size={13} /> 刷新指标</Button>
      </div>
      {#if metrics}
        <div class="grid grid-cols-2 sm:grid-cols-4 gap-3 text-xs">
          <div class="rounded-[var(--radius)] border border-border bg-card p-3.5">
            <div class="text-muted-foreground">进程 RSS 内存</div>
            <div class="text-xl font-mono font-semibold mt-1">{metrics.rss_bytes ? formatBytes(metrics.rss_bytes) : '—'}</div>
          </div>
          <div class="rounded-[var(--radius)] border border-border bg-card p-3.5">
            <div class="text-muted-foreground">Go 堆分配</div>
            <div class="text-xl font-mono font-semibold mt-1">{formatBytes(metrics.go_heap_alloc)}</div>
          </div>
          <div class="rounded-[var(--radius)] border border-border bg-card p-3.5">
            <div class="text-muted-foreground">Goroutines</div>
            <div class="text-xl font-mono font-semibold mt-1">{metrics.goroutines}</div>
          </div>
          <div class="rounded-[var(--radius)] border border-border bg-card p-3.5">
            <div class="text-muted-foreground">活跃传输 / SQLite 池</div>
            <div class="text-xl font-mono font-semibold mt-1">{metrics.active_uploads + metrics.active_downloads} · R{metrics.db_pool?.read_open}/W{metrics.db_pool?.write_open}</div>
          </div>
        </div>
      {/if}

      <!-- Full-Disk File Index (SQLite FTS5) Strip -->
      <div class="rounded-[var(--radius)] border border-border bg-card p-4 text-xs space-y-2">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div class="space-y-1">
            <div class="text-sm font-semibold flex items-center gap-2">
              <Database size={14} class="text-info" />
              全盘文件索引（SQLite FTS5）
              {#if indexStats}
                <Badge variant={indexStats.indexing ? 'info' : 'success'}>
                  {indexStats.indexing ? '索引中…' : '就绪'}
                </Badge>
              {/if}
            </div>
            <div class="text-muted-foreground flex flex-wrap items-center gap-3">
              <span>
                已索引：<strong class="font-mono text-foreground">{indexStats ? indexStats.total_entries.toLocaleString('zh-CN') : '—'}</strong> 条
              </span>
              <span>
                最近扫描时间：<strong class="font-mono text-foreground">{indexStats?.last_indexed ? formatDateTime(indexStats.last_indexed) : '尚未扫描'}</strong>
              </span>
            </div>
          </div>
          <Button
            size="sm"
            variant="outline"
            disabled={reindexing || !!indexStats?.indexing}
            onclick={() => void triggerReindex()}
          >
            <RefreshCw size={12} class={reindexing || indexStats?.indexing ? 'animate-spin' : ''} />
            {reindexing || indexStats?.indexing ? '索引中…' : '立即重建索引'}
          </Button>
        </div>
        {#if indexMsg}
          <div class="text-success">{indexMsg}</div>
        {/if}
        {#if indexErr}
          <div class="text-destructive">{indexErr}</div>
        {/if}
      </div>

      <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3 text-xs">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div>
            <div class="text-sm font-semibold">审计日志</div>
            <div class="text-[11px] text-muted-foreground">系统每日自动裁剪，最多保留近 90 天 / 10,000 条记录</div>
          </div>
          <form onsubmit={(e) => { e.preventDefault(); void loadAudit(false); }} class="flex flex-wrap items-center gap-1.5">
            <select
              aria-label="筛选操作类型"
              bind:value={auditAction}
              onchange={() => void loadAudit(false)}
              class="h-8 rounded-[var(--radius)] border border-input bg-background px-2 text-xs cursor-pointer"
            >
              <option value="">全部操作</option>
              <option value="auth.">登录与认证</option>
              <option value="share.">分享与直链</option>
              <option value="admin.">系统管理</option>
            </select>
            <div class="relative w-44">
              <Search size={12} class="absolute left-2.5 top-1/2 -translate-y-1/2 text-muted-foreground" />
              <Input bind:value={auditQuery} placeholder="搜索目标、IP、用户…" class="pl-7 h-8 text-xs" />
            </div>
            <Button type="submit" size="sm" variant="secondary">筛选</Button>
          </form>
        </div>
        <div class="overflow-x-auto">
          <table class="w-full text-left border-collapse">
            <thead>
              <tr class="border-b border-border text-muted-foreground">
                <th class="py-1.5 pr-3">时间</th>
                <th class="py-1.5 pr-3">用户</th>
                <th class="py-1.5 pr-3">IP</th>
                <th class="py-1.5 pr-3">动作</th>
                <th class="py-1.5">目标</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-border/50 font-mono">
              {#if audits.length === 0}
                <tr>
                  <td colspan="5" class="py-6 text-center text-muted-foreground font-sans">暂无匹配的审计日志</td>
                </tr>
              {:else}
                {#each audits as a (a.id)}
                  <tr>
                    <td class="py-1.5 pr-3 whitespace-nowrap text-muted-foreground">{formatDateTime(a.ts)}</td>
                    <td class="py-1.5 pr-3">{a.username || '匿名'}</td>
                    <td class="py-1.5 pr-3 text-muted-foreground">{a.ip}</td>
                    <td class="py-1.5 pr-3">{a.action}</td>
                    <td class="py-1.5 truncate max-w-xs">{a.target}</td>
                  </tr>
                {/each}
              {/if}
            </tbody>
          </table>
        </div>
        {#if auditHasMore}
          <div class="text-center pt-1">
            <Button size="sm" variant="outline" disabled={auditLoadingMore} onclick={() => void loadAudit(true)}>
              {auditLoadingMore ? '加载中…' : '加载更多日志'}
            </Button>
          </div>
        {/if}
      </div>
    </div>
  {/if}
</div>

<!-- Add Mount Modal -->
<Modal bind:open={mountModalOpen} title="添加存储挂载" maxWidth="max-w-lg">
  <div class="space-y-3 text-xs">
    <div class="grid grid-cols-3 gap-2">
      <div>
        <label class="block text-muted-foreground mb-1" for="m-id">挂载 ID</label>
        <Input id="m-id" bind:value={mForm.id} placeholder="如 r2-photos" />
      </div>
      <div>
        <label class="block text-muted-foreground mb-1" for="m-name">显示名称</label>
        <Input id="m-name" bind:value={mForm.name} placeholder="相册存储" />
      </div>
      <div>
        <label class="block text-muted-foreground mb-1" for="m-drv">类型</label>
        <select id="m-drv" bind:value={mForm.driver} class="h-8.5 w-full rounded-[var(--radius)] border border-input bg-background px-2 text-sm">
          <option value="local">本地目录</option>
          <option value="s3">S3 / R2 / MinIO / OSS</option>
          <option value="webdav">上游 WebDAV</option>
        </select>
      </div>
    </div>

    {#if mForm.driver === 'local'}
      <Input bind:value={mForm.path} placeholder="服务器绝对目录路径（如 /srv/photos）" />
    {:else if mForm.driver === 's3'}
      <div class="grid grid-cols-2 gap-2">
        <Input bind:value={mForm.endpoint} placeholder="Endpoint (https://...)" />
        <Input bind:value={mForm.region} placeholder="Region (auto / us-east-1)" />
        <Input bind:value={mForm.bucket} placeholder="Bucket 名称" />
        <Input bind:value={mForm.prefix} placeholder="子前缀（可选）" />
        <Input bind:value={mForm.access_key} placeholder="Access Key" />
        <Input type="password" bind:value={mForm.secret_key} placeholder="Secret Key" />
      </div>
      <label class="flex items-center gap-2 cursor-pointer">
        <input type="checkbox" bind:checked={mForm.direct} />
        <span>启用 S3 预签名 URL 直传与直下（失败自动回退服务端流式代理）</span>
      </label>
    {:else}
      <div class="grid grid-cols-2 gap-2">
        <Input bind:value={mForm.url} placeholder="WebDAV URL (https://...)" class="col-span-2" />
        <Input bind:value={mForm.user} placeholder="用户名" />
        <Input type="password" bind:value={mForm.pass} placeholder="密码" />
      </div>
    {/if}

    <label class="flex items-center gap-2 cursor-pointer">
      <input type="checkbox" bind:checked={mForm.read_only} />
      <span>以只读模式挂载</span>
    </label>

    {#if testMsg}
      <div class={testErr ? 'text-destructive' : testMsg.includes('成功') ? 'text-success' : 'text-info'}>{testMsg}</div>
    {/if}
    {#if mountErr}
      <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-1.5 text-destructive">{mountErr}</div>
    {/if}

    <div class="flex justify-between pt-2">
      <Button variant="outline" size="sm" onclick={testMount}>测试连接</Button>
      <div class="flex gap-2">
        <Button variant="ghost" size="sm" onclick={() => (mountModalOpen = false)}>取消</Button>
        <Button variant="primary" size="sm" onclick={saveMount}>保存挂载</Button>
      </div>
    </div>
  </div>
</Modal>
