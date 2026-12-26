<script lang="ts">
  import { api, apiPost } from '$lib/api';
  import { copyToClipboard } from '$lib/clipboard';
  import { formatBytes, formatDateTime, formatRelativeTime } from '$lib/format';
  import Modal from '$lib/ui/Modal.svelte';
  import Button from '$lib/ui/Button.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import { History, Copy, Check, RotateCcw, AlertCircle } from '@lucide/svelte';

  interface Props {
    open?: boolean;
    mode: 'file' | 'memo';
    mountId?: string;
    filePath?: string;
    fileName?: string;
    memoId?: number;
    onRestored?: () => void;
  }

  interface VersionEntry {
    id: number;
    created_at: number;
    size?: number;
    sha256?: string;
    content?: string;
  }

  let {
    open = $bindable(false),
    mode,
    mountId = '',
    filePath = '',
    fileName = '',
    memoId = 0,
    onRestored,
  }: Props = $props();

  let versions = $state<VersionEntry[]>([]);
  let selectedId = $state<number | null>(null);
  let previewContent = $state('');
  let loadingList = $state(false);
  let loadingContent = $state(false);
  let restoring = $state(false);
  let copied = $state(false);
  let error = $state('');

  let listSeq = 0;
  let contentSeq = 0;
  let contentCache = new Map<number, string>();
  let copiedTimer: ReturnType<typeof setTimeout> | null = null;

  let selected = $derived(versions.find((v) => v.id === selectedId) ?? null);

  let modalTitle = $derived(
    mode === 'file'
      ? `历史版本 · ${fileName || filePath || '文件'}`
      : `笔记历史版本${memoId ? ` #${memoId}` : ''}`,
  );

  let modalDesc = $derived(
    mode === 'file' && mountId && filePath
      ? `${mountId}/${filePath}`
      : '每次编辑保存将自动留存快照，恢复此版本前当前内容也会自动留存备份',
  );

  function byteLength(text: string): number {
    return new TextEncoder().encode(text).length;
  }

  async function loadFileVersionContent(id: number) {
    const cached = contentCache.get(id);
    if (cached !== undefined) {
      previewContent = cached;
      loadingContent = false;
      return;
    }
    const seq = ++contentSeq;
    loadingContent = true;
    error = '';
    try {
      const res = await api<{ content: string }>(`/api/versions/file/${id}`);
      if (seq !== contentSeq) return;
      const body = res.content ?? '';
      contentCache.set(id, body);
      previewContent = body;
    } catch (e) {
      if (seq !== contentSeq) return;
      previewContent = '';
      error = e instanceof Error ? e.message : '加载快照内容失败';
    } finally {
      if (seq === contentSeq) loadingContent = false;
    }
  }

  function selectVersion(v: VersionEntry) {
    selectedId = v.id;
    copied = false;
    if (mode === 'memo') {
      previewContent = v.content ?? '';
      loadingContent = false;
    } else {
      void loadFileVersionContent(v.id);
    }
  }

  async function loadVersions(
    targetMode: 'file' | 'memo',
    targetMount: string,
    targetPath: string,
    targetMemoId: number,
  ) {
    const seq = ++listSeq;
    contentSeq++;
    contentCache = new Map();
    versions = [];
    selectedId = null;
    previewContent = '';
    error = '';
    copied = false;
    loadingList = true;
    loadingContent = false;

    try {
      if (targetMode === 'file') {
        if (!targetMount || !targetPath) {
          loadingList = false;
          return;
        }
        const res = await api<{ versions: { id: number; size: number; sha256: string; created_at: number }[] }>(
          `/api/versions/file?mount=${encodeURIComponent(targetMount)}&path=${encodeURIComponent(targetPath)}`,
        );
        if (seq !== listSeq) return;
        versions = res.versions || [];
        if (versions.length > 0) {
          selectedId = versions[0].id;
          void loadFileVersionContent(versions[0].id);
        }
      } else {
        if (!targetMemoId) {
          loadingList = false;
          return;
        }
        const res = await api<{ versions: { id: number; memo_id: number; content: string; created_at: number }[] }>(
          `/api/versions/memo/${targetMemoId}`,
        );
        if (seq !== listSeq) return;
        versions = (res.versions || []).map((v) => ({
          id: v.id,
          created_at: v.created_at,
          content: v.content,
          size: byteLength(v.content || ''),
        }));
        if (versions.length > 0) {
          selectedId = versions[0].id;
          previewContent = versions[0].content ?? '';
        }
      }
    } catch (e) {
      if (seq !== listSeq) return;
      error = e instanceof Error ? e.message : '加载历史版本失败';
    } finally {
      if (seq === listSeq) loadingList = false;
    }
  }

  $effect(() => {
    if (!open) return;
    void loadVersions(mode, mountId, filePath, memoId);
  });

  $effect(() => {
    return () => {
      if (copiedTimer) clearTimeout(copiedTimer);
    };
  });

  async function copyPreview() {
    if (!selected || loadingContent) return;
    const ok = await copyToClipboard(previewContent);
    if (ok) {
      copied = true;
      if (copiedTimer) clearTimeout(copiedTimer);
      copiedTimer = setTimeout(() => {
        copied = false;
      }, 1600);
    }
  }

  async function restoreSelected() {
    if (!selected) return;
    const targetLabel = mode === 'file' ? '文件' : '笔记';
    if (
      !confirm(
        `确定将此${targetLabel}恢复到 ${formatDateTime(selected.created_at)} 的历史版本吗？（当前内容也会自动留存为历史快照）`,
      )
    ) {
      return;
    }
    restoring = true;
    error = '';
    try {
      if (mode === 'file') {
        await apiPost(`/api/versions/file/${selected.id}/restore`);
      } else {
        await apiPost(`/api/versions/memo/${memoId}/${selected.id}/restore`);
      }
      onRestored?.();
      open = false;
    } catch (e) {
      error = e instanceof Error ? e.message : '恢复历史版本失败';
    } finally {
      restoring = false;
    }
  }
</script>

<Modal bind:open title={modalTitle} description={modalDesc} maxWidth="max-w-3xl">
  {#if error}
    <div
      role="alert"
      class="mb-3 rounded-md border border-red-500/25 bg-red-500/10 px-3 py-2 text-xs text-destructive flex items-center gap-2"
    >
      <AlertCircle size={14} class="shrink-0" />
      <span>{error}</span>
    </div>
  {/if}

  {#if loadingList}
    <div class="py-16 text-center text-xs text-muted-foreground">正在加载历史快照…</div>
  {:else if versions.length === 0}
    <div class="py-16 text-center space-y-2">
      <History size={28} class="mx-auto text-muted-foreground/60" />
      <div class="text-sm font-medium text-foreground">暂无历史版本</div>
      <p class="text-xs text-muted-foreground max-w-sm mx-auto">
        暂无历史版本，编辑保存文本/脚本/笔记时将自动留存最近 20 个快照
      </p>
    </div>
  {:else}
    <div class="grid grid-cols-1 md:grid-cols-[230px_1fr] gap-4 h-[62vh] min-h-[340px]">
      <!-- Left Pane: Snapshot List -->
      <div class="flex flex-col min-h-0 border border-border rounded-[var(--radius)] bg-muted/20 overflow-hidden">
        <div class="px-3 py-2 border-b border-border bg-card text-[11px] font-medium text-muted-foreground flex items-center justify-between shrink-0">
          <span>快照列表</span>
          <Badge variant="outline">{versions.length} 个</Badge>
        </div>
        <div class="flex-1 overflow-y-auto p-1.5 space-y-1">
          {#each versions as v, idx (v.id)}
            {@const isSel = v.id === selectedId}
            <button
              type="button"
              onclick={() => selectVersion(v)}
              class={[
                'w-full text-left rounded-md px-2.5 py-2 text-xs transition-colors cursor-pointer border',
                isSel
                  ? 'bg-accent text-foreground border-ring/40 shadow-2xs'
                  : 'border-transparent hover:bg-accent/60 text-muted-foreground hover:text-foreground',
              ]}
            >
              <div class="flex items-center justify-between gap-1.5">
                <span class="font-medium text-foreground truncate">{formatRelativeTime(v.created_at)}</span>
                {#if idx === 0}
                  <Badge variant="info">最新</Badge>
                {/if}
              </div>
              <div class="mt-0.5 text-[11px] text-muted-foreground font-mono">
                {formatDateTime(v.created_at)}
              </div>
              <div class="mt-1 flex items-center justify-between gap-2 text-[10px] font-mono text-muted-foreground">
                <span>{v.size !== undefined ? formatBytes(v.size) : '—'}</span>
                {#if v.sha256}
                  <span class="opacity-80">{v.sha256.slice(0, 8)}</span>
                {/if}
              </div>
            </button>
          {/each}
        </div>
      </div>

      <!-- Right Pane: Read-Only Monospace Preview + Actions -->
      <div class="flex flex-col min-h-0 min-w-0 border border-border rounded-[var(--radius)] bg-card overflow-hidden">
        {#if selected}
          <div class="flex flex-wrap items-center justify-between gap-2 border-b border-border px-3.5 py-2 text-xs shrink-0">
            <div class="min-w-0 space-y-0.5">
              <div class="font-medium text-foreground">{formatDateTime(selected.created_at)}</div>
              <div class="text-[11px] font-mono text-muted-foreground flex items-center gap-2">
                <span>{selected.size !== undefined ? formatBytes(selected.size) : '—'}</span>
                {#if selected.sha256}
                  <span>SHA256: {selected.sha256.slice(0, 12)}</span>
                {/if}
              </div>
            </div>

            <div class="flex items-center gap-1.5 shrink-0">
              <Button
                size="sm"
                variant="outline"
                disabled={loadingContent}
                onclick={() => void copyPreview()}
              >
                {#if copied}
                  <Check size={12} class="text-success" /> 已复制
                {:else}
                  <Copy size={12} /> 复制内容
                {/if}
              </Button>
              <Button
                size="sm"
                variant="primary"
                disabled={loadingContent || restoring}
                onclick={() => void restoreSelected()}
              >
                <RotateCcw size={12} /> {restoring ? '恢复中…' : '恢复此版本'}
              </Button>
            </div>
          </div>

          <div class="flex-1 min-h-0 overflow-auto bg-muted/25 p-3.5">
            {#if loadingContent}
              <div class="py-12 text-center text-xs text-muted-foreground">加载快照内容中…</div>
            {:else if previewContent === ''}
              <div class="py-12 text-center text-xs text-muted-foreground">（空内容）</div>
            {:else}
              <pre class="text-xs font-mono leading-relaxed text-foreground whitespace-pre-wrap break-words select-text">{previewContent}</pre>
            {/if}
          </div>
        {:else}
          <div class="flex-1 flex items-center justify-center text-xs text-muted-foreground">
            选择左侧快照查看内容
          </div>
        {/if}
      </div>
    </div>
  {/if}
</Modal>
