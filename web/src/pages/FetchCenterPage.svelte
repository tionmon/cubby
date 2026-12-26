<script lang="ts">
  import { untrack } from 'svelte';
  import { api, apiDelete, apiPatch, apiPost } from '$lib/api';
  import { appStore } from '$lib/auth.svelte';
  import { copyToClipboard } from '$lib/clipboard';
  import { baseName, formatBytes, formatDateTime, formatRelativeTime, parentPath } from '$lib/format';
  import { router } from '$lib/router.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import Button from '$lib/ui/Button.svelte';
  import Input from '$lib/ui/Input.svelte';
  import Modal from '$lib/ui/Modal.svelte';
  import {
    CalendarClock,
    Check,
    CircleAlert,
    Clock,
    CloudDownload,
    Copy,
    FolderOpen,
    Globe,
    Hash,
    History,
    Network,
    Pencil,
    Play,
    Plus,
    RefreshCw,
    RotateCcw,
    Search,
    Trash2,
    X,
    Zap,
  } from '@lucide/svelte';

  interface FetchJob {
    id: number;
    user_id: number;
    name: string;
    url: string;
    mount_id: string;
    dir: string;
    filename: string;
    mode: 'once' | 'recurring';
    enabled: boolean;
    schedule_kind: 'interval' | 'cron';
    interval_sec: number;
    cron_expr: string;
    detect_mode: 'hash' | 'always';
    max_retries: number;
    retry_delay_sec: number;
    proxy_masked: string;
    has_proxy: boolean;
    last_status: string;
    last_error: string;
    last_sha256: string;
    last_size: number;
    last_path: string;
    last_run_at: number;
    next_run_at: number;
    run_count: number;
    fail_count: number;
    running: boolean;
    loaded: number;
    total: number;
    created_at: number;
    updated_at: number;
  }

  interface FetchRun {
    id: number;
    job_id?: number;
    user_id: number;
    url: string;
    mount_id: string;
    path: string;
    filename: string;
    status: 'running' | 'success' | 'unchanged' | 'error';
    attempts: number;
    size: number;
    sha256: string;
    error: string;
    loaded: number;
    total: number;
    started_at: number;
    finished_at: number;
  }

  interface JobsListResponse {
    jobs: FetchJob[];
    total: number;
    has_more: boolean;
    next_offset: number;
  }

  interface RunsListResponse {
    runs: FetchRun[];
    total: number;
    has_more: boolean;
    next_offset: number;
  }

  const RECURRING_PAGE_SIZE = 50;
  const ONCE_PAGE_SIZE = 30;
  const RUNS_PAGE_SIZE = 50;

  const INTERVAL_PRESETS: { label: string; sec: number }[] = [
    { label: '10分钟', sec: 600 },
    { label: '30分钟', sec: 1800 },
    { label: '1小时', sec: 3600 },
    { label: '6小时', sec: 21600 },
    { label: '24小时', sec: 86400 },
  ];

  const CRON_PRESETS: { label: string; expr: string }[] = [
    { label: '每 6 小时', expr: '0 */6 * * *' },
    { label: '每天 03:00', expr: '0 3 * * *' },
    { label: '每 30 分钟', expr: '*/30 * * * *' },
  ];

  let tab = $state<'recurring' | 'once' | 'runs'>('recurring');

  let writableMounts = $derived(appStore.mounts.filter((m) => !m.read_only && (m.perm & 2) !== 0));

  // Tab 1: Recurring jobs state
  let recurringJobs = $state<FetchJob[]>([]);
  let recurringTotal = $state(0);
  let recurringHasMore = $state(false);
  let recurringNextOffset = $state(0);
  let recurringQuery = $state('');
  let recurringLoading = $state(true);
  let recurringLoadingMore = $state(false);
  let recurringErr = $state('');
  let recurringSeq = 0;

  // Tab 2: Quick one-shot launch form + recent one-shot jobs state
  let quickUrl = $state('');
  let quickMountId = $state('');
  let quickDir = $state('');
  let quickFilename = $state('');
  let quickDetectMode = $state<'hash' | 'always'>('hash');
  let quickMaxRetries = $state('3');
  let quickRetryDelaySec = $state('10');
  let quickProxyUrl = $state('');
  let quickSubmitting = $state(false);
  let quickErr = $state('');

  let onceJobs = $state<FetchJob[]>([]);
  let onceTotal = $state(0);
  let onceHasMore = $state(false);
  let onceNextOffset = $state(0);
  let onceLoading = $state(false);
  let onceLoadingMore = $state(false);
  let onceErr = $state('');
  let onceSeq = 0;

  // Tab 3: Execution runs history state
  let runs = $state<FetchRun[]>([]);
  let runsTotal = $state(0);
  let runsHasMore = $state(false);
  let runsNextOffset = $state(0);
  let runsFilterJobId = $state<number | null>(null);
  let runsFilterJobLabel = $state('');
  let runsLoading = $state(false);
  let runsLoadingMore = $state(false);
  let runsErr = $state('');
  let runsSeq = 0;

  // Action busy trackers & feedback
  let togglingIds = $state<Set<number>>(new Set());
  let triggeringIds = $state<Set<number>>(new Set());
  let deletingIds = $state<Set<number>>(new Set());
  let copiedKey = $state('');
  let refreshing = $state(false);

  let toast = $state<{ msg: string; kind: 'ok' | 'err' } | null>(null);
  let toastTimer: ReturnType<typeof setTimeout> | null = null;

  // Create / Edit Job Modal state (all form fields explicitly initialized!)
  let modalOpen = $state(false);
  let editingJob = $state<FetchJob | null>(null);
  let mMode = $state<'once' | 'recurring'>('recurring');
  let mName = $state('');
  let mUrl = $state('');
  let mMountId = $state('');
  let mDir = $state('');
  let mFilename = $state('');
  let mEnabled = $state(true);
  let mScheduleKind = $state<'interval' | 'cron'>('interval');
  let mIntervalSec = $state('3600');
  let mCronExpr = $state('0 */6 * * *');
  let mRunNow = $state(true);
  let mDetectMode = $state<'hash' | 'always'>('hash');
  let mMaxRetries = $state('3');
  let mRetryDelaySec = $state('10');
  let mProxyUrl = $state('');
  let mClearProxy = $state(false);
  let mSaving = $state(false);
  let mErr = $state('');

  let recurringHasRunning = $derived(recurringJobs.some((j) => j.running));
  let onceHasRunning = $derived(onceJobs.some((j) => j.running));
  let runsHasRunning = $derived(runs.some((r) => r.status === 'running'));
  let recurringRunningCount = $derived(recurringJobs.filter((j) => j.running).length);

  function showToast(msg: string, kind: 'ok' | 'err' = 'ok', duration = 3000) {
    toast = { msg, kind };
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      toast = null;
    }, duration);
  }

  $effect(() => {
    return () => {
      if (toastTimer) {
        clearTimeout(toastTimer);
        toastTimer = null;
      }
    };
  });

  // Ensure quick form always has a valid default writable mount
  $effect(() => {
    const list = writableMounts;
    if (list.length > 0 && !list.some((m) => m.id === quickMountId)) {
      quickMountId = list[0].id;
    } else if (list.length === 0) {
      quickMountId = '';
    }
  });

  // Load tab data whenever tab changes (untracked so internal reads never cause extra reloads)
  $effect(() => {
    const currentTab = tab;
    untrack(() => {
      if (currentTab === 'recurring') {
        void loadRecurring(false);
      } else if (currentTab === 'once') {
        void loadOnce(false);
      } else if (currentTab === 'runs') {
        void loadRuns(false);
      }
    });
  });

  // Auto-poll recurring jobs every 2s whenever any job is running
  $effect(() => {
    if (tab !== 'recurring' || !recurringHasRunning) return;
    let cancelled = false;
    const timer = setInterval(() => {
      if (!cancelled) void loadRecurring(false, true);
    }, 2000);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  });

  // Auto-poll one-shot jobs every 2s whenever any job is running
  $effect(() => {
    if (tab !== 'once' || !onceHasRunning) return;
    let cancelled = false;
    const timer = setInterval(() => {
      if (!cancelled) void loadOnce(false, true);
    }, 2000);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  });

  // Auto-poll execution runs every 2s whenever any run is running
  $effect(() => {
    if (tab !== 'runs' || !runsHasRunning) return;
    let cancelled = false;
    const timer = setInterval(() => {
      if (!cancelled) void loadRuns(false, true);
    }, 2000);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  });

  function clampInt(raw: string | number, min: number, max: number, fallback: number): number {
    const parsed = Number.parseInt(String(raw).trim(), 10);
    if (!Number.isFinite(parsed)) return fallback;
    return Math.max(min, Math.min(max, parsed));
  }

  function mountLabel(id: string): string {
    const m = appStore.mounts.find((item) => item.id === id);
    return m ? `${m.name} (${m.id})` : id || '未知挂载';
  }

  function jobTitle(j: FetchJob): string {
    return j.name.trim() || j.filename.trim() || baseName(j.last_path || '') || j.url;
  }

  function formatDest(j: FetchJob): string {
    if (j.last_path) return `${j.mount_id}/${j.last_path}`;
    const dirClean = (j.dir || '').replace(/^\/+|\/+$/g, '');
    const fn = (j.filename || '').trim();
    const parts = [j.mount_id, dirClean, fn || '(自动文件名)'].filter(Boolean);
    return parts.join('/');
  }

  function formatInterval(sec: number): string {
    if (!sec || sec <= 0) return '未设置';
    if (sec === 86400) return '每 24 小时';
    if (sec > 86400 && sec % 86400 === 0) return `每 ${sec / 86400} 天`;
    if (sec >= 3600 && sec % 3600 === 0) return `每 ${sec / 3600} 小时`;
    if (sec >= 60 && sec % 60 === 0) return `每 ${sec / 60} 分钟`;
    if (sec >= 3600) return `每 ${(sec / 3600).toFixed(1)} 小时`;
    if (sec >= 60) return `每 ${Math.floor(sec / 60)} 分 ${sec % 60} 秒`;
    return `每 ${sec} 秒`;
  }

  function formatSchedule(j: FetchJob): string {
    if (j.schedule_kind === 'cron') return `Cron: ${j.cron_expr || '—'}`;
    return formatInterval(j.interval_sec);
  }

  function toMs(ts: number): number {
    if (!ts) return 0;
    return ts < 1e12 ? ts * 1000 : ts;
  }

  function formatDuration(startedAt: number, finishedAt: number): string {
    if (!startedAt || !finishedAt) return '';
    const diffSec = Math.max(0, Math.round((toMs(finishedAt) - toMs(startedAt)) / 1000));
    if (diffSec < 1) return '< 1s';
    if (diffSec < 60) return `${diffSec}s`;
    const mins = Math.floor(diffSec / 60);
    const rem = diffSec % 60;
    return rem > 0 ? `${mins}m ${rem}s` : `${mins}m`;
  }

  function goToJobDir(mountId: string, dir: string, lastPath: string) {
    if (!mountId) return;
    const cleanDir = dir ? dir.replace(/^\/+|\/+$/g, '') : parentPath(lastPath || '');
    const target = cleanDir
      ? `/files/${encodeURIComponent(mountId)}/${cleanDir.split('/').map(encodeURIComponent).join('/')}`
      : `/files/${encodeURIComponent(mountId)}`;
    router.push(target);
  }

  async function copyText(key: string, text: string, label: string) {
    const ok = await copyToClipboard(text);
    if (ok) {
      copiedKey = key;
      showToast(`已复制${label}`);
      setTimeout(() => {
        if (copiedKey === key) copiedKey = '';
      }, 1500);
    } else {
      showToast(`复制${label}失败`, 'err');
    }
  }

  async function loadRecurring(append = false, silent = false) {
    const seq = ++recurringSeq;
    if (append) {
      recurringLoadingMore = true;
    } else if (!silent) {
      recurringLoading = true;
    }
    if (!silent) recurringErr = '';
    try {
      const limit = append
        ? RECURRING_PAGE_SIZE
        : silent
          ? Math.max(RECURRING_PAGE_SIZE, recurringJobs.length)
          : RECURRING_PAGE_SIZE;
      const q = new URLSearchParams({
        mode: 'recurring',
        limit: String(limit),
        offset: String(append ? recurringNextOffset : 0),
      });
      if (recurringQuery.trim()) q.set('q', recurringQuery.trim());
      const res = await api<JobsListResponse>(`/api/fetch/jobs?${q}`);
      if (seq !== recurringSeq) return;
      const list = res.jobs || [];
      recurringJobs = append ? [...recurringJobs, ...list] : list;
      recurringTotal = res.total ?? recurringJobs.length;
      recurringHasMore = !!res.has_more;
      recurringNextOffset = res.next_offset ?? recurringJobs.length;
    } catch (e) {
      if (seq !== recurringSeq) return;
      if (!silent) recurringErr = e instanceof Error ? e.message : '加载常驻任务失败';
    } finally {
      if (seq === recurringSeq) {
        recurringLoading = false;
        recurringLoadingMore = false;
      }
    }
  }

  async function loadOnce(append = false, silent = false) {
    const seq = ++onceSeq;
    if (append) {
      onceLoadingMore = true;
    } else if (!silent) {
      onceLoading = true;
    }
    if (!silent) onceErr = '';
    try {
      const limit = append
        ? ONCE_PAGE_SIZE
        : silent
          ? Math.max(ONCE_PAGE_SIZE, onceJobs.length)
          : ONCE_PAGE_SIZE;
      const q = new URLSearchParams({
        mode: 'once',
        limit: String(limit),
        offset: String(append ? onceNextOffset : 0),
      });
      const res = await api<JobsListResponse>(`/api/fetch/jobs?${q}`);
      if (seq !== onceSeq) return;
      const list = res.jobs || [];
      onceJobs = append ? [...onceJobs, ...list] : list;
      onceTotal = res.total ?? onceJobs.length;
      onceHasMore = !!res.has_more;
      onceNextOffset = res.next_offset ?? onceJobs.length;
    } catch (e) {
      if (seq !== onceSeq) return;
      if (!silent) onceErr = e instanceof Error ? e.message : '加载单次拉取记录失败';
    } finally {
      if (seq === onceSeq) {
        onceLoading = false;
        onceLoadingMore = false;
      }
    }
  }

  async function loadRuns(append = false, silent = false) {
    const seq = ++runsSeq;
    if (append) {
      runsLoadingMore = true;
    } else if (!silent) {
      runsLoading = true;
    }
    if (!silent) runsErr = '';
    try {
      const limit = append
        ? RUNS_PAGE_SIZE
        : silent
          ? Math.max(RUNS_PAGE_SIZE, runs.length)
          : RUNS_PAGE_SIZE;
      const q = new URLSearchParams({
        limit: String(limit),
        offset: String(append ? runsNextOffset : 0),
      });
      if (runsFilterJobId !== null) q.set('job_id', String(runsFilterJobId));
      const res = await api<RunsListResponse>(`/api/fetch/runs?${q}`);
      if (seq !== runsSeq) return;
      const list = res.runs || [];
      runs = append ? [...runs, ...list] : list;
      runsTotal = res.total ?? runs.length;
      runsHasMore = !!res.has_more;
      runsNextOffset = res.next_offset ?? runs.length;
    } catch (e) {
      if (seq !== runsSeq) return;
      if (!silent) runsErr = e instanceof Error ? e.message : '加载执行记录失败';
    } finally {
      if (seq === runsSeq) {
        runsLoading = false;
        runsLoadingMore = false;
      }
    }
  }

  async function refreshActiveTab() {
    refreshing = true;
    try {
      if (tab === 'recurring') await loadRecurring(false);
      else if (tab === 'once') await loadOnce(false);
      else await loadRuns(false);
    } finally {
      refreshing = false;
    }
  }

  function openRunsForJob(job: FetchJob) {
    runsFilterJobId = job.id;
    runsFilterJobLabel = jobTitle(job);
    if (tab === 'runs') {
      void loadRuns(false);
    } else {
      tab = 'runs';
    }
  }

  function clearRunsFilter() {
    runsFilterJobId = null;
    runsFilterJobLabel = '';
    void loadRuns(false);
  }

  function openCreateModal(prefill?: {
    mode?: 'once' | 'recurring';
    url?: string;
    mount_id?: string;
    dir?: string;
    filename?: string;
    detect_mode?: 'hash' | 'always';
    max_retries?: string;
    retry_delay_sec?: string;
    proxy_url?: string;
  }) {
    editingJob = null;
    mMode = prefill?.mode ?? 'recurring';
    mName = '';
    mUrl = prefill?.url ?? '';
    mMountId = prefill?.mount_id || writableMounts[0]?.id || '';
    mDir = prefill?.dir ?? '';
    mFilename = prefill?.filename ?? '';
    mEnabled = true;
    mScheduleKind = 'interval';
    mIntervalSec = '3600';
    mCronExpr = '0 */6 * * *';
    mRunNow = true;
    mDetectMode = prefill?.detect_mode ?? 'hash';
    mMaxRetries = prefill?.max_retries ?? '3';
    mRetryDelaySec = prefill?.retry_delay_sec ?? '10';
    mProxyUrl = prefill?.proxy_url ?? '';
    mClearProxy = false;
    mErr = '';
    modalOpen = true;
  }

  function openEditModal(job: FetchJob) {
    editingJob = job;
    mMode = job.mode || 'recurring';
    mName = job.name || '';
    mUrl = job.url || '';
    mMountId = job.mount_id || writableMounts[0]?.id || '';
    mDir = job.dir || '';
    mFilename = job.filename || '';
    mEnabled = !!job.enabled;
    mScheduleKind = job.schedule_kind === 'cron' ? 'cron' : 'interval';
    mIntervalSec = String(job.interval_sec > 0 ? job.interval_sec : 3600);
    mCronExpr = job.cron_expr || '0 */6 * * *';
    mRunNow = false;
    mDetectMode = job.detect_mode === 'always' ? 'always' : 'hash';
    mMaxRetries = String(job.max_retries ?? 3);
    mRetryDelaySec = String(job.retry_delay_sec > 0 ? job.retry_delay_sec : 10);
    mProxyUrl = '';
    mClearProxy = false;
    mErr = '';
    modalOpen = true;
  }

  async function saveJobModal() {
    const url = mUrl.trim();
    if (!url) {
      mErr = '请输入远程文件 URL';
      return;
    }
    if (!mMountId) {
      mErr = '请选择目标存储挂载';
      return;
    }
    if (mMode === 'recurring' && mScheduleKind === 'cron' && !mCronExpr.trim()) {
      mErr = '请输入 5 段标准 Cron 表达式';
      return;
    }

    mSaving = true;
    mErr = '';
    const maxRetries = clampInt(mMaxRetries, 0, 10, 3);
    const retryDelaySec = clampInt(mRetryDelaySec, 1, 300, 10);
    const intervalSec = clampInt(mIntervalSec, 10, 31536000, 3600);

    try {
      if (editingJob) {
        const body: Record<string, unknown> = {
          name: mName.trim(),
          url,
          mount_id: mMountId,
          dir: mDir.trim(),
          filename: mFilename.trim(),
          detect_mode: mDetectMode,
          max_retries: maxRetries,
          retry_delay_sec: retryDelaySec,
        };
        if (mMode === 'recurring') {
          body.enabled = mEnabled;
          body.schedule_kind = mScheduleKind;
          body.interval_sec = intervalSec;
          body.cron_expr = mCronExpr.trim();
        }
        if (mClearProxy) {
          body.clear_proxy = true;
        } else if (mProxyUrl.trim()) {
          body.proxy_url = mProxyUrl.trim();
        }
        const res = await apiPatch<{ job: FetchJob }>(`/api/fetch/jobs/${editingJob.id}`, body);
        const updated = res.job;
        if (updated) {
          recurringJobs = recurringJobs.map((item) => (item.id === updated.id ? updated : item));
          onceJobs = onceJobs.map((item) => (item.id === updated.id ? updated : item));
        }
        modalOpen = false;
        showToast('任务配置已更新');
        if (tab === 'recurring') void loadRecurring(false, true);
        else if (tab === 'once') void loadOnce(false, true);
      } else {
        const body: Record<string, unknown> = {
          name: mName.trim(),
          url,
          mount_id: mMountId,
          dir: mDir.trim(),
          filename: mFilename.trim(),
          mode: mMode,
          detect_mode: mDetectMode,
          max_retries: maxRetries,
          retry_delay_sec: retryDelaySec,
          run_now: mMode === 'once' ? true : mRunNow,
        };
        if (mMode === 'recurring') {
          body.enabled = mEnabled;
          body.schedule_kind = mScheduleKind;
          body.interval_sec = intervalSec;
          body.cron_expr = mCronExpr.trim();
        }
        if (mProxyUrl.trim()) {
          body.proxy_url = mProxyUrl.trim();
        }
        const res = await apiPost<{ job: FetchJob; run?: FetchRun }>('/api/fetch/jobs', body);
        modalOpen = false;
        const created = res.job;
        if (created && res.run?.status === 'running') {
          created.running = true;
        }
        if (mMode === 'recurring') {
          const alreadyOnTab = tab === 'recurring';
          if (created) {
            recurringJobs = [created, ...recurringJobs.filter((j) => j.id !== created.id)];
            recurringTotal = Math.max(recurringTotal + 1, recurringJobs.length);
          }
          if (alreadyOnTab) {
            void loadRecurring(false, true);
          } else {
            tab = 'recurring';
          }
          showToast(mRunNow ? '常驻任务已创建并开始拉取' : '常驻任务已创建');
        } else {
          const alreadyOnTab = tab === 'once';
          if (created) {
            onceJobs = [created, ...onceJobs.filter((j) => j.id !== created.id)];
            onceTotal = Math.max(onceTotal + 1, onceJobs.length);
          }
          if (alreadyOnTab) {
            void loadOnce(false, true);
          } else {
            tab = 'once';
          }
          showToast('单次拉取任务已启动');
        }
      }
    } catch (e) {
      mErr = e instanceof Error ? e.message : '保存任务失败';
    } finally {
      mSaving = false;
    }
  }

  async function submitQuickOnce() {
    const url = quickUrl.trim();
    if (!url) {
      quickErr = '请输入远程文件 URL';
      return;
    }
    if (!quickMountId) {
      quickErr = '暂无可用可写挂载，请先在设置中配置存储挂载';
      return;
    }
    quickSubmitting = true;
    quickErr = '';
    try {
      const res = await apiPost<{ job: FetchJob; run?: FetchRun }>('/api/fetch/jobs', {
        url,
        mount_id: quickMountId,
        dir: quickDir.trim(),
        filename: quickFilename.trim(),
        mode: 'once',
        detect_mode: quickDetectMode,
        max_retries: clampInt(quickMaxRetries, 0, 10, 3),
        retry_delay_sec: clampInt(quickRetryDelaySec, 1, 300, 10),
        proxy_url: quickProxyUrl.trim(),
        run_now: true,
      });
      const created = res.job;
      if (created && res.run?.status === 'running') {
        created.running = true;
      }
      quickUrl = '';
      quickFilename = '';
      if (created) {
        onceJobs = [created, ...onceJobs.filter((j) => j.id !== created.id)];
        onceTotal = Math.max(onceTotal + 1, onceJobs.length);
      }
      showToast('已发起单次离线拉取');
      void loadOnce(false, true);
    } catch (e) {
      quickErr = e instanceof Error ? e.message : '发起单次拉取失败';
    } finally {
      quickSubmitting = false;
    }
  }

  async function toggleJobEnabled(job: FetchJob) {
    const next = new Set(togglingIds);
    next.add(job.id);
    togglingIds = next;
    try {
      const res = await apiPatch<{ job: FetchJob }>(`/api/fetch/jobs/${job.id}`, {
        enabled: !job.enabled,
      });
      const updated = res.job;
      if (updated) {
        recurringJobs = recurringJobs.map((item) => (item.id === updated.id ? updated : item));
        showToast(updated.enabled ? '已启用定时调度' : '已暂停定时调度');
      }
    } catch (e) {
      showToast(e instanceof Error ? e.message : '切换启用状态失败', 'err');
    } finally {
      const done = new Set(togglingIds);
      done.delete(job.id);
      togglingIds = done;
    }
  }

  async function triggerRunNow(job: FetchJob) {
    const next = new Set(triggeringIds);
    next.add(job.id);
    triggeringIds = next;
    try {
      const res = await apiPost<{ ok: boolean; run: FetchRun }>(`/api/fetch/jobs/${job.id}/run`);
      const isRunning = !res.run || res.run.status === 'running';
      const patchRunning = (list: FetchJob[]) =>
        list.map((item) =>
          item.id === job.id
            ? {
                ...item,
                running: isRunning,
                loaded: res.run?.loaded ?? 0,
                total: res.run?.total ?? 0,
              }
            : item,
        );
      recurringJobs = patchRunning(recurringJobs);
      onceJobs = patchRunning(onceJobs);
      showToast('已触发立即拉取');
      if (job.mode === 'recurring') {
        void loadRecurring(false, true);
      } else {
        void loadOnce(false, true);
      }
    } catch (e) {
      showToast(e instanceof Error ? e.message : '触发拉取失败', 'err');
    } finally {
      const done = new Set(triggeringIds);
      done.delete(job.id);
      triggeringIds = done;
    }
  }

  async function deleteJob(job: FetchJob) {
    if (!confirm(`确定删除拉取任务 “${jobTitle(job)}” 吗？已下载的文件不会被删除。`)) return;
    const next = new Set(deletingIds);
    next.add(job.id);
    deletingIds = next;
    try {
      await apiDelete(`/api/fetch/jobs/${job.id}`);
      recurringJobs = recurringJobs.filter((item) => item.id !== job.id);
      onceJobs = onceJobs.filter((item) => item.id !== job.id);
      if (job.mode === 'recurring') recurringTotal = Math.max(0, recurringTotal - 1);
      else onceTotal = Math.max(0, onceTotal - 1);
      if (runsFilterJobId === job.id) {
        runsFilterJobId = null;
        runsFilterJobLabel = '';
      }
      showToast('已删除任务');
    } catch (e) {
      showToast(e instanceof Error ? e.message : '删除任务失败', 'err');
    } finally {
      const done = new Set(deletingIds);
      done.delete(job.id);
      deletingIds = done;
    }
  }

  function progressPercent(loaded: number, total: number): number {
    if (total <= 0) return 0;
    return Math.min(100, Math.round((loaded / total) * 100));
  }

  function formatProgressLine(loaded: number, total: number): string {
    if (total > 0) return `${formatBytes(loaded)} / ${formatBytes(total)} (${progressPercent(loaded, total)}%)`;
    return `${formatBytes(loaded)}（传输中…）`;
  }
</script>

<div class="flex-1 overflow-auto p-6 max-w-6xl mx-auto w-full space-y-5">
  <!-- Header -->
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div class="space-y-0.5">
      <div class="flex items-center gap-2">
        <CloudDownload size={18} class="text-foreground shrink-0" />
        <h1 class="text-base font-semibold text-foreground">URL 拉取中心</h1>
      </div>
      <p class="text-xs text-muted-foreground">
        支持单次离线拉取、常驻定时拉取、Hash 变更探测、失败自动重试与独立网络代理
      </p>
    </div>
    <div class="flex items-center gap-2">
      <Button size="sm" variant="outline" onclick={() => void refreshActiveTab()} disabled={refreshing}>
        <RefreshCw size={13} class={refreshing ? 'animate-spin' : ''} /> 刷新
      </Button>
      <Button size="sm" variant="primary" onclick={() => openCreateModal({ mode: tab === 'once' ? 'once' : 'recurring' })}>
        <Plus size={13} /> 新建拉取任务
      </Button>
    </div>
  </div>

  <!-- 3 Tabs Bar -->
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div class="inline-flex rounded-[var(--radius)] bg-muted p-1 text-xs">
      <button
        type="button"
        onclick={() => (tab = 'recurring')}
        class={[
          'inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md font-medium cursor-pointer transition-colors',
          tab === 'recurring' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground',
        ]}
      >
        <CalendarClock size={13} /> 常驻任务
        {#if recurringRunningCount > 0}
          <Badge variant="info">{recurringRunningCount}</Badge>
        {/if}
      </button>
      <button
        type="button"
        onclick={() => (tab = 'once')}
        class={[
          'inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md font-medium cursor-pointer transition-colors',
          tab === 'once' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground',
        ]}
      >
        <Zap size={13} /> 单次拉取
      </button>
      <button
        type="button"
        onclick={() => (tab = 'runs')}
        class={[
          'inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md font-medium cursor-pointer transition-colors',
          tab === 'runs' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground',
        ]}
      >
        <History size={13} /> 执行记录
      </button>
    </div>
  </div>

  <!-- TAB 1: Recurring Jobs -->
  {#if tab === 'recurring'}
    <div class="space-y-4">
      <!-- Search & Total Count -->
      <div class="flex flex-wrap items-center justify-between gap-2.5">
        <div class="flex items-center gap-2 text-xs">
          <Badge variant="default">共 {recurringTotal} 个常驻任务</Badge>
          {#if recurringHasRunning}
            <Badge variant="info">
              <RefreshCw size={10} class="animate-spin" /> 实时同步中
            </Badge>
          {/if}
        </div>
        <form onsubmit={(e) => { e.preventDefault(); void loadRecurring(false); }} class="flex items-center gap-1.5">
          <div class="relative w-60">
            <Search size={13} class="absolute left-2.5 top-1/2 -translate-y-1/2 text-muted-foreground pointer-events-none" />
            <Input
              bind:value={recurringQuery}
              placeholder="搜索任务名称、URL、文件名…"
              class="pl-8 h-8 text-xs"
            />
          </div>
          <Button type="submit" size="sm" variant="secondary">搜索</Button>
          {#if recurringQuery.trim()}
            <Button size="sm" variant="ghost" onclick={() => { recurringQuery = ''; void loadRecurring(false); }}>清除</Button>
          {/if}
        </form>
      </div>

      {#if recurringErr}
        <div class="rounded-[var(--radius)] border border-red-500/25 bg-red-500/10 px-4 py-3 text-xs text-destructive">
          {recurringErr}
        </div>
      {/if}

      {#if recurringLoading}
        <div class="py-16 text-center text-sm text-muted-foreground">加载常驻任务中…</div>
      {:else if recurringJobs.length === 0}
        <div class="rounded-[var(--radius)] border border-border bg-card p-12 text-center space-y-3">
          <CalendarClock size={28} class="mx-auto text-muted-foreground/60" />
          <div class="text-sm font-medium text-foreground">
            {recurringQuery.trim() ? '未找到匹配的常驻任务' : '暂无常驻定时拉取任务'}
          </div>
          <p class="text-xs text-muted-foreground max-w-md mx-auto">
            可配置固定间隔或 Cron 表达式定时拉取远程文件，开启 Hash 探测后文件未变更将自动跳过写入。
          </p>
          {#if !recurringQuery.trim()}
            <Button size="sm" variant="primary" onclick={() => openCreateModal({ mode: 'recurring' })}>
              <Plus size={13} /> 新建常驻任务
            </Button>
          {/if}
        </div>
      {:else}
        <div class="space-y-3">
          {#each recurringJobs as j (j.id)}
            <div class="rounded-[var(--radius)] border border-border bg-card p-4 space-y-3 transition-colors hover:border-ring/60">
              <!-- Card Header: Switch + Title + Actions -->
              <div class="flex flex-wrap items-start justify-between gap-3">
                <div class="flex items-start gap-3 min-w-0 flex-1">
                  <!-- Enabled Toggle Switch -->
                  <button
                    type="button"
                    role="switch"
                    aria-checked={j.enabled}
                    aria-label={j.enabled ? '暂停定时调度' : '启用定时调度'}
                    title={j.enabled ? '已启用定时调度（点击暂停）' : '已暂停定时调度（点击启用）'}
                    disabled={togglingIds.has(j.id)}
                    onclick={() => void toggleJobEnabled(j)}
                    class={[
                      'mt-0.5 relative inline-flex h-5 w-9 shrink-0 items-center rounded-full border transition-colors cursor-pointer disabled:opacity-50',
                      j.enabled ? 'bg-primary border-primary' : 'bg-muted border-border',
                    ]}
                  >
                    <span
                      class={[
                        'inline-block h-3.5 w-3.5 rounded-full transition-transform shadow-2xs',
                        j.enabled ? 'translate-x-4.5 bg-primary-foreground' : 'translate-x-0.5 bg-muted-foreground/70',
                      ]}
                    ></span>
                  </button>

                  <div class="min-w-0 flex-1 space-y-1">
                    <div class="flex items-center gap-2 flex-wrap">
                      <span class={['text-sm font-semibold truncate', j.enabled ? 'text-foreground' : 'text-muted-foreground']} title={jobTitle(j)}>
                        {jobTitle(j)}
                      </span>
                      {#if !j.enabled}
                        <Badge variant="default">已暂停</Badge>
                      {/if}
                    </div>

                    <!-- URL + Destination -->
                    <div class="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                      <div class="flex items-center gap-1 min-w-0 max-w-full">
                        <Globe size={12} class="shrink-0 opacity-70" />
                        <span class="font-mono text-[11px] truncate max-w-md" title={j.url}>{j.url}</span>
                        <button
                          type="button"
                          onclick={() => void copyText(`url:${j.id}`, j.url, 'URL')}
                          class="p-0.5 rounded hover:bg-accent text-muted-foreground hover:text-foreground cursor-pointer shrink-0"
                          title="复制 URL"
                        >
                          {#if copiedKey === `url:${j.id}`}
                            <Check size={11} class="text-success" />
                          {:else}
                            <Copy size={11} />
                          {/if}
                        </button>
                      </div>
                      <div class="flex items-center gap-1 min-w-0">
                        <FolderOpen size={12} class="shrink-0 opacity-70" />
                        <span class="font-mono text-[11px] truncate max-w-xs" title={formatDest(j)}>{formatDest(j)}</span>
                      </div>
                    </div>
                  </div>
                </div>

                <!-- Action Buttons -->
                <div class="flex flex-wrap items-center gap-1.5 shrink-0">
                  <Button
                    size="sm"
                    variant="secondary"
                    disabled={j.running || triggeringIds.has(j.id)}
                    onclick={() => void triggerRunNow(j)}
                  >
                    <Play size={12} /> {j.running ? '拉取中…' : '立即拉取'}
                  </Button>
                  <Button size="sm" variant="outline" onclick={() => openRunsForJob(j)}>
                    <History size={12} /> 执行记录
                  </Button>
                  <Button size="sm" variant="outline" onclick={() => openEditModal(j)}>
                    <Pencil size={12} /> 编辑
                  </Button>
                  <Button size="sm" variant="outline" onclick={() => goToJobDir(j.mount_id, j.dir, j.last_path)}>
                    <FolderOpen size={12} /> 所在目录
                  </Button>
                  <Button
                    size="icon"
                    variant="ghost"
                    class="hover:text-destructive"
                    title="删除任务"
                    disabled={deletingIds.has(j.id)}
                    onclick={() => void deleteJob(j)}
                  >
                    <Trash2 size={13} />
                  </Button>
                </div>
              </div>

              <!-- Badges Row -->
              <div class="flex flex-wrap items-center gap-1.5">
                {#if j.running}
                  <Badge variant="info">
                    <RefreshCw size={10} class="animate-spin" /> 拉取中
                  </Badge>
                {:else if j.last_status === 'success'}
                  <Badge variant="success">已更新</Badge>
                {:else if j.last_status === 'unchanged'}
                  <Badge variant="outline">Hash 无变更</Badge>
                {:else if j.last_status === 'error'}
                  <Badge variant="destructive">失败</Badge>
                {:else}
                  <Badge variant="default">待执行</Badge>
                {/if}

                <Badge variant="outline">
                  <Clock size={10} /> {formatSchedule(j)}
                </Badge>
                <Badge variant="outline">
                  <Hash size={10} /> {j.detect_mode === 'hash' ? 'Hash 探测' : '每次覆盖'}
                </Badge>
                <Badge variant="outline">
                  <RotateCcw size={10} /> 失败重试 {j.max_retries} 次
                </Badge>
                {#if j.has_proxy}
                  <Badge variant="warning">
                    <Network size={10} /> 代理: {j.proxy_masked || '已配置'}
                  </Badge>
                {/if}
              </div>

              <!-- Live Progress Bar when running -->
              {#if j.running}
                <div class="space-y-1.5 rounded-md border border-border bg-muted/30 px-3 py-2">
                  <div class="flex items-center justify-between text-[11px] font-mono text-muted-foreground">
                    <span>实时进度</span>
                    <span>{formatProgressLine(j.loaded, j.total)}</span>
                  </div>
                  <div class="h-1.5 w-full rounded-full bg-muted overflow-hidden">
                    {#if j.total > 0}
                      <div class="h-full bg-primary transition-all duration-300" style={`width:${progressPercent(j.loaded, j.total)}%`}></div>
                    {:else}
                      <div class="h-full w-1/3 bg-primary/70 animate-pulse rounded-full"></div>
                    {/if}
                  </div>
                </div>
              {/if}

              <!-- Metadata Line -->
              <div class="flex flex-wrap items-center gap-x-4 gap-y-1 text-[11px] text-muted-foreground border-t border-border/60 pt-2.5">
                {#if j.last_sha256}
                  <button
                    type="button"
                    onclick={() => void copyText(`sha:${j.id}`, j.last_sha256, 'SHA-256')}
                    title={`点击复制完整 SHA-256: ${j.last_sha256}`}
                    class="inline-flex items-center gap-1 font-mono hover:text-foreground cursor-pointer"
                  >
                    <span>SHA256: {j.last_sha256.slice(0, 12)}</span>
                    {#if copiedKey === `sha:${j.id}`}
                      <Check size={10} class="text-success" />
                    {:else}
                      <Copy size={10} class="opacity-60" />
                    {/if}
                  </button>
                {/if}
                {#if j.last_size > 0 || j.last_run_at > 0}
                  <span class="font-mono">大小: {formatBytes(j.last_size)}</span>
                {/if}
                <span>
                  上次执行: {j.last_run_at ? `${formatDateTime(j.last_run_at)} (${formatRelativeTime(j.last_run_at)})` : '尚未执行'}
                </span>
                <span>
                  下次计划: {j.enabled && j.next_run_at ? `${formatDateTime(j.next_run_at)} (${formatRelativeTime(j.next_run_at)})` : j.enabled ? '待调度' : '已暂停'}
                </span>
                <span class="font-mono">
                  累计执行 {j.run_count} 次 / 失败 {j.fail_count} 次
                </span>
              </div>

              <!-- Inline Error Banner -->
              {#if j.last_error}
                <div class="rounded-md border border-red-500/25 bg-red-500/10 px-3 py-2 text-[11px] text-destructive flex items-start gap-2 break-all">
                  <CircleAlert size={13} class="shrink-0 mt-0.5" />
                  <span>{j.last_error}</span>
                </div>
              {/if}
            </div>
          {/each}
        </div>

        {#if recurringHasMore}
          <div class="text-center pt-1">
            <Button size="sm" variant="outline" disabled={recurringLoadingMore} onclick={() => void loadRecurring(true)}>
              {recurringLoadingMore ? '加载中…' : `加载更多（剩余 ${Math.max(0, recurringTotal - recurringJobs.length)} 条）`}
            </Button>
          </div>
        {/if}
      {/if}
    </div>

  <!-- TAB 2: One-Shot Quick Fetch -->
  {:else if tab === 'once'}
    <div class="space-y-5">
      <!-- Quick Launch Card -->
      <div class="rounded-[var(--radius)] border border-border bg-card p-5 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 class="text-sm font-semibold text-foreground">快速发起单次离线拉取</h2>
            <p class="text-xs text-muted-foreground mt-0.5">由服务端直接拉取远程文件到指定挂载，支持 Hash 探测、自动重试与独立代理</p>
          </div>
        </div>

        <form onsubmit={(e) => { e.preventDefault(); void submitQuickOnce(); }} class="space-y-3 text-xs">
          <div class="space-y-1">
            <label class="block text-muted-foreground" for="q-url">远程文件 URL <span class="text-destructive">*</span></label>
            <Input
              id="q-url"
              bind:value={quickUrl}
              placeholder="https://example.com/archive.tar.gz"
              required
            />
          </div>

          <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <div class="space-y-1">
              <label class="block text-muted-foreground" for="q-mount">目标存储挂载 <span class="text-destructive">*</span></label>
              <select
                id="q-mount"
                bind:value={quickMountId}
                class="h-8.5 w-full rounded-[var(--radius)] border border-input bg-background px-2.5 text-sm text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              >
                {#if writableMounts.length === 0}
                  <option value="">无可用可写挂载</option>
                {:else}
                  {#each writableMounts as m}
                    <option value={m.id}>{m.name} ({m.id})</option>
                  {/each}
                {/if}
              </select>
            </div>
            <div class="space-y-1">
              <label class="block text-muted-foreground" for="q-dir">目标目录（可选）</label>
              <Input id="q-dir" bind:value={quickDir} placeholder="例如：downloads/2026（留空为根目录）" />
            </div>
            <div class="space-y-1">
              <label class="block text-muted-foreground" for="q-filename">自定义文件名（可选）</label>
              <Input id="q-filename" bind:value={quickFilename} placeholder="留空自动识别文件名" />
            </div>
          </div>

          <div class="grid grid-cols-1 sm:grid-cols-4 gap-3">
            <div class="space-y-1">
              <label class="block text-muted-foreground" for="q-detect">变更探测策略</label>
              <select
                id="q-detect"
                bind:value={quickDetectMode}
                class="h-8.5 w-full rounded-[var(--radius)] border border-input bg-background px-2.5 text-sm text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              >
                <option value="hash">Hash 探测（未变更跳过）</option>
                <option value="always">每次强制覆盖</option>
              </select>
            </div>
            <div class="space-y-1">
              <label class="block text-muted-foreground" for="q-retries">失败重试次数 (0–10)</label>
              <Input id="q-retries" type="number" min="0" max="10" bind:value={quickMaxRetries} />
            </div>
            <div class="space-y-1">
              <label class="block text-muted-foreground" for="q-delay">重试初始间隔（秒）</label>
              <Input id="q-delay" type="number" min="1" max="300" bind:value={quickRetryDelaySec} />
            </div>
            <div class="space-y-1">
              <label class="block text-muted-foreground" for="q-proxy">独立网络代理（可选）</label>
              <Input
                id="q-proxy"
                bind:value={quickProxyUrl}
                placeholder="http://127.0.0.1:7890"
                class="font-mono text-xs"
              />
            </div>
          </div>

          <p class="text-[11px] text-muted-foreground">
            代理支持 <code class="font-mono">http://127.0.0.1:7890</code> 或 <code class="font-mono">socks5://user:pass@host:1080</code>，留空直连。
          </p>

          {#if quickErr}
            <div class="rounded-md border border-red-500/25 bg-red-500/10 px-3 py-2 text-destructive">
              {quickErr}
            </div>
          {/if}

          <div class="flex flex-wrap items-center justify-end gap-2 pt-1">
            <Button
              variant="outline"
              size="sm"
              onclick={() =>
                openCreateModal({
                  mode: 'recurring',
                  url: quickUrl.trim(),
                  mount_id: quickMountId,
                  dir: quickDir.trim(),
                  filename: quickFilename.trim(),
                  detect_mode: quickDetectMode,
                  max_retries: quickMaxRetries,
                  retry_delay_sec: quickRetryDelaySec,
                  proxy_url: quickProxyUrl.trim(),
                })}
            >
              <CalendarClock size={13} /> 保存为常驻定时任务
            </Button>
            <Button
              type="submit"
              variant="primary"
              size="sm"
              disabled={quickSubmitting || !quickUrl.trim() || !quickMountId}
            >
              <CloudDownload size={13} /> {quickSubmitting ? '提交中…' : '立即单次拉取'}
            </Button>
          </div>
        </form>
      </div>

      <!-- Recent One-Shot Jobs List -->
      <div class="space-y-3">
        <div class="flex items-center justify-between">
          <div class="flex items-center gap-2">
            <h3 class="text-sm font-semibold text-foreground">最近单次拉取</h3>
            <Badge variant="default">共 {onceTotal} 条</Badge>
            {#if onceHasRunning}
              <Badge variant="info">
                <RefreshCw size={10} class="animate-spin" /> 实时同步中
              </Badge>
            {/if}
          </div>
        </div>

        {#if onceErr}
          <div class="rounded-[var(--radius)] border border-red-500/25 bg-red-500/10 px-4 py-3 text-xs text-destructive">
            {onceErr}
          </div>
        {/if}

        {#if onceLoading}
          <div class="py-12 text-center text-sm text-muted-foreground">加载中…</div>
        {:else if onceJobs.length === 0}
          <div class="rounded-[var(--radius)] border border-border bg-card p-10 text-center text-xs text-muted-foreground">
            暂无单次拉取记录，可在上方输入远程文件地址立即开始拉取。
          </div>
        {:else}
          <div class="rounded-[var(--radius)] border border-border bg-card divide-y divide-border/60">
            {#each onceJobs as j (j.id)}
              <div class="p-4 space-y-2.5 text-xs hover:bg-accent/25 transition-colors">
                <div class="flex flex-wrap items-start justify-between gap-3">
                  <div class="min-w-0 flex-1 space-y-1">
                    <div class="flex items-center gap-2 flex-wrap">
                      <span class="text-sm font-medium text-foreground truncate" title={jobTitle(j)}>{jobTitle(j)}</span>
                      {#if j.running}
                        <Badge variant="info"><RefreshCw size={10} class="animate-spin" /> 拉取中</Badge>
                      {:else if j.last_status === 'success'}
                        <Badge variant="success">已更新</Badge>
                      {:else if j.last_status === 'unchanged'}
                        <Badge variant="outline">Hash 无变更</Badge>
                      {:else if j.last_status === 'error'}
                        <Badge variant="destructive">失败</Badge>
                      {:else}
                        <Badge variant="default">待执行</Badge>
                      {/if}
                      <Badge variant="outline">{j.detect_mode === 'hash' ? 'Hash 探测' : '每次覆盖'}</Badge>
                      <Badge variant="outline">重试 {j.max_retries} 次</Badge>
                      {#if j.has_proxy}
                        <Badge variant="warning">代理: {j.proxy_masked || '已配置'}</Badge>
                      {/if}
                    </div>

                    <div class="flex flex-wrap items-center gap-x-3 gap-y-1 text-muted-foreground">
                      <div class="flex items-center gap-1 min-w-0 max-w-full">
                        <Globe size={11} class="shrink-0 opacity-70" />
                        <span class="font-mono text-[11px] truncate max-w-md" title={j.url}>{j.url}</span>
                        <button
                          type="button"
                          onclick={() => void copyText(`once-url:${j.id}`, j.url, 'URL')}
                          class="p-0.5 rounded hover:bg-accent text-muted-foreground hover:text-foreground cursor-pointer shrink-0"
                          title="复制 URL"
                        >
                          {#if copiedKey === `once-url:${j.id}`}
                            <Check size={11} class="text-success" />
                          {:else}
                            <Copy size={11} />
                          {/if}
                        </button>
                      </div>
                      <span class="font-mono text-[11px] truncate max-w-xs" title={formatDest(j)}>
                        {formatDest(j)}
                      </span>
                    </div>
                  </div>

                  <div class="flex flex-wrap items-center gap-1.5 shrink-0">
                    <Button
                      size="sm"
                      variant="secondary"
                      disabled={j.running || triggeringIds.has(j.id)}
                      onclick={() => void triggerRunNow(j)}
                    >
                      <RotateCcw size={12} /> {j.last_status === 'error' ? '重试' : '再拉一次'}
                    </Button>
                    <Button size="sm" variant="outline" onclick={() => goToJobDir(j.mount_id, j.dir, j.last_path)}>
                      <FolderOpen size={12} /> 前往目录
                    </Button>
                    <Button size="sm" variant="ghost" onclick={() => openRunsForJob(j)} title="查看执行记录">
                      <History size={12} />
                    </Button>
                    <Button
                      size="icon"
                      variant="ghost"
                      class="hover:text-destructive"
                      title="删除记录"
                      disabled={deletingIds.has(j.id)}
                      onclick={() => void deleteJob(j)}
                    >
                      <Trash2 size={13} />
                    </Button>
                  </div>
                </div>

                {#if j.running}
                  <div class="space-y-1">
                    <div class="flex items-center justify-between text-[11px] font-mono text-muted-foreground">
                      <span>拉取进度</span>
                      <span>{formatProgressLine(j.loaded, j.total)}</span>
                    </div>
                    <div class="h-1.5 w-full rounded-full bg-muted overflow-hidden">
                      {#if j.total > 0}
                        <div class="h-full bg-primary transition-all duration-300" style={`width:${progressPercent(j.loaded, j.total)}%`}></div>
                      {:else}
                        <div class="h-full w-1/3 bg-primary/70 animate-pulse rounded-full"></div>
                      {/if}
                    </div>
                  </div>
                {/if}

                <div class="flex flex-wrap items-center gap-x-4 gap-y-1 text-[11px] text-muted-foreground">
                  {#if j.last_sha256}
                    <button
                      type="button"
                      onclick={() => void copyText(`once-sha:${j.id}`, j.last_sha256, 'SHA-256')}
                      title={`点击复制完整 SHA-256: ${j.last_sha256}`}
                      class="inline-flex items-center gap-1 font-mono hover:text-foreground cursor-pointer"
                    >
                      <span>SHA256: {j.last_sha256.slice(0, 12)}</span>
                      {#if copiedKey === `once-sha:${j.id}`}
                        <Check size={10} class="text-success" />
                      {:else}
                        <Copy size={10} class="opacity-60" />
                      {/if}
                    </button>
                  {/if}
                  {#if j.last_size > 0 || j.last_run_at > 0}
                    <span class="font-mono">大小: {formatBytes(j.last_size)}</span>
                  {/if}
                  <span>执行时间: {formatDateTime(j.last_run_at || j.created_at)}</span>
                  <span class="font-mono">累计 {j.run_count} 次 / 失败 {j.fail_count} 次</span>
                </div>

                {#if j.last_error}
                  <div class="rounded-md border border-red-500/25 bg-red-500/10 px-3 py-2 text-[11px] text-destructive flex items-start gap-2 break-all">
                    <CircleAlert size={13} class="shrink-0 mt-0.5" />
                    <span>{j.last_error}</span>
                  </div>
                {/if}
              </div>
            {/each}
          </div>

          {#if onceHasMore}
            <div class="text-center pt-1">
              <Button size="sm" variant="outline" disabled={onceLoadingMore} onclick={() => void loadOnce(true)}>
                {onceLoadingMore ? '加载中…' : `加载更多（剩余 ${Math.max(0, onceTotal - onceJobs.length)} 条）`}
              </Button>
            </div>
          {/if}
        {/if}
      </div>
    </div>

  <!-- TAB 3: Execution History -->
  {:else}
    <div class="space-y-4">
      <div class="flex flex-wrap items-center justify-between gap-2.5 text-xs">
        <div class="flex flex-wrap items-center gap-2">
          <Badge variant="default">共 {runsTotal} 条执行记录</Badge>
          {#if runsHasRunning}
            <Badge variant="info">
              <RefreshCw size={10} class="animate-spin" /> 实时同步中
            </Badge>
          {/if}
          {#if runsFilterJobId !== null}
            <div class="inline-flex items-center gap-1.5 rounded-full border border-border bg-card px-2.5 py-1 text-xs">
              <span class="text-muted-foreground">筛选任务:</span>
              <span class="font-medium text-foreground max-w-52 truncate">
                #{runsFilterJobId}{runsFilterJobLabel ? ` · ${runsFilterJobLabel}` : ''}
              </span>
              <button
                type="button"
                onclick={clearRunsFilter}
                class="inline-flex items-center gap-0.5 rounded-full px-1.5 py-0.5 text-[11px] text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
              >
                <X size={11} /> 清除筛选
              </button>
            </div>
          {/if}
        </div>
      </div>

      {#if runsErr}
        <div class="rounded-[var(--radius)] border border-red-500/25 bg-red-500/10 px-4 py-3 text-xs text-destructive">
          {runsErr}
        </div>
      {/if}

      {#if runsLoading}
        <div class="py-16 text-center text-sm text-muted-foreground">加载执行记录中…</div>
      {:else if runs.length === 0}
        <div class="rounded-[var(--radius)] border border-border bg-card p-12 text-center text-sm text-muted-foreground">
          {runsFilterJobId !== null ? '该任务暂无执行记录。' : '暂无拉取执行记录。'}
        </div>
      {:else}
        <div class="rounded-[var(--radius)] border border-border bg-card overflow-x-auto">
          <table class="w-full text-left text-xs border-collapse min-w-[760px]">
            <thead>
              <tr class="border-b border-border bg-surface/80 text-[11px] text-muted-foreground">
                <th class="px-3.5 py-2.5 font-medium w-40">开始时间</th>
                <th class="px-3.5 py-2.5 font-medium">文件与目标路径</th>
                <th class="px-3.5 py-2.5 font-medium w-36">状态</th>
                <th class="px-3.5 py-2.5 font-medium w-28">尝试次数</th>
                <th class="px-3.5 py-2.5 font-medium w-44">大小 / SHA-256</th>
                <th class="px-3.5 py-2.5 font-medium">错误信息</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-border/60">
              {#each runs as r (r.id)}
                <tr class="hover:bg-accent/25 align-top">
                  <td class="px-3.5 py-3 whitespace-nowrap">
                    <div class="text-foreground font-mono text-[11px]">{formatDateTime(r.started_at)}</div>
                    <div class="text-[11px] text-muted-foreground mt-0.5">
                      {formatRelativeTime(r.started_at)}{formatDuration(r.started_at, r.finished_at) ? ` · 耗时 ${formatDuration(r.started_at, r.finished_at)}` : ''}
                    </div>
                  </td>

                  <td class="px-3.5 py-3 max-w-xs">
                    <div class="font-medium text-foreground truncate" title={r.filename || baseName(r.path) || r.url}>
                      {r.filename || baseName(r.path) || '—'}
                    </div>
                    <div class="font-mono text-[11px] text-muted-foreground truncate mt-0.5" title={`${r.mount_id}/${r.path}`}>
                      {r.mount_id}{r.path ? `/${r.path}` : ''}
                    </div>
                    <div class="font-mono text-[10px] text-muted-foreground/80 truncate mt-0.5" title={r.url}>
                      {r.url}
                    </div>
                  </td>

                  <td class="px-3.5 py-3">
                    {#if r.status === 'running'}
                      <div class="space-y-1.5">
                        <Badge variant="info">
                          <RefreshCw size={10} class="animate-spin" /> 进行中
                        </Badge>
                        <div class="font-mono text-[10px] text-muted-foreground">
                          {formatBytes(r.loaded)}{r.total > 0 ? ` / ${formatBytes(r.total)} (${progressPercent(r.loaded, r.total)}%)` : ''}
                        </div>
                        <div class="h-1 w-28 rounded-full bg-muted overflow-hidden">
                          {#if r.total > 0}
                            <div class="h-full bg-primary transition-all duration-300" style={`width:${progressPercent(r.loaded, r.total)}%`}></div>
                          {:else}
                            <div class="h-full w-1/3 bg-primary/70 animate-pulse rounded-full"></div>
                          {/if}
                        </div>
                      </div>
                    {:else if r.status === 'success'}
                      <Badge variant="success">已更新</Badge>
                    {:else if r.status === 'unchanged'}
                      <Badge variant="outline">Hash 无变更</Badge>
                    {:else}
                      <Badge variant="destructive">失败</Badge>
                    {/if}
                  </td>

                  <td class="px-3.5 py-3 whitespace-nowrap font-mono text-[11px] text-muted-foreground">
                    {r.attempts <= 1 ? '1 次' : `共 ${r.attempts} 次尝试`}
                  </td>

                  <td class="px-3.5 py-3 whitespace-nowrap">
                    <div class="font-mono text-[11px] text-foreground">
                      {r.size > 0 ? formatBytes(r.size) : r.status === 'running' ? formatBytes(r.loaded) : '—'}
                    </div>
                    {#if r.sha256}
                      <button
                        type="button"
                        onclick={() => void copyText(`run-sha:${r.id}`, r.sha256, 'SHA-256')}
                        title={`点击复制完整 SHA-256: ${r.sha256}`}
                        class="mt-0.5 inline-flex items-center gap-1 font-mono text-[10px] text-muted-foreground hover:text-foreground cursor-pointer"
                      >
                        <span>{r.sha256.slice(0, 12)}</span>
                        {#if copiedKey === `run-sha:${r.id}`}
                          <Check size={10} class="text-success" />
                        {:else}
                          <Copy size={10} class="opacity-60" />
                        {/if}
                      </button>
                    {:else}
                      <div class="text-[10px] text-muted-foreground mt-0.5">—</div>
                    {/if}
                  </td>

                  <td class="px-3.5 py-3 max-w-xs">
                    {#if r.error}
                      <div class="text-[11px] text-destructive break-all">{r.error}</div>
                    {:else}
                      <span class="text-muted-foreground/60">—</span>
                    {/if}
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>

        {#if runsHasMore}
          <div class="text-center pt-1">
            <Button size="sm" variant="outline" disabled={runsLoadingMore} onclick={() => void loadRuns(true)}>
              {runsLoadingMore ? '加载中…' : `加载更多（剩余 ${Math.max(0, runsTotal - runs.length)} 条）`}
            </Button>
          </div>
        {/if}
      {/if}
    </div>
  {/if}
</div>

<!-- Create / Edit Job Modal -->
<Modal
  bind:open={modalOpen}
  title={editingJob ? '编辑拉取任务' : '新建 URL 拉取任务'}
  description={editingJob ? '修改定时调度、Hash 探测策略、重试与代理设置' : '配置单次离线拉取或常驻定时同步任务'}
  maxWidth="max-w-lg"
>
  <form onsubmit={(e) => { e.preventDefault(); void saveJobModal(); }} class="space-y-3.5 text-xs">
    <!-- Mode Selector (Create Only) -->
    {#if !editingJob}
      <div class="grid grid-cols-2 rounded-[var(--radius)] bg-muted p-1">
        <button
          type="button"
          onclick={() => (mMode = 'recurring')}
          class={[
            'flex items-center justify-center gap-1.5 py-1.5 rounded-md font-medium cursor-pointer transition-colors',
            mMode === 'recurring' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground',
          ]}
        >
          <CalendarClock size={13} /> 常驻定时任务
        </button>
        <button
          type="button"
          onclick={() => (mMode = 'once')}
          class={[
            'flex items-center justify-center gap-1.5 py-1.5 rounded-md font-medium cursor-pointer transition-colors',
            mMode === 'once' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground',
          ]}
        >
          <Zap size={13} /> 单次拉取
        </button>
      </div>
    {/if}

    <!-- Name & URL -->
    <div class="space-y-1">
      <label class="block text-muted-foreground" for="m-name">任务名称（可选）</label>
      <Input id="m-name" bind:value={mName} placeholder="例如：每日 GeoIP 数据库同步" />
    </div>

    <div class="space-y-1">
      <label class="block text-muted-foreground" for="m-url">远程 URL <span class="text-destructive">*</span></label>
      <Input id="m-url" bind:value={mUrl} placeholder="https://example.com/file.dat" required />
    </div>

    <!-- Mount & Dir -->
    <div class="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
      <div class="space-y-1">
        <label class="block text-muted-foreground" for="m-mount">目标存储挂载 <span class="text-destructive">*</span></label>
        <select
          id="m-mount"
          bind:value={mMountId}
          class="h-8.5 w-full rounded-[var(--radius)] border border-input bg-background px-2.5 text-sm text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          {#if editingJob && mMountId && !writableMounts.some((m) => m.id === mMountId)}
            <option value={mMountId}>{mountLabel(mMountId)}</option>
          {/if}
          {#if writableMounts.length === 0 && !editingJob}
            <option value="">无可用可写挂载</option>
          {:else}
            {#each writableMounts as m}
              <option value={m.id}>{m.name} ({m.id})</option>
            {/each}
          {/if}
        </select>
      </div>
      <div class="space-y-1">
        <label class="block text-muted-foreground" for="m-dir">目标目录（可选）</label>
        <Input id="m-dir" bind:value={mDir} placeholder="留空则写入根目录" />
      </div>
    </div>

    <div class="space-y-1">
      <label class="block text-muted-foreground" for="m-filename">自定义文件名（可选，留空自动识别）</label>
      <Input id="m-filename" bind:value={mFilename} placeholder="例如：Country.mmdb" />
    </div>

    <!-- Recurring Schedule Section -->
    {#if mMode === 'recurring'}
      <div class="rounded-[var(--radius)] border border-border bg-muted/25 p-3 space-y-3">
        <div class="flex items-center justify-between gap-2">
          <label class="inline-flex items-center gap-2 font-medium text-foreground cursor-pointer select-none">
            <input type="checkbox" bind:checked={mEnabled} class="rounded border-input accent-primary" />
            <span>启用定时调度</span>
          </label>

          <div class="inline-flex rounded-md bg-muted p-0.5 text-[11px]">
            <button
              type="button"
              onclick={() => (mScheduleKind = 'interval')}
              class={[
                'px-2.5 py-1 rounded font-medium cursor-pointer transition-colors',
                mScheduleKind === 'interval' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground',
              ]}
            >
              按固定间隔
            </button>
            <button
              type="button"
              onclick={() => (mScheduleKind = 'cron')}
              class={[
                'px-2.5 py-1 rounded font-medium cursor-pointer transition-colors',
                mScheduleKind === 'cron' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground',
              ]}
            >
              Cron 表达式
            </button>
          </div>
        </div>

        {#if mScheduleKind === 'interval'}
          <div class="space-y-2">
            <div class="flex flex-wrap gap-1.5">
              {#each INTERVAL_PRESETS as p}
                <button
                  type="button"
                  onclick={() => (mIntervalSec = String(p.sec))}
                  class={[
                    'px-2 py-1 rounded-md border text-[11px] font-medium cursor-pointer transition-colors',
                    String(p.sec) === String(mIntervalSec).trim()
                      ? 'bg-primary text-primary-foreground border-primary'
                      : 'bg-background text-muted-foreground border-border hover:text-foreground hover:bg-accent',
                  ]}
                >
                  {p.label}
                </button>
              {/each}
            </div>
            <div class="flex items-center gap-2">
              <div class="flex-1">
                <label class="block text-muted-foreground mb-1" for="m-interval">自定义间隔（秒）</label>
                <Input id="m-interval" type="number" min="10" bind:value={mIntervalSec} class="font-mono" />
              </div>
              <div class="pt-5 text-[11px] text-muted-foreground whitespace-nowrap">
                {formatInterval(clampInt(mIntervalSec, 10, 31536000, 3600))}
              </div>
            </div>
          </div>
        {:else}
          <div class="space-y-2">
            <div class="space-y-1">
              <label class="block text-muted-foreground" for="m-cron">5 段标准 Cron 表达式（分 时 日 月 周）</label>
              <Input id="m-cron" bind:value={mCronExpr} placeholder="0 */6 * * *" class="font-mono" />
            </div>
            <div class="flex flex-wrap gap-1.5">
              {#each CRON_PRESETS as p}
                <button
                  type="button"
                  onclick={() => (mCronExpr = p.expr)}
                  class={[
                    'px-2 py-1 rounded-md border text-[11px] font-mono cursor-pointer transition-colors',
                    p.expr === mCronExpr.trim()
                      ? 'bg-primary text-primary-foreground border-primary'
                      : 'bg-background text-muted-foreground border-border hover:text-foreground hover:bg-accent',
                  ]}
                  title={p.label}
                >
                  {p.expr}
                </button>
              {/each}
            </div>
          </div>
        {/if}

        {#if !editingJob}
          <label class="inline-flex items-center gap-2 text-muted-foreground cursor-pointer select-none pt-0.5">
            <input type="checkbox" bind:checked={mRunNow} class="rounded border-input accent-primary" />
            <span>创建后立即执行一次</span>
          </label>
        {/if}
      </div>
    {/if}

    <!-- Detect Strategy -->
    <div class="space-y-1.5">
      <div class="text-muted-foreground">探测策略</div>
      <div class="grid grid-cols-1 gap-1.5">
        <label
          class={[
            'flex items-start gap-2 rounded-md border p-2.5 cursor-pointer transition-colors',
            mDetectMode === 'hash' ? 'border-ring bg-accent/40 text-foreground' : 'border-border hover:bg-accent/20 text-muted-foreground',
          ]}
        >
          <input type="radio" name="detect_mode" value="hash" bind:group={mDetectMode} class="mt-0.5 accent-primary" />
          <div>
            <div class="font-medium text-foreground">Hash 探测拉取（推荐）</div>
            <div class="text-[11px] text-muted-foreground">SHA-256 / ETag 未变则跳过写入，避免无意义覆盖</div>
          </div>
        </label>
        <label
          class={[
            'flex items-start gap-2 rounded-md border p-2.5 cursor-pointer transition-colors',
            mDetectMode === 'always' ? 'border-ring bg-accent/40 text-foreground' : 'border-border hover:bg-accent/20 text-muted-foreground',
          ]}
        >
          <input type="radio" name="detect_mode" value="always" bind:group={mDetectMode} class="mt-0.5 accent-primary" />
          <div>
            <div class="font-medium text-foreground">每次强制拉取覆盖</div>
            <div class="text-[11px] text-muted-foreground">每次执行均下载并覆盖目标文件</div>
          </div>
        </label>
      </div>
    </div>

    <!-- Retry Policy -->
    <div class="grid grid-cols-2 gap-2.5">
      <div class="space-y-1">
        <label class="block text-muted-foreground" for="m-retries">失败最大重试次数 (0–10)</label>
        <Input id="m-retries" type="number" min="0" max="10" bind:value={mMaxRetries} />
      </div>
      <div class="space-y-1">
        <label class="block text-muted-foreground" for="m-delay">初始退避间隔（秒，1–300）</label>
        <Input id="m-delay" type="number" min="1" max="300" bind:value={mRetryDelaySec} />
      </div>
    </div>

    <!-- Proxy Configuration -->
    <div class="space-y-1.5">
      <label class="block text-muted-foreground" for="m-proxy">独立网络代理（可选）</label>
      {#if editingJob?.has_proxy}
        <div class="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border bg-muted/40 px-2.5 py-2 text-[11px]">
          <span class="font-mono text-foreground truncate">
            当前代理：{editingJob.proxy_masked || '已配置'}
          </span>
          <label class="inline-flex items-center gap-1.5 text-destructive cursor-pointer select-none shrink-0">
            <input type="checkbox" bind:checked={mClearProxy} class="rounded border-input accent-destructive" />
            <span>清除已配置的代理</span>
          </label>
        </div>
      {/if}
      <Input
        id="m-proxy"
        bind:value={mProxyUrl}
        disabled={mClearProxy}
        placeholder={editingJob?.has_proxy ? '留空保留原代理不变；输入新代理则覆盖' : 'http://127.0.0.1:7890 或 socks5://user:pass@host:1080'}
        class="font-mono text-xs"
      />
    </div>

    {#if mErr}
      <div class="rounded-md border border-red-500/25 bg-red-500/10 px-3 py-2 text-destructive">
        {mErr}
      </div>
    {/if}

    <div class="flex justify-end gap-2 pt-2 border-t border-border">
      <Button variant="ghost" onclick={() => (modalOpen = false)}>取消</Button>
      <Button type="submit" variant="primary" disabled={mSaving || !mUrl.trim() || !mMountId}>
        {mSaving ? '保存中…' : editingJob ? '保存修改' : mMode === 'recurring' ? '创建常驻任务' : '立即发起拉取'}
      </Button>
    </div>
  </form>
</Modal>

<!-- Floating Status Toast -->
{#if toast}
  <div
    role="status"
    class={[
      'fixed bottom-5 right-5 z-50 max-w-sm rounded-[var(--radius)] border px-3.5 py-2.5 shadow-lg text-xs flex items-center gap-2 backdrop-blur-md',
      toast.kind === 'err'
        ? 'border-red-500/30 bg-card/95 text-destructive'
        : 'border-border bg-card/95 text-foreground',
    ]}
  >
    {#if toast.kind === 'err'}
      <CircleAlert size={14} class="shrink-0" />
    {:else}
      <Check size={14} class="text-success shrink-0" />
    {/if}
    <span>{toast.msg}</span>
  </div>
{/if}
