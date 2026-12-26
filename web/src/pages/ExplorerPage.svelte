<script lang="ts">
  import { untrack } from 'svelte';
  import { api, apiPost } from '$lib/api';
  import { appStore } from '$lib/auth.svelte';
  import { copyToClipboard } from '$lib/clipboard';
  import { ensureDirectRawUrl, formatMarkdownShare, getCachedDirectRawUrl, getDirectLinkCapability, invalidateDirectRawUrlCache } from '$lib/direct-link';
  import { router } from '$lib/router.svelte';
  import { uploader } from '$lib/uploader.svelte';
  import { classifyFile, isEditableText, isPreviewable } from '$lib/file-kind';
  import { formatBytes, formatDateTime, formatRelativeTime, joinPath } from '$lib/format';
  import { calcGridRange, calcListRange } from '$lib/virtual';
  import type { Entry, MountInfo } from '$lib/types';
  import Button from '$lib/ui/Button.svelte';
  import Input from '$lib/ui/Input.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import Modal from '$lib/ui/Modal.svelte';
  import Skeleton from '$lib/ui/Skeleton.svelte';
  import FileIcon from '../components/FileIcon.svelte';
  import VersionHistoryModal from '../components/VersionHistoryModal.svelte';
  import PreviewModal from '$lib/preview/PreviewModal.svelte';
  import {
    LayoutGrid,
    List,
    Columns3,
    GalleryHorizontalEnd,
    Upload,
    FolderPlus,
    FilePlus,
    Download,
    KeyRound,
    Link2,
    Trash2,
    Star,
    Search,
    ArrowUpDown,
    PanelRight,
    ChevronRight,
    Archive,
    Pencil,
    Copy,
    RefreshCw,
    Bot,
    FileCode2,
    Check,
    X,
    Globe,
    CloudDownload,
    History,
  } from '@lucide/svelte';

  interface Props {
    mountId: string;
    dirPath: string;
    onSharePaths?: (mountId: string, paths: string[], kind?: 'code' | 'link') => void;
    triggerUpload?: number;
    onConsumedUploadTrigger?: () => void;
  }

  let { mountId, dirPath, onSharePaths, triggerUpload = 0, onConsumedUploadTrigger }: Props = $props();

  type ViewMode = 'grid' | 'list' | 'columns' | 'gallery';
  let view = $state<ViewMode>((localStorage.getItem('cubby-view') as ViewMode) || 'list');
  let sortBy = $state<'name' | 'size' | 'mtime' | 'type'>('name');
  let sortOrder = $state<'asc' | 'desc'>('asc');
  let filterText = $state('');
  let showInspector = $state(false);

  let entries = $state<Entry[]>([]);
  let nextCursor = $state('');
  let loading = $state(false);
  let error = $state('');
  let readOnly = $state(false);

  // Miller Columns state
  let columnsData = $state<{ path: string; entries: Entry[]; selected: string }[]>([]);

  // Selection state (supports click, ctrl/meta, shift, and marquee box select)
  let selectedPaths = $state<Set<string>>(new Set());
  let lastClickedIdx = $state(-1);

  // Virtualization scroll state
  let scrollTop = $state(0);
  let viewportH = $state(600);
  let viewportW = $state(900);
  let containerEl = $state<HTMLDivElement | null>(null);

  // Marquee selection rectangle
  let marquee = $state<{ active: boolean; x1: number; y1: number; x2: number; y2: number }>({
    active: false, x1: 0, y1: 0, x2: 0, y2: 0,
  });

  // External file drag-drop overlay (depth counter prevents flicker / stuck overlay)
  let externalDragDepth = $state(0);
  let externalDragOver = $derived(externalDragDepth > 0);
  let dragOverFolder = $state('');

  // Context menus (entry item OR blank canvas area)
  let ctxMenu = $state<{ open: boolean; mode: 'entry' | 'canvas'; x: number; y: number; entry: Entry | null }>({
    open: false, mode: 'entry', x: 0, y: 0, entry: null,
  });

  // Modals (New Folder / New File / Rename / URL Fetch / File Version History)
  interface FetchTask {
    id: string | number;
    job_id?: number;
    user_id: number;
    url: string;
    mount_id: string;
    path: string;
    filename: string;
    status: 'pending' | 'running' | 'done' | 'success' | 'unchanged' | 'error';
    loaded: number;
    total: number;
    error?: string;
    created_at: number;
    done_at?: number;
  }

  let mkdirOpen = $state(false);
  let newFolderName = $state('');
  let mkdirErr = $state('');
  let newFileOpen = $state(false);
  let newFileName = $state('');
  let newFileErr = $state('');
  let renameOpen = $state(false);
  let renameTarget = $state<Entry | null>(null);
  let renameErr = $state('');

  let fetchOpen = $state(false);
  let fetchUrl = $state('');
  let fetchFilename = $state('');
  let fetchProxyUrl = $state('');
  let fetchHashDetect = $state(true);
  let fetchMaxRetries = $state('3');
  let fetchErr = $state('');
  let fetchSubmitting = $state(false);
  let fetchTasks = $state<FetchTask[]>([]);
  let fetchLoadingTasks = $state(false);
  let prevFetchStatuses = new Map<string, string>();
  let submittedFetchIds = new Set<string>();
  let fetchHasActive = $derived(fetchTasks.some((t) => t.status === 'pending' || t.status === 'running'));

  let versionModalOpen = $state(false);
  let versionTarget = $state<{ mountId: string; path: string; name: string } | null>(null);

  // Request sequence guards against out-of-order navigation responses
  let dirLoadSeq = 0;
  let colLoadSeq = 0;

  // One-click copy toast feedback (with synchronous fallback button if a strict browser blocks async copy)
  let copyToast = $state<{ label: string; text: string; ok: boolean; err?: string } | null>(null);
  let copyToastTimer: ReturnType<typeof setTimeout> | null = null;

  function showCopyToast(t: { label: string; text: string; ok: boolean; err?: string }, duration = 3200) {
    copyToast = t;
    if (copyToastTimer) clearTimeout(copyToastTimer);
    copyToastTimer = setTimeout(() => {
      copyToast = null;
    }, duration);
  }

  async function copyDirectShare(entry: Entry, mode: 'raw' | 'markdown') {
    const cap = getDirectLinkCapability(entry.name, entry.is_dir, entry.mime);
    if (!cap) return;
    const actionLabel = mode === 'raw' ? cap.rawLabel.replace(/^复制\s*/, '') : cap.mdLabel.replace(/^复制\s*/, '');
    try {
      // If cached, copy immediately while user gesture is 100% synchronous
      const cached = getCachedDirectRawUrl(mountId, entry.path);
      if (cached) {
        const text = mode === 'raw' ? cached : formatMarkdownShare(entry.name, cached, cap.mdTemplate);
        const ok = await copyToClipboard(text);
        showCopyToast({ label: ok ? `已复制${actionLabel}` : `已生成${actionLabel}`, text, ok });
        // Refresh cache silently in background (e.g. if slug was updated in SharesPage)
        void ensureDirectRawUrl(mountId, entry.path).catch(() => {});
        return;
      }
      const url = await ensureDirectRawUrl(mountId, entry.path);
      const text = mode === 'raw' ? url : formatMarkdownShare(entry.name, url, cap.mdTemplate);
      const ok = await copyToClipboard(text);
      showCopyToast({ label: ok ? `已复制${actionLabel}` : `已生成${actionLabel}，请点击复制`, text, ok }, ok ? 3200 : 6000);
    } catch (e) {
      showCopyToast({
        label: '生成直链失败',
        text: '',
        ok: false,
        err: e instanceof Error ? e.message : '操作失败',
      }, 4000);
    }
  }
  let renameValue = $state('');

  // Preview modal (tracked by file path so mtime sorting on save never jumps files)
  let previewOpen = $state(false);
  let previewPath = $state('');

  let fileInputEl = $state<HTMLInputElement | null>(null);

  let activeMount = $derived<MountInfo | undefined>(appStore.mounts.find((m) => m.id === mountId));
  let breadcrumbs = $derived(dirPath ? dirPath.split('/').filter(Boolean) : []);

  let filteredEntries = $derived.by(() => {
    const kw = filterText.trim().toLowerCase();
    if (!kw) return entries;
    return entries.filter((e) => e.name.toLowerCase().includes(kw));
  });

  let previewableFiles = $derived.by(() => {
    const source = view === 'columns' ? columnsData.flatMap((c) => c.entries) : filteredEntries;
    const seen = new Set<string>();
    return source.filter((e) => {
      if (e.is_dir || seen.has(e.path)) return false;
      seen.add(e.path);
      return isPreviewable(classifyFile(e.name, false, e.mime));
    });
  });

  let previewIndex = $derived(previewPath ? previewableFiles.findIndex((f) => f.path === previewPath) : -1);
  let activePreviewEntry = $derived(previewIndex >= 0 ? previewableFiles[previewIndex] : null);

  let primarySelected = $derived.by(() => {
    const first = [...selectedPaths][0];
    if (!first) return null;
    if (view === 'columns') {
      for (const col of columnsData) {
        const found = col.entries.find((e) => e.path === first);
        if (found) return found;
      }
    }
    return filteredEntries.find((e) => e.path === first) || entries.find((e) => e.path === first) || null;
  });

  // Virtual ranges
  const LIST_ROW_H = 40;
  let listRange = $derived(calcListRange(filteredEntries.length, LIST_ROW_H, scrollTop, viewportH, 8));
  let visibleList = $derived(filteredEntries.slice(listRange.startIndex, listRange.endIndex));

  const GRID_CELL_W = 148;
  const GRID_ROW_H = 142;
  const GRID_GAP = 10;
  let gridRange = $derived(calcGridRange(filteredEntries.length, viewportW - 32, GRID_CELL_W, GRID_ROW_H, GRID_GAP, scrollTop, viewportH, 2));
  let visibleGrid = $derived(filteredEntries.slice(gridRange.startIndex, gridRange.endIndex));

  let galleryItems = $derived(filteredEntries.filter((e) => !e.is_dir));

  function setView(v: ViewMode) {
    view = v;
    lastClickedIdx = -1;
    localStorage.setItem('cubby-view', v);
    if (v === 'columns') void loadColumns(dirPath);
  }

  function rawUrl(p: string, inline = false): string {
    const q = new URLSearchParams({ path: p });
    if (inline) q.set('inline', '1');
    return `/api/fs/${encodeURIComponent(mountId)}/raw?${q}`;
  }

  function thumbUrl(p: string, size = 256): string {
    const q = new URLSearchParams({ path: p, size: String(size) });
    return `/api/fs/${encodeURIComponent(mountId)}/thumb?${q}`;
  }

  function zipUrl(paths: string[]): string {
    const q = new URLSearchParams();
    for (const p of paths) q.append('path', p);
    return `/api/fs/${encodeURIComponent(mountId)}/zip?${q}`;
  }

  async function loadDir(append = false) {
    if (!mountId) return;
    const seq = ++dirLoadSeq;
    const targetMount = mountId;
    const targetDir = dirPath;
    loading = !append;
    error = '';
    try {
      const q = new URLSearchParams({ path: targetDir, sort: sortBy, order: sortOrder, limit: '500' });
      if (append && nextCursor) q.set('cursor', nextCursor);
      const res = await api<{
        entries: Entry[];
        next: string;
        read_only: boolean;
      }>(`/api/fs/${encodeURIComponent(targetMount)}/list?${q}`);
      if (seq !== dirLoadSeq) return;
      entries = append ? [...entries, ...(res.entries || [])] : res.entries || [];
      nextCursor = res.next || '';
      readOnly = !!res.read_only;
      if (!append) {
        selectedPaths = new Set();
        lastClickedIdx = -1;
      }
    } catch (e) {
      if (seq !== dirLoadSeq) return;
      if (!appStore.user && e instanceof Error && (e.message.includes('authentication') || e.message.includes('401'))) {
        router.replace('/login');
        return;
      }
      error = e instanceof Error ? e.message : '加载目录失败';
      if (!append) entries = [];
    } finally {
      if (seq === dirLoadSeq) loading = false;
    }
  }

  async function loadColumns(targetDir: string) {
    if (!mountId) return;
    const seq = ++colLoadSeq;
    const targetMount = mountId;
    const parts = targetDir ? targetDir.split('/').filter(Boolean) : [];
    const paths = [''];
    let acc = '';
    for (const seg of parts) {
      acc = acc ? `${acc}/${seg}` : seg;
      paths.push(acc);
    }
    const cols: { path: string; entries: Entry[]; selected: string }[] = [];
    for (let i = 0; i < paths.length; i++) {
      const p = paths[i];
      try {
        const res = await api<{ entries: Entry[] }>(
          `/api/fs/${encodeURIComponent(targetMount)}/list?path=${encodeURIComponent(p)}&sort=${sortBy}&order=${sortOrder}&limit=300`,
        );
        if (seq !== colLoadSeq) return;
        cols.push({ path: p, entries: res.entries || [], selected: paths[i + 1] || '' });
      } catch {
        if (seq !== colLoadSeq) return;
        break;
      }
    }
    if (seq !== colLoadSeq) return;
    columnsData = cols;
  }

  async function refresh() {
    await Promise.all([
      loadDir(false),
      view === 'columns' ? loadColumns(dirPath) : Promise.resolve(),
    ]);
  }

  $effect(() => {
    void mountId;
    void dirPath;
    filterText = '';
    scrollTop = 0;
    previewOpen = false;
    previewPath = '';
    versionModalOpen = false;
    untrack(() => {
      if (containerEl) containerEl.scrollTop = 0;
    });
  });

  $effect(() => {
    void mountId;
    void dirPath;
    void sortBy;
    void sortOrder;
    void loadDir(false);
    if (untrack(() => view) === 'columns') void loadColumns(dirPath);
  });

  $effect(() => {
    const currentMount = mountId;
    const handler = (changedMount: string) => {
      if (changedMount === currentMount) void refresh();
    };
    uploader.onMountChanged = handler;
    return () => {
      if (uploader.onMountChanged === handler) {
        uploader.onMountChanged = undefined;
      }
    };
  });

  $effect(() => {
    return () => {
      if (copyToastTimer) {
        clearTimeout(copyToastTimer);
        copyToastTimer = null;
      }
    };
  });

  $effect(() => {
    if (triggerUpload > 0) {
      fileInputEl?.click();
      onConsumedUploadTrigger?.();
    }
  });

  function navigateTo(p: string) {
    const clean = p.replace(/^\/+|\/+$/g, '');
    router.push(clean ? `/files/${encodeURIComponent(mountId)}/${clean.split('/').map(encodeURIComponent).join('/')}` : `/files/${encodeURIComponent(mountId)}`);
  }

  function openEntry(entry: Entry) {
    if (entry.is_dir) {
      navigateTo(entry.path);
      return;
    }
    const idx = previewableFiles.findIndex((f) => f.path === entry.path);
    if (idx >= 0) {
      previewPath = entry.path;
      previewOpen = true;
    } else {
      window.open(rawUrl(entry.path, false), '_blank');
    }
  }

  function handleSelect(e: MouseEvent, entry: Entry, idx: number, list: Entry[] = filteredEntries) {
    const next = new Set(selectedPaths);
    if (e.shiftKey && lastClickedIdx >= 0) {
      const lo = Math.max(0, Math.min(lastClickedIdx, idx));
      const hi = Math.min(list.length - 1, Math.max(lastClickedIdx, idx));
      for (let i = lo; i <= hi; i++) {
        if (list[i]) next.add(list[i].path);
      }
    } else if (e.metaKey || e.ctrlKey) {
      if (next.has(entry.path)) next.delete(entry.path);
      else next.add(entry.path);
      lastClickedIdx = idx;
    } else {
      next.clear();
      next.add(entry.path);
      lastClickedIdx = idx;
    }
    selectedPaths = next;
  }

  function handleMarqueeStart(e: MouseEvent) {
    if (e.button !== 0 || view === 'columns') return;
    const target = e.target as HTMLElement;
    if (target.closest('[data-entry-item]') || target.closest('button') || target.closest('input')) return;
    if (!containerEl) return;
    const rect = containerEl.getBoundingClientRect();
    const x = e.clientX - rect.left;
    const y = e.clientY - rect.top + containerEl.scrollTop;
    marquee = { active: true, x1: x, y1: y, x2: x, y2: y };
    if (!e.ctrlKey && !e.metaKey && !e.shiftKey) {
      selectedPaths = new Set();
    }
  }

  function handleMarqueeMove(e: MouseEvent) {
    if (!marquee.active || !containerEl) return;
    const rect = containerEl.getBoundingClientRect();
    marquee = {
      ...marquee,
      x2: e.clientX - rect.left,
      y2: e.clientY - rect.top + containerEl.scrollTop,
    };
    const left = Math.min(marquee.x1, marquee.x2);
    const right = Math.max(marquee.x1, marquee.x2);
    const top = Math.min(marquee.y1, marquee.y2);
    const bottom = Math.max(marquee.y1, marquee.y2);

    const els = containerEl.querySelectorAll<HTMLElement>('[data-entry-path]');
    const next = new Set<string>();
    for (const el of els) {
      const er = el.getBoundingClientRect();
      const ex1 = er.left - rect.left;
      const ex2 = er.right - rect.left;
      const ey1 = er.top - rect.top + containerEl.scrollTop;
      const ey2 = er.bottom - rect.top + containerEl.scrollTop;
      if (ex1 < right && ex2 > left && ey1 < bottom && ey2 > top) {
        const p = el.dataset.entryPath;
        if (p) next.add(p);
      }
    }
    selectedPaths = next;
  }

  function handleMarqueeEnd() {
    if (marquee.active) marquee = { ...marquee, active: false };
  }

  function startFileDrag(e: DragEvent, entry: Entry) {
    e.dataTransfer?.setData(
      'application/x-cubby-file',
      JSON.stringify({ mountId, path: entry.path, name: entry.name, isDir: entry.is_dir }),
    );
    e.dataTransfer!.effectAllowed = 'copyMove';
  }

  async function handleFolderDrop(e: DragEvent, folder: Entry) {
    e.preventDefault();
    e.stopPropagation();
    dragOverFolder = '';
    externalDragDepth = 0;
    if (readOnly) return;

    const raw = e.dataTransfer?.getData('application/x-cubby-file');
    if (raw) {
      try {
        const item = JSON.parse(raw) as { mountId: string; path: string; name: string; isDir?: boolean };
        if (item.mountId === mountId && item.path !== folder.path) {
          const destPath = joinPath(folder.path, item.name);
          await apiPost(`/api/fs/${encodeURIComponent(mountId)}/move`, {
            from: item.path,
            to: destPath,
          });
          invalidateDirectRawUrlCache(mountId, item.path);
          invalidateDirectRawUrlCache(mountId, destPath);
          if (item.isDir) invalidateDirectRawUrlCache();
          await refresh();
        }
      } catch (err) {
        showCopyToast({
          label: '移动失败',
          text: '',
          ok: false,
          err: err instanceof Error ? err.message : '操作失败',
        }, 4000);
      }
      return;
    }
    if (e.dataTransfer?.files?.length && activeMount) {
      await uploader.enqueueFiles(activeMount, folder.path, e.dataTransfer.files);
    }
  }

  async function handleExternalDrop(e: DragEvent) {
    e.preventDefault();
    externalDragDepth = 0;
    if (readOnly || !activeMount) return;
    if (e.dataTransfer?.files?.length) {
      await uploader.enqueueFiles(activeMount, dirPath, e.dataTransfer.files);
    }
  }

  async function createFolder() {
    const name = newFolderName.trim();
    if (!name) return;
    mkdirErr = '';
    try {
      await apiPost(`/api/fs/${encodeURIComponent(mountId)}/mkdir`, { path: joinPath(dirPath, name) });
      mkdirOpen = false;
      newFolderName = '';
      await refresh();
    } catch (e) {
      mkdirErr = e instanceof Error ? e.message : '新建文件夹失败';
    }
  }

  async function createBlankFile() {
    const name = newFileName.trim();
    if (!name) return;
    newFileErr = '';
    try {
      const fullPath = joinPath(dirPath, name);
      const res = await fetch(`/api/fs/${encodeURIComponent(mountId)}/file?path=${encodeURIComponent(fullPath)}`, {
        method: 'PUT',
        credentials: 'same-origin',
        headers: { 'X-Cubby': '1', 'Content-Type': 'text/plain; charset=utf-8' },
        body: '',
      });
      if (!res.ok) {
        const j = await res.json().catch(() => ({}));
        throw new Error(j.error || `新建文件失败 (${res.status})`);
      }
      newFileOpen = false;
      newFileName = '';
      await refresh();
    } catch (e) {
      newFileErr = e instanceof Error ? e.message : '新建文件失败';
    }
  }

  async function doRename() {
    if (!renameTarget) return;
    const nextName = renameValue.trim();
    if (!nextName || nextName === renameTarget.name) {
      renameOpen = false;
      return;
    }
    renameErr = '';
    try {
      const oldPath = renameTarget.path;
      const parent = oldPath.includes('/') ? oldPath.slice(0, oldPath.lastIndexOf('/')) : '';
      const newPath = joinPath(parent, nextName);
      await apiPost(`/api/fs/${encodeURIComponent(mountId)}/move`, {
        from: oldPath,
        to: newPath,
      });
      invalidateDirectRawUrlCache(mountId, oldPath);
      invalidateDirectRawUrlCache(mountId, newPath);
      if (renameTarget.is_dir) invalidateDirectRawUrlCache();
      renameOpen = false;
      await refresh();
    } catch (e) {
      renameErr = e instanceof Error ? e.message : '重命名失败';
    }
  }

  async function duplicateEntry(entry: Entry) {
    try {
      const parent = entry.path.includes('/') ? entry.path.slice(0, entry.path.lastIndexOf('/')) : '';
      const dot = entry.name.lastIndexOf('.');
      const copyName = dot > 0 ? `${entry.name.slice(0, dot)}_copy${entry.name.slice(dot)}` : `${entry.name}_copy`;
      await apiPost(`/api/fs/${encodeURIComponent(mountId)}/copy`, {
        from: entry.path,
        to: joinPath(parent, copyName),
      });
      await refresh();
    } catch (e) {
      showCopyToast({
        label: '复制副本失败',
        text: '',
        ok: false,
        err: e instanceof Error ? e.message : '操作失败',
      }, 4000);
    }
  }

  $effect(() => {
    if (!fetchOpen || !fetchHasActive) return;
    let cancelled = false;
    const timer = setInterval(() => {
      if (!cancelled) void loadFetchTasks(false);
    }, 1500);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  });

  function openVersionHistory(entry: Entry) {
    versionTarget = { mountId, path: entry.path, name: entry.name };
    versionModalOpen = true;
  }

  function isFetchDoneStatus(status: string): boolean {
    return status === 'done' || status === 'success' || status === 'unchanged';
  }

  async function loadFetchTasks(initial = false) {
    if (initial) fetchLoadingTasks = true;
    try {
      const res = await api<{ tasks: FetchTask[] }>('/api/fetch/tasks');
      const list = res.tasks || [];
      let completedNow = false;
      for (const t of list) {
        const key = String(t.id);
        const prev = prevFetchStatuses.get(key);
        if (
          isFetchDoneStatus(t.status) &&
          (prev === 'pending' || prev === 'running' || submittedFetchIds.has(key))
        ) {
          completedNow = true;
          submittedFetchIds.delete(key);
        }
        prevFetchStatuses.set(key, t.status);
      }
      fetchTasks = list;
      if (completedNow) {
        void refresh();
      }
    } catch {
      // keep existing task list visible
    } finally {
      if (initial) fetchLoadingTasks = false;
    }
  }

  function openFetchModal() {
    fetchErr = '';
    fetchOpen = true;
    void loadFetchTasks(true);
  }

  async function submitFetchUrl() {
    const url = fetchUrl.trim();
    if (!url) return;
    fetchSubmitting = true;
    fetchErr = '';
    const parsedRetries = Number.parseInt(String(fetchMaxRetries).trim(), 10);
    const maxRetries = Number.isFinite(parsedRetries) ? Math.max(0, Math.min(10, parsedRetries)) : 3;
    try {
      const rawTask = await apiPost<FetchTask>(`/api/fs/${encodeURIComponent(mountId)}/fetch`, {
        url,
        dir: dirPath,
        filename: fetchFilename.trim(),
        detect_mode: fetchHashDetect ? 'hash' : 'always',
        max_retries: maxRetries,
        proxy_url: fetchProxyUrl.trim(),
      });
      const task: FetchTask = {
        ...rawTask,
        url: rawTask.url || url,
        mount_id: rawTask.mount_id || mountId,
        path: rawTask.path || dirPath,
        filename: rawTask.filename || fetchFilename.trim(),
        loaded: rawTask.loaded ?? 0,
        total: rawTask.total ?? 0,
        status: rawTask.status || 'running',
        created_at: rawTask.created_at || Math.floor(Date.now() / 1000),
      };
      fetchUrl = '';
      fetchFilename = '';
      const key = String(task.id);
      prevFetchStatuses.set(key, task.status);
      fetchTasks = [task, ...fetchTasks.filter((t) => String(t.id) !== key)];
      if (isFetchDoneStatus(task.status)) {
        submittedFetchIds.delete(key);
        void refresh();
      } else {
        submittedFetchIds.add(key);
      }
    } catch (e) {
      fetchErr = e instanceof Error ? e.message : '发起 URL 拉取失败';
    } finally {
      fetchSubmitting = false;
    }
  }

  async function deleteSelected(paths?: string[]) {
    const list = paths || [...selectedPaths];
    if (list.length === 0) return;
    if (!confirm(`确定将选中的 ${list.length} 个项目移入回收站吗？（可在回收站中随时还原，30 天后自动清理）`)) return;
    try {
      await apiPost(`/api/fs/${encodeURIComponent(mountId)}/delete`, { paths: list });
      let hadDir = false;
      for (const p of list) {
        invalidateDirectRawUrlCache(mountId, p);
        const ent = entries.find((e) => e.path === p) || columnsData.flatMap((c) => c.entries).find((e) => e.path === p);
        if (!ent || ent.is_dir) hadDir = true;
      }
      if (hadDir) invalidateDirectRawUrlCache();
      selectedPaths = new Set();
      showCopyToast({ label: '已移入回收站', text: '', ok: true }, 2800);
      await refresh();
    } catch (e) {
      showCopyToast({
        label: '删除失败',
        text: '',
        ok: false,
        err: e instanceof Error ? e.message : '操作失败',
      }, 4000);
    }
  }

  function openContext(e: MouseEvent, entry: Entry) {
    e.preventDefault();
    e.stopPropagation();
    if (!selectedPaths.has(entry.path)) {
      selectedPaths = new Set([entry.path]);
    }
    ctxMenu = {
      open: true,
      mode: 'entry',
      x: Math.max(8, Math.min(e.clientX, window.innerWidth - 224)),
      y: Math.max(8, Math.min(e.clientY, window.innerHeight - 390)),
      entry,
    };
  }

  function openCanvasContext(e: MouseEvent) {
    const target = e.target as HTMLElement;
    if (target.closest('[data-entry-item]')) return;
    e.preventDefault();
    ctxMenu = {
      open: true,
      mode: 'canvas',
      x: Math.max(8, Math.min(e.clientX, window.innerWidth - 208)),
      y: Math.max(8, Math.min(e.clientY, window.innerHeight - 250)),
      entry: null,
    };
  }

  function toggleSort(col: 'name' | 'size' | 'mtime' | 'type') {
    if (sortBy === col) sortOrder = sortOrder === 'asc' ? 'desc' : 'asc';
    else {
      sortBy = col;
      sortOrder = 'asc';
    }
  }
</script>

<svelte:window
  onmouseup={handleMarqueeEnd}
  onmousemove={handleMarqueeMove}
  ondragend={() => { externalDragDepth = 0; dragOverFolder = ''; }}
  onclick={() => { if (ctxMenu.open) ctxMenu = { ...ctxMenu, open: false }; }}
  onkeydown={(e) => {
    if (e.key === 'Escape' && ctxMenu.open) ctxMenu = { ...ctxMenu, open: false };
  }}
/>

<input
  bind:this={fileInputEl}
  type="file"
  multiple
  class="hidden"
  onchange={(e) => {
    const fl = (e.currentTarget as HTMLInputElement).files;
    if (fl?.length && activeMount) void uploader.enqueueFiles(activeMount, dirPath, fl);
    (e.currentTarget as HTMLInputElement).value = '';
  }}
/>

<div
  class="flex flex-col flex-1 min-h-0 relative"
  role="region"
  aria-label="文件浏览器"
  ondragenter={(e) => {
    if (e.dataTransfer?.types.includes('Files')) {
      e.preventDefault();
      externalDragDepth++;
    }
  }}
  ondragover={(e) => {
    if (e.dataTransfer?.types.includes('Files')) {
      e.preventDefault();
    }
  }}
  ondragleave={() => {
    if (externalDragDepth > 0) externalDragDepth = Math.max(0, externalDragDepth - 1);
  }}
  ondrop={handleExternalDrop}
>
  <!-- Top Toolbar & Breadcrumbs -->
  <header class="flex flex-wrap items-center justify-between gap-2 border-b border-border px-4 py-2 bg-card shrink-0">
    <!-- Breadcrumbs -->
    <div class="flex items-center gap-1 text-sm min-w-0 overflow-x-auto">
      <button
        type="button"
        onclick={() => navigateTo('')}
        class="font-medium text-foreground hover:bg-accent px-1.5 py-0.5 rounded cursor-pointer shrink-0 flex items-center gap-1.5"
      >
        <span>{activeMount?.name || mountId}</span>
        {#if readOnly}<Badge variant="warning">只读</Badge>{/if}
      </button>
      {#each breadcrumbs as seg, i}
        {@const segPath = breadcrumbs.slice(0, i + 1).join('/')}
        <ChevronRight size={14} class="text-muted-foreground shrink-0" />
        <button
          type="button"
          onclick={() => navigateTo(segPath)}
          class="text-muted-foreground hover:text-foreground hover:bg-accent px-1.5 py-0.5 rounded cursor-pointer truncate max-w-40"
        >
          {seg}
        </button>
      {/each}
    </div>

    <!-- Right Controls -->
    <div class="flex items-center gap-1.5">
      <!-- Filter -->
      <div class="relative hidden sm:block">
        <Search size={13} class="absolute left-2.5 top-1/2 -translate-y-1/2 text-muted-foreground pointer-events-none" />
        <input
          bind:value={filterText}
          placeholder="筛选当前目录…"
          class="h-7.5 w-40 focus:w-52 transition-all rounded-md border border-input bg-background pl-7 pr-2.5 text-xs outline-none focus:ring-2 focus:ring-ring"
        />
      </div>

      <!-- 4 View Switcher -->
      <div class="inline-flex items-center rounded-md border border-border bg-muted/50 p-0.5">
        <button
          type="button"
          onclick={() => setView('grid')}
          title="图标视图"
          class={['p-1.5 rounded cursor-pointer', view === 'grid' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground']}
        ><LayoutGrid size={14} /></button>
        <button
          type="button"
          onclick={() => setView('list')}
          title="列表视图"
          class={['p-1.5 rounded cursor-pointer', view === 'list' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground']}
        ><List size={14} /></button>
        <button
          type="button"
          onclick={() => setView('columns')}
          title="分栏视图 (Miller Columns)"
          class={['p-1.5 rounded cursor-pointer', view === 'columns' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground']}
        ><Columns3 size={14} /></button>
        <button
          type="button"
          onclick={() => setView('gallery')}
          title="画廊视图"
          class={['p-1.5 rounded cursor-pointer', view === 'gallery' ? 'bg-card text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground']}
        ><GalleryHorizontalEnd size={14} /></button>
      </div>

      <!-- Sort -->
      <Button
        size="sm"
        variant="outline"
        onclick={() => {
          const cols: ('name' | 'size' | 'mtime' | 'type')[] = ['name', 'size', 'mtime', 'type'];
          const next = cols[(cols.indexOf(sortBy) + 1) % cols.length];
          toggleSort(next);
        }}
        title="切换排序方式"
      >
        <ArrowUpDown size={13} />
        <span class="hidden md:inline">{sortBy === 'name' ? '名称' : sortBy === 'size' ? '大小' : sortBy === 'mtime' ? '时间' : '类型'}</span>
      </Button>

      <Button size="icon" variant="ghost" onclick={() => void refresh()} title="刷新"><RefreshCw size={14} /></Button>
      <Button size="icon" variant={showInspector ? 'secondary' : 'ghost'} onclick={() => (showInspector = !showInspector)} title="详情面板">
        <PanelRight size={14} />
      </Button>

      {#if !readOnly && appStore.user}
        <Button size="sm" variant="outline" onclick={() => { mkdirErr = ''; newFolderName = ''; mkdirOpen = true; }} title="新建文件夹">
          <FolderPlus size={14} />
        </Button>
        <Button size="sm" variant="outline" onclick={openFetchModal} title="从 URL 离线拉取">
          <Globe size={14} />
        </Button>
        <Button size="sm" variant="primary" onclick={() => fileInputEl?.click()}>
          <Upload size={13} /> 上传
        </Button>
      {/if}
    </div>
  </header>

  <!-- Main Content + Collapsible Inspector -->
  <div class="flex flex-1 min-h-0 overflow-hidden">
    <!-- File Area -->
    <div
      bind:this={containerEl}
      bind:clientHeight={viewportH}
      bind:clientWidth={viewportW}
      onscroll={(e) => (scrollTop = (e.currentTarget as HTMLDivElement).scrollTop)}
      onmousedown={handleMarqueeStart}
      oncontextmenu={openCanvasContext}
      class="flex-1 min-w-0 overflow-auto relative select-none"
      role="presentation"
    >
      {#if loading}
        <div class="p-4 space-y-2">
          {#each Array(8) as _}
            <Skeleton class="h-9 w-full" />
          {/each}
        </div>
      {:else if error}
        <div class="p-12 text-center text-sm text-destructive">{error}</div>
      {:else if filteredEntries.length === 0 && view !== 'columns'}
        <div class="flex flex-col items-center justify-center py-24 text-center space-y-2 text-muted-foreground">
          <div class="text-sm font-medium text-foreground">此目录为空</div>
          <p class="text-xs">{readOnly ? '只读目录' : '将文件拖放至此区域即可直接上传，或点击右上角“上传”按钮'}</p>
        </div>
      {:else if view === 'list'}
        <!-- Virtualized List View -->
        <div class="min-w-[540px]">
          <div class="sticky top-0 z-10 grid grid-cols-[1fr_100px_140px_70px] items-center border-b border-border bg-surface/95 backdrop-blur-xs px-4 h-8 text-[11px] font-medium text-muted-foreground">
            <button type="button" onclick={() => toggleSort('name')} class="text-left cursor-pointer hover:text-foreground">名称</button>
            <button type="button" onclick={() => toggleSort('size')} class="text-right cursor-pointer hover:text-foreground">大小</button>
            <button type="button" onclick={() => toggleSort('mtime')} class="text-right cursor-pointer hover:text-foreground">修改时间</button>
            <span class="text-right">操作</span>
          </div>
          <div style={`height:${listRange.totalHeight}px; position:relative;`}>
            <div style={`transform:translateY(${listRange.offsetTop}px)`}>
              {#each visibleList as entry, vi (entry.path)}
                {@const absIdx = listRange.startIndex + vi}
                {@const isSel = selectedPaths.has(entry.path)}
                <div
                  data-entry-item="1"
                  data-entry-path={entry.path}
                  draggable="true"
                  ondragstart={(e) => startFileDrag(e, entry)}
                  ondragover={(e) => { if (entry.is_dir) { e.preventDefault(); dragOverFolder = entry.path; } }}
                  ondragleave={() => { if (dragOverFolder === entry.path) dragOverFolder = ''; }}
                  ondrop={(e) => { if (entry.is_dir) void handleFolderDrop(e, entry); }}
                  onclick={(e) => handleSelect(e, entry, absIdx, filteredEntries)}
                  ondblclick={() => openEntry(entry)}
                  oncontextmenu={(e) => openContext(e, entry)}
                  onkeydown={(e) => { if (e.key === 'Enter') openEntry(entry); }}
                  role="row"
                  tabindex="0"
                  style={`height:${LIST_ROW_H}px`}
                  class={[
                    'grid grid-cols-[1fr_100px_140px_70px] items-center px-4 border-b border-border/50 text-sm cursor-default transition-colors',
                    dragOverFolder === entry.path ? 'ring-2 ring-inset ring-info bg-blue-500/10' :
                    isSel ? 'bg-selection/10 text-foreground' : 'hover:bg-accent/60',
                  ]}
                >
                  <div class="flex items-center gap-2.5 min-w-0 pr-2">
                    <FileIcon name={entry.name} isDir={entry.is_dir} mime={entry.mime} size={17} />
                    <span class="truncate">{entry.name}</span>
                  </div>
                  <div class="text-right text-xs font-mono text-muted-foreground">
                    {entry.is_dir ? '—' : formatBytes(entry.size)}
                  </div>
                  <div class="text-right text-xs text-muted-foreground">
                    {formatRelativeTime(entry.mod_time)}
                  </div>
                  <div class="flex items-center justify-end gap-1">
                    {#if appStore.user}
                      <button
                        type="button"
                        onclick={(e) => { e.stopPropagation(); void appStore.toggleStar(mountId, entry.path); }}
                        class="p-1 rounded hover:bg-accent cursor-pointer"
                        title="收藏"
                      >
                        <Star size={13} class={appStore.isStarred(mountId, entry.path) ? 'text-amber-500 fill-amber-500' : 'text-muted-foreground'} />
                      </button>
                    {/if}
                    {#if !entry.is_dir}
                      <a
                        href={rawUrl(entry.path)}
                        download={entry.name}
                        onclick={(e) => e.stopPropagation()}
                        class="p-1 rounded hover:bg-accent text-muted-foreground hover:text-foreground"
                        title="下载"
                      >
                        <Download size={13} />
                      </a>
                    {/if}
                  </div>
                </div>
              {/each}
            </div>
          </div>
        </div>
      {:else if view === 'grid'}
        <!-- Virtualized Icons Grid View -->
        <div class="p-4">
          <div style={`height:${gridRange.totalHeight}px; position:relative;`}>
            <div
              class="grid"
              style={`transform:translateY(${gridRange.offsetTop}px); grid-template-columns: repeat(${gridRange.columns}, minmax(0, 1fr)); gap:${GRID_GAP}px;`}
            >
              {#each visibleGrid as entry, vi (entry.path)}
                {@const absIdx = gridRange.startIndex + vi}
                {@const isSel = selectedPaths.has(entry.path)}
                {@const kind = classifyFile(entry.name, entry.is_dir, entry.mime)}
                <div
                  data-entry-item="1"
                  data-entry-path={entry.path}
                  draggable="true"
                  ondragstart={(e) => startFileDrag(e, entry)}
                  ondragover={(e) => { if (entry.is_dir) { e.preventDefault(); dragOverFolder = entry.path; } }}
                  ondragleave={() => { if (dragOverFolder === entry.path) dragOverFolder = ''; }}
                  ondrop={(e) => { if (entry.is_dir) void handleFolderDrop(e, entry); }}
                  onclick={(e) => handleSelect(e, entry, absIdx, filteredEntries)}
                  ondblclick={() => openEntry(entry)}
                  oncontextmenu={(e) => openContext(e, entry)}
                  onkeydown={(e) => { if (e.key === 'Enter') openEntry(entry); }}
                  role="gridcell"
                  tabindex="0"
                  style={`height:${GRID_ROW_H}px`}
                  class={[
                    'flex flex-col items-center justify-between rounded-[var(--radius)] border p-2.5 text-center cursor-default transition-colors',
                    dragOverFolder === entry.path ? 'border-info bg-blue-500/10' :
                    isSel ? 'border-ring bg-selection/10' : 'border-transparent hover:bg-accent/70 hover:border-border',
                  ]}
                >
                  <div class="flex-1 w-full flex items-center justify-center overflow-hidden rounded-md bg-muted/40">
                    {#if kind === 'image'}
                      <img
                        src={activeMount?.caps?.thumbnails ? thumbUrl(entry.path, 256) : rawUrl(entry.path, true)}
                        alt={entry.name}
                        loading="lazy"
                        class="h-full w-full object-cover"
                      />
                    {:else}
                      <FileIcon name={entry.name} isDir={entry.is_dir} mime={entry.mime} size={36} />
                    {/if}
                  </div>
                  <div class="w-full pt-2">
                    <div class="text-xs font-medium truncate">{entry.name}</div>
                    <div class="text-[10px] text-muted-foreground font-mono">
                      {entry.is_dir ? '文件夹' : formatBytes(entry.size)}
                    </div>
                  </div>
                </div>
              {/each}
            </div>
          </div>
        </div>
      {:else if view === 'columns'}
        <!-- Finder Miller Columns View -->
        <div class="flex h-full overflow-x-auto divide-x divide-border">
          {#each columnsData as col, ci}
            <div class="w-60 shrink-0 h-full overflow-y-auto p-1.5 space-y-0.5 bg-background">
              {#each col.entries as entry (entry.path)}
                {@const isColSel = col.selected === entry.path || selectedPaths.has(entry.path)}
                <button
                  type="button"
                  onclick={() => {
                    selectedPaths = new Set([entry.path]);
                    if (entry.is_dir) {
                      navigateTo(entry.path);
                    } else {
                      showInspector = true;
                    }
                  }}
                  ondblclick={() => openEntry(entry)}
                  oncontextmenu={(e) => openContext(e, entry)}
                  class={[
                    'w-full flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-md text-xs text-left cursor-pointer transition-colors',
                    isColSel ? 'bg-primary text-primary-foreground' : 'hover:bg-accent',
                  ]}
                >
                  <span class="flex items-center gap-2 min-w-0">
                    <FileIcon name={entry.name} isDir={entry.is_dir} mime={entry.mime} size={15} />
                    <span class="truncate">{entry.name}</span>
                  </span>
                  {#if entry.is_dir}<ChevronRight size={13} class="shrink-0 opacity-60" />{/if}
                </button>
              {/each}
              {#if col.entries.length === 0}
                <div class="py-10 text-center text-xs text-muted-foreground">空目录</div>
              {/if}
            </div>
          {/each}
        </div>
      {:else if view === 'gallery'}
        <!-- Photo & Media Gallery View -->
        <div class="p-4 grid grid-cols-2 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6 gap-3">
          {#each galleryItems as entry, i (entry.path)}
            {@const kind = classifyFile(entry.name, false, entry.mime)}
            {@const isSel = selectedPaths.has(entry.path)}
            <div
              data-entry-item="1"
              data-entry-path={entry.path}
              onclick={(e) => handleSelect(e, entry, i, galleryItems)}
              ondblclick={() => openEntry(entry)}
              oncontextmenu={(e) => openContext(e, entry)}
              onkeydown={(e) => { if (e.key === 'Enter') openEntry(entry); }}
              role="button"
              tabindex="0"
              class={[
                'group relative aspect-square rounded-[var(--radius)] border overflow-hidden bg-muted/40 cursor-pointer',
                isSel ? 'ring-2 ring-ring border-ring' : 'border-border hover:border-ring',
              ]}
            >
              {#if kind === 'image'}
                <img
                  src={activeMount?.caps?.thumbnails ? thumbUrl(entry.path, 512) : rawUrl(entry.path, true)}
                  alt={entry.name}
                  loading="lazy"
                  class="h-full w-full object-cover transition-transform duration-200 group-hover:scale-105"
                />
              {:else}
                <div class="h-full w-full flex flex-col items-center justify-center gap-2 p-3">
                  <FileIcon name={entry.name} isDir={false} mime={entry.mime} size={40} />
                  <span class="text-xs text-muted-foreground truncate max-w-full">{entry.name}</span>
                </div>
              {/if}
              <div class="absolute inset-x-0 bottom-0 bg-gradient-to-t from-black/75 via-black/35 to-transparent p-2 text-white opacity-0 group-hover:opacity-100 transition-opacity">
                <div class="text-xs font-medium truncate">{entry.name}</div>
                <div class="text-[10px] opacity-80 font-mono">{formatBytes(entry.size)}</div>
              </div>
            </div>
          {/each}
        </div>
      {/if}

      {#if nextCursor}
        <div class="py-4 text-center">
          <Button variant="outline" size="sm" onclick={() => loadDir(true)}>加载更多</Button>
        </div>
      {/if}

      <!-- Marquee selection overlay -->
      {#if marquee.active}
        <div
          class="pointer-events-none absolute z-30 border border-info bg-blue-500/15 rounded-xs"
          style={`left:${Math.min(marquee.x1, marquee.x2)}px;top:${Math.min(marquee.y1, marquee.y2)}px;width:${Math.abs(marquee.x2 - marquee.x1)}px;height:${Math.abs(marquee.y2 - marquee.y1)}px;`}
        ></div>
      {/if}
    </div>

    <!-- Collapsible Inspector Detail Panel (desktop sidebar + mobile overlay drawer) -->
    {#snippet inspectorBody()}
      {#if primarySelected}
        {@const kind = classifyFile(primarySelected.name, primarySelected.is_dir, primarySelected.mime)}
        <div class="aspect-video rounded-[var(--radius)] border border-border bg-muted/40 flex items-center justify-center overflow-hidden">
          {#if kind === 'image'}
            <img src={activeMount?.caps?.thumbnails ? thumbUrl(primarySelected.path, 512) : rawUrl(primarySelected.path, true)} alt={primarySelected.name} class="h-full w-full object-contain" />
          {:else}
            <FileIcon name={primarySelected.name} isDir={primarySelected.is_dir} mime={primarySelected.mime} size={48} />
          {/if}
        </div>
        <div>
          <div class="font-semibold text-sm text-foreground break-all">{primarySelected.name}</div>
          <div class="text-muted-foreground mt-0.5 font-mono break-all">{mountId}/{primarySelected.path}</div>
        </div>
        <dl class="space-y-2 border-t border-border pt-3">
          <div class="flex justify-between"><dt class="text-muted-foreground">类型</dt><dd>{primarySelected.is_dir ? '文件夹' : primarySelected.mime || kind}</dd></div>
          <div class="flex justify-between"><dt class="text-muted-foreground">大小</dt><dd class="font-mono">{primarySelected.is_dir ? '—' : formatBytes(primarySelected.size)}</dd></div>
          <div class="flex justify-between"><dt class="text-muted-foreground">修改时间</dt><dd>{formatDateTime(primarySelected.mod_time)}</dd></div>
        </dl>
        <div class="flex flex-col gap-1.5 pt-2 border-t border-border">
          {#if !primarySelected.is_dir && isPreviewable(kind)}
            <Button variant="primary" size="sm" onclick={() => openEntry(primarySelected!)}>在线预览</Button>
          {/if}
          {#if !primarySelected.is_dir}
            <a
              href={rawUrl(primarySelected.path)}
              download={primarySelected.name}
              class="inline-flex h-7 items-center justify-center gap-1.5 rounded-md border border-border bg-secondary text-xs font-medium hover:bg-accent"
            >
              <Download size={13} /> 下载
            </a>
          {:else}
            <a
              href={zipUrl([primarySelected.path])}
              class="inline-flex h-7 items-center justify-center gap-1.5 rounded-md border border-border bg-secondary text-xs font-medium hover:bg-accent"
            >
              <Archive size={13} /> 打包 ZIP 下载
            </a>
          {/if}
          {#if appStore.user}
            {@const inspCap = getDirectLinkCapability(primarySelected.name, primarySelected.is_dir, primarySelected.mime)}
            {#if inspCap}
              <Button variant="outline" size="sm" onclick={() => void copyDirectShare(primarySelected!, 'raw')}>
                <Bot size={13} /> {inspCap.rawLabel}
              </Button>
              <Button variant="outline" size="sm" onclick={() => void copyDirectShare(primarySelected!, 'markdown')}>
                <FileCode2 size={13} /> {inspCap.mdLabel}
              </Button>
            {/if}
            <Button variant="outline" size="sm" onclick={() => onSharePaths?.(mountId, [primarySelected!.path], 'code')}>
              <KeyRound size={13} /> 生成取件码
            </Button>
            <Button variant="outline" size="sm" onclick={() => onSharePaths?.(mountId, [primarySelected!.path], 'link')}>
              <Link2 size={13} /> 创建分享链接
            </Button>
            {#if !primarySelected.is_dir && (isEditableText(kind) || kind === 'html')}
              <Button variant="outline" size="sm" onclick={() => openVersionHistory(primarySelected!)}>
                <History size={13} /> 历史版本
              </Button>
            {/if}
          {/if}
        </div>
      {:else}
        <div class="py-12 text-center text-muted-foreground">选择一个文件查看详情</div>
      {/if}
    {/snippet}

    {#if showInspector}
      <aside class="w-72 shrink-0 border-l border-border bg-card p-4 overflow-y-auto space-y-4 text-xs hidden md:block">
        {@render inspectorBody()}
      </aside>
      <div
        class="fixed inset-0 z-40 flex justify-end bg-black/45 backdrop-blur-[1px] md:hidden"
        role="dialog"
        aria-modal="true"
        aria-label="文件详情"
        tabindex="-1"
        onclick={(e) => { if (e.target === e.currentTarget) showInspector = false; }}
        onkeydown={(e) => { if (e.key === 'Escape') showInspector = false; }}
      >
        <aside class="h-full w-72 max-w-[85vw] border-l border-border bg-card p-4 overflow-y-auto space-y-4 text-xs shadow-xl">
          <div class="flex items-center justify-between pb-2 border-b border-border">
            <span class="font-semibold text-sm">文件详情</span>
            <button type="button" onclick={() => (showInspector = false)} class="p-1 rounded hover:bg-accent cursor-pointer" aria-label="关闭详情面板">
              <X size={15} />
            </button>
          </div>
          {@render inspectorBody()}
        </aside>
      </div>
    {/if}
  </div>

  <!-- Floating Selection Action Bar (zero layout shift on double-click!) -->
  {#if selectedPaths.size > 0}
    <div class="absolute bottom-4 left-1/2 -translate-x-1/2 z-30 flex items-center gap-2.5 max-w-[calc(100vw-1rem)] overflow-x-auto rounded-full border border-border bg-card/95 backdrop-blur-md px-4 py-1.5 text-xs shadow-lg ring-1 ring-black/5 dark:ring-white/10">
      <span class="font-medium whitespace-nowrap shrink-0">已选 {selectedPaths.size} 项</span>
      <span class="h-3.5 w-px bg-border shrink-0"></span>
      <a
        href={zipUrl([...selectedPaths])}
        class="inline-flex h-7 items-center gap-1.5 rounded-full border border-border bg-secondary px-2.5 text-xs font-medium hover:bg-accent whitespace-nowrap shrink-0"
      >
        <Archive size={13} /> 打包 ZIP
      </a>
      {#if appStore.user}
        <Button size="sm" variant="outline" class="rounded-full shrink-0" onclick={() => onSharePaths?.(mountId, [...selectedPaths], 'code')}>
          <KeyRound size={13} /> 取件码
        </Button>
        <Button size="sm" variant="outline" class="rounded-full shrink-0" onclick={() => onSharePaths?.(mountId, [...selectedPaths], 'link')}>
          <Link2 size={13} /> 分享链接
        </Button>
      {/if}
      {#if !readOnly && appStore.user}
        <Button size="sm" variant="destructive" class="rounded-full shrink-0" onclick={() => deleteSelected()}>
          <Trash2 size={13} /> 删除
        </Button>
      {/if}
      <button type="button" onclick={() => (selectedPaths = new Set())} class="text-muted-foreground hover:text-foreground px-1 cursor-pointer shrink-0" title="取消选择">
        ✕
      </button>
    </div>
  {/if}

  <!-- External Drag-Drop Full Overlay -->
  {#if externalDragOver}
    <div class="pointer-events-none absolute inset-0 z-40 flex items-center justify-center bg-background/80 backdrop-blur-xs border-2 border-dashed border-info m-3 rounded-xl">
      <div class="text-center space-y-1">
        <Upload size={32} class="mx-auto text-info" />
        <div class="text-sm font-semibold">松开以上传到 {mountId}/{dirPath}</div>
      </div>
    </div>
  {/if}
</div>

<!-- Right-click Context Menu (Item OR Blank Storage Canvas) -->
{#if ctxMenu.open && ctxMenu.mode === 'canvas'}
  <div
    class="fixed z-50 w-48 max-h-[calc(100vh-16px)] overflow-y-auto rounded-[var(--radius)] border border-border bg-popover text-popover-foreground shadow-lg p-1 text-xs space-y-0.5"
    style={`left:${ctxMenu.x}px;top:${ctxMenu.y}px;`}
    role="menu"
    tabindex="-1"
  >
    {#if !readOnly && appStore.user}
      <button type="button" onclick={() => { ctxMenu.open = false; fileInputEl?.click(); }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
        <Upload size={13} /> 上传文件到此目录
      </button>
      <button type="button" onclick={() => { ctxMenu.open = false; mkdirErr = ''; newFolderName = ''; mkdirOpen = true; }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
        <FolderPlus size={13} /> 新建文件夹
      </button>
      <button type="button" onclick={() => { ctxMenu.open = false; newFileErr = ''; newFileName = ''; newFileOpen = true; }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
        <FilePlus size={13} /> 新建文件
      </button>
      <button type="button" onclick={() => { ctxMenu.open = false; openFetchModal(); }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
        <Globe size={13} /> 从 URL 拉取文件
      </button>
      <div class="my-1 border-t border-border"></div>
    {/if}
    <button type="button" onclick={() => { ctxMenu.open = false; void refresh(); }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
      <RefreshCw size={13} /> 刷新当前目录
    </button>
    <a href={zipUrl([dirPath])} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent">
      <Archive size={13} /> 打包当前目录 ZIP
    </a>
  </div>
{:else if ctxMenu.open && ctxMenu.entry}
  {@const item = ctxMenu.entry}
  {@const itemKind = classifyFile(item.name, item.is_dir, item.mime)}
  {@const itemCap = getDirectLinkCapability(item.name, item.is_dir, item.mime)}
  <div
    class="fixed z-50 w-52 max-h-[calc(100vh-16px)] overflow-y-auto rounded-[var(--radius)] border border-border bg-popover text-popover-foreground shadow-lg p-1 text-xs space-y-0.5"
    style={`left:${ctxMenu.x}px;top:${ctxMenu.y}px;`}
    role="menu"
    tabindex="-1"
  >
    <button type="button" onclick={() => { ctxMenu.open = false; openEntry(item); }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
      {item.is_dir ? '打开文件夹' : '在线预览'}
    </button>
    {#if !item.is_dir}
      <a href={rawUrl(item.path)} download={item.name} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent">
        <Download size={13} /> 下载
      </a>
    {:else}
      <a href={zipUrl([item.path])} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent">
        <Archive size={13} /> 打包 ZIP
      </a>
    {/if}
    {#if appStore.user}
      <div class="my-1 border-t border-border"></div>
      {#if itemCap}
        <button type="button" onclick={() => { ctxMenu.open = false; void copyDirectShare(item, 'raw'); }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
          <Bot size={13} /> {itemCap.rawLabel}
        </button>
        <button type="button" onclick={() => { ctxMenu.open = false; void copyDirectShare(item, 'markdown'); }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
          <FileCode2 size={13} /> {itemCap.mdLabel}
        </button>
        <div class="my-1 border-t border-border"></div>
      {/if}
      <button type="button" onclick={() => { ctxMenu.open = false; onSharePaths?.(mountId, [...selectedPaths], 'code'); }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
        <KeyRound size={13} /> 生成取件码
      </button>
      <button type="button" onclick={() => { ctxMenu.open = false; onSharePaths?.(mountId, [...selectedPaths], 'link'); }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
        <Link2 size={13} /> 创建分享链接
      </button>
      <button type="button" onclick={() => { ctxMenu.open = false; void appStore.toggleStar(mountId, item.path); }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
        <Star size={13} /> {appStore.isStarred(mountId, item.path) ? '取消收藏' : '加入收藏'}
      </button>
      {#if !item.is_dir && (isEditableText(itemKind) || itemKind === 'html')}
        <button type="button" onclick={() => { ctxMenu.open = false; openVersionHistory(item); }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
          <History size={13} /> 历史版本
        </button>
      {/if}
    {/if}
    {#if !readOnly && appStore.user}
      <div class="my-1 border-t border-border"></div>
      <button type="button" onclick={() => { ctxMenu.open = false; renameTarget = item; renameValue = item.name; renameErr = ''; renameOpen = true; }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
        <Pencil size={13} /> 重命名
      </button>
      <button type="button" onclick={() => { ctxMenu.open = false; void duplicateEntry(item); }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-accent text-left cursor-pointer">
        <Copy size={13} /> 复制副本
      </button>
      <button type="button" onclick={() => { ctxMenu.open = false; void deleteSelected([...selectedPaths]); }} class="w-full flex items-center gap-2 px-2.5 py-1.5 rounded hover:bg-red-500/10 text-destructive text-left cursor-pointer">
        <Trash2 size={13} /> 删除
      </button>
    {/if}
  </div>
{/if}

<!-- Floating One-Click Copy Toast -->
{#if copyToast}
  <div
    role="status"
    class="fixed bottom-5 right-5 z-50 max-w-md rounded-[var(--radius)] border border-border bg-card/95 backdrop-blur-md px-3.5 py-2.5 shadow-lg text-xs space-y-1"
  >
    <div class="flex items-center justify-between gap-3">
      <div class="flex items-center gap-1.5 font-medium text-foreground">
        {#if copyToast.ok}<Check size={14} class="text-success shrink-0" />{/if}
        <span>{copyToast.label}</span>
      </div>
      {#if !copyToast.ok && copyToast.text}
        <button
          type="button"
          onclick={async () => {
            if (!copyToast) return;
            const ok = await copyToClipboard(copyToast.text);
            if (ok) showCopyToast({ ...copyToast, label: '已复制到剪贴板', ok: true }, 2200);
          }}
          class="rounded bg-primary text-primary-foreground px-2 py-0.5 text-[11px] font-medium cursor-pointer shrink-0"
        >点击复制</button>
      {/if}
    </div>
    {#if copyToast.err}
      <div class="text-destructive">{copyToast.err}</div>
    {:else if copyToast.text}
      <div class="font-mono text-[11px] text-muted-foreground truncate max-w-xs">{copyToast.text}</div>
    {/if}
  </div>
{/if}

<!-- New Folder Modal -->
<Modal bind:open={mkdirOpen} title="新建文件夹" maxWidth="max-w-sm">
  <form onsubmit={(e) => { e.preventDefault(); void createFolder(); }} class="space-y-3">
    <Input bind:value={newFolderName} placeholder="输入文件夹名称" autofocus required />
    {#if mkdirErr}<div class="text-xs text-destructive">{mkdirErr}</div>{/if}
    <div class="flex justify-end gap-2">
      <Button variant="ghost" onclick={() => (mkdirOpen = false)}>取消</Button>
      <Button type="submit" variant="primary">创建</Button>
    </div>
  </form>
</Modal>

<!-- New File Modal -->
<Modal bind:open={newFileOpen} title="新建空白文件" maxWidth="max-w-sm">
  <form onsubmit={(e) => { e.preventDefault(); void createBlankFile(); }} class="space-y-3">
    <Input bind:value={newFileName} placeholder="例如：notes.md、config.yaml、app.py" autofocus required />
    {#if newFileErr}<div class="text-xs text-destructive">{newFileErr}</div>{/if}
    <div class="flex justify-end gap-2">
      <Button variant="ghost" onclick={() => (newFileOpen = false)}>取消</Button>
      <Button type="submit" variant="primary">创建</Button>
    </div>
  </form>
</Modal>

<!-- Rename Modal -->
<Modal bind:open={renameOpen} title="重命名" maxWidth="max-w-sm">
  <form onsubmit={(e) => { e.preventDefault(); void doRename(); }} class="space-y-3">
    <Input bind:value={renameValue} autofocus required />
    {#if renameErr}<div class="text-xs text-destructive">{renameErr}</div>{/if}
    <div class="flex justify-end gap-2">
      <Button variant="ghost" onclick={() => (renameOpen = false)}>取消</Button>
      <Button type="submit" variant="primary">确定</Button>
    </div>
  </form>
</Modal>

<!-- URL Fetch to Storage Modal -->
<Modal
  bind:open={fetchOpen}
  title="从 URL 拉取文件到当前目录"
  description={`目标位置：${activeMount?.name || mountId}/${dirPath || ''}`}
  maxWidth="max-w-lg"
>
  <div class="space-y-4 text-xs">
    <form onsubmit={(e) => { e.preventDefault(); void submitFetchUrl(); }} class="space-y-2.5">
      <div class="space-y-1">
        <label class="block text-muted-foreground" for="fetch-url-input">远程文件 URL</label>
        <Input
          id="fetch-url-input"
          bind:value={fetchUrl}
          placeholder="https://raw.githubusercontent.com/..."
          autofocus
          required
        />
      </div>
      <div class="space-y-1">
        <label class="block text-muted-foreground" for="fetch-name-input">自定义文件名（可选）</label>
        <Input
          id="fetch-name-input"
          bind:value={fetchFilename}
          placeholder="留空自动识别文件名"
        />
      </div>
      <div class="space-y-1">
        <label class="block text-muted-foreground" for="fetch-proxy-input">独立网络代理（可选）</label>
        <Input
          id="fetch-proxy-input"
          bind:value={fetchProxyUrl}
          placeholder="http://127.0.0.1:7890 或 socks5://user:pass@host:1080"
          class="font-mono text-xs"
        />
      </div>
      <div class="flex flex-wrap items-center justify-between gap-3 rounded-md border border-border bg-muted/30 px-3 py-2">
        <label class="inline-flex items-center gap-2 text-foreground cursor-pointer select-none">
          <input type="checkbox" bind:checked={fetchHashDetect} class="rounded border-input accent-primary" />
          <span>Hash 探测（文件未变更时跳过覆盖）</span>
        </label>
        <div class="flex items-center gap-1.5">
          <label class="text-muted-foreground whitespace-nowrap" for="fetch-retries-input">失败重试次数</label>
          <Input
            id="fetch-retries-input"
            type="number"
            min="0"
            max="10"
            bind:value={fetchMaxRetries}
            class="h-7 w-16 px-2 text-xs font-mono text-center"
          />
        </div>
      </div>
      {#if fetchErr}
        <div class="rounded-md border border-red-500/25 bg-red-500/10 px-3 py-2 text-destructive">{fetchErr}</div>
      {/if}
      <div class="flex flex-wrap items-center justify-between gap-2 pt-1">
        <button
          type="button"
          onclick={() => { fetchOpen = false; router.push('/fetch'); }}
          class="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground hover:text-foreground cursor-pointer"
        >
          <CloudDownload size={13} /> 管理常驻定时任务 →
        </button>
        <div class="flex items-center gap-2">
          <Button variant="ghost" onclick={() => (fetchOpen = false)}>关闭</Button>
          <Button type="submit" variant="primary" disabled={fetchSubmitting || !fetchUrl.trim()}>
            <Globe size={13} /> {fetchSubmitting ? '提交中…' : '开始拉取'}
          </Button>
        </div>
      </div>
    </form>

    <!-- Live Fetch Task List -->
    <div class="border-t border-border pt-3 space-y-2">
      <div class="flex items-center justify-between">
        <span class="font-medium text-foreground">拉取任务</span>
        <button
          type="button"
          onclick={() => void loadFetchTasks(false)}
          class="inline-flex items-center gap-1 text-[11px] text-muted-foreground hover:text-foreground cursor-pointer"
        >
          <RefreshCw size={11} /> 刷新
        </button>
      </div>

      {#if fetchLoadingTasks && fetchTasks.length === 0}
        <div class="py-6 text-center text-muted-foreground">加载任务列表中…</div>
      {:else if fetchTasks.length === 0}
        <div class="rounded-md border border-border bg-muted/30 py-6 text-center text-muted-foreground">
          暂无拉取任务，输入公开 HTTP/HTTPS 文件地址即可由服务端后台离线下载。
        </div>
      {:else}
        <div class="max-h-60 overflow-y-auto rounded-[var(--radius)] border border-border divide-y divide-border/60">
          {#each fetchTasks as t (String(t.id))}
            {@const pct = t.total > 0 ? Math.min(100, Math.round((t.loaded / t.total) * 100)) : 0}
            <div class="p-2.5 space-y-1.5 bg-background/40">
              <div class="flex items-center justify-between gap-2">
                <span class="font-medium text-foreground truncate" title={t.filename || t.url}>
                  {t.filename || t.path || t.url}
                </span>
                {#if t.status === 'pending'}
                  <Badge variant="outline">排队中</Badge>
                {:else if t.status === 'running'}
                  <Badge variant="info">拉取中</Badge>
                {:else if t.status === 'done' || t.status === 'success'}
                  <Badge variant="success">已完成</Badge>
                {:else if t.status === 'unchanged'}
                  <Badge variant="outline">Hash 无变更</Badge>
                {:else}
                  <Badge variant="destructive">失败</Badge>
                {/if}
              </div>
              <div class="font-mono text-[11px] text-muted-foreground truncate" title={t.url}>
                {t.url}
              </div>
              <div class="flex items-center justify-between gap-2 text-[11px] font-mono text-muted-foreground">
                <span>
                  {formatBytes(t.loaded)}{t.total > 0 ? ` / ${formatBytes(t.total)} (${pct}%)` : ''}
                </span>
                {#if t.mount_id && t.path}
                  <span class="truncate max-w-44" title={`${t.mount_id}/${t.path}`}>{t.mount_id}/{t.path}</span>
                {/if}
              </div>
              {#if (t.status === 'running' || t.status === 'pending') && t.total > 0}
                <div class="h-1 w-full rounded-full bg-muted overflow-hidden">
                  <div class="h-full bg-primary transition-all duration-300" style={`width:${pct}%`}></div>
                </div>
              {/if}
              {#if t.error}
                <div class="text-[11px] text-destructive break-all">{t.error}</div>
              {/if}
            </div>
          {/each}
        </div>
      {/if}
    </div>
  </div>
</Modal>

<!-- File Version History Modal -->
{#if versionTarget}
  <VersionHistoryModal
    bind:open={versionModalOpen}
    mode="file"
    mountId={versionTarget.mountId}
    filePath={versionTarget.path}
    fileName={versionTarget.name}
    onRestored={() => void refresh()}
  />
{/if}

<!-- Preview Modal -->
{#if activePreviewEntry}
  <PreviewModal
    bind:open={previewOpen}
    name={activePreviewEntry.name}
    url={rawUrl(activePreviewEntry.path, true)}
    downloadUrl={rawUrl(activePreviewEntry.path, false)}
    mime={activePreviewEntry.mime}
    saveUrl={!readOnly && isEditableText(classifyFile(activePreviewEntry.name, false, activePreviewEntry.mime)) ? `/api/fs/${encodeURIComponent(mountId)}/file?path=${encodeURIComponent(activePreviewEntry.path)}` : ''}
    {readOnly}
    hasPrev={previewIndex > 0}
    hasNext={previewIndex >= 0 && previewIndex < previewableFiles.length - 1}
    onPrev={() => { if (previewIndex > 0) previewPath = previewableFiles[previewIndex - 1].path; }}
    onNext={() => { if (previewIndex >= 0 && previewIndex < previewableFiles.length - 1) previewPath = previewableFiles[previewIndex + 1].path; }}
    onClose={() => { previewPath = ''; }}
    onSaved={() => void refresh()}
  />
{/if}
