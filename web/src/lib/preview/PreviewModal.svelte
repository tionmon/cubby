<script lang="ts">
  import type { Component } from 'svelte';
  import { classifyFile, type FileKind } from '$lib/file-kind';
  import { viewers, type ViewerProps } from './registry';
  import Button from '$lib/ui/Button.svelte';
  import { Download, ChevronLeft, ChevronRight, X } from '@lucide/svelte';

  interface Props {
    open?: boolean;
    name: string;
    url: string;
    downloadUrl?: string;
    mime?: string;
    saveUrl?: string;
    readOnly?: boolean;
    hasPrev?: boolean;
    hasNext?: boolean;
    onPrev?: () => void;
    onNext?: () => void;
    onClose?: () => void;
    onSaved?: () => void;
  }

  let {
    open = $bindable(false),
    name,
    url,
    downloadUrl = '',
    mime = '',
    saveUrl = '',
    readOnly = false,
    hasPrev = false,
    hasNext = false,
    onPrev,
    onNext,
    onClose,
    onSaved,
  }: Props = $props();

  let kind = $derived<FileKind>(classifyFile(name, false, mime));
  let LoadedViewer = $state<Component<ViewerProps> | null>(null);
  let loadErr = $state('');

  $effect(() => {
    if (!open) return;
    const loader = viewers[kind];
    LoadedViewer = null;
    loadErr = '';
    if (!loader) return;
    let cancelled = false;
    loader()
      .then((m) => {
        if (!cancelled) LoadedViewer = m.default;
      })
      .catch((e) => {
        if (!cancelled) loadErr = e instanceof Error ? e.message : '预览组件加载失败';
      });
    return () => {
      cancelled = true;
    };
  });

  function close() {
    open = false;
    onClose?.();
  }

  function isEditableTarget(target: EventTarget | null): boolean {
    if (!(target instanceof Element)) return false;
    const tag = target.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true;
    if ((target as HTMLElement).isContentEditable) return true;
    return !!target.closest('input, textarea, select, [contenteditable="true"], .cm-editor');
  }

  function handleKey(e: KeyboardEvent) {
    if (!open) return;
    if (e.key === 'Escape') {
      close();
      return;
    }
    if ((e.key === 'ArrowLeft' || e.key === 'ArrowRight') && isEditableTarget(e.target)) {
      return;
    }
    if (e.key === 'ArrowLeft' && hasPrev) onPrev?.();
    if (e.key === 'ArrowRight' && hasNext) onNext?.();
  }
</script>

<svelte:window onkeydown={handleKey} />

{#if open}
  <div
    class="fixed inset-0 z-50 flex flex-col bg-black/70 backdrop-blur-xs p-3 sm:p-6"
    role="dialog"
    aria-modal="true"
    tabindex="-1"
    onclick={(e) => {
      if (e.target === e.currentTarget) close();
    }}
    onkeydown={(e) => {
      if (e.key === 'Escape') close();
    }}
  >
    <div class="mx-auto flex flex-col w-full max-w-6xl h-full rounded-[var(--radius)] border border-border bg-card shadow-2xl ring-4 ring-neutral-900/20 overflow-hidden">
      <div class="flex items-center justify-between gap-3 border-b border-border px-4 py-2.5 bg-card">
        <div class="flex items-center gap-2 min-w-0">
          {#if hasPrev || hasNext}
            <Button size="icon" variant="ghost" disabled={!hasPrev} onclick={onPrev} title="上一个 (←)">
              <ChevronLeft size={16} />
            </Button>
            <Button size="icon" variant="ghost" disabled={!hasNext} onclick={onNext} title="下一个 (→)">
              <ChevronRight size={16} />
            </Button>
          {/if}
          <span class="text-sm font-medium truncate">{name}</span>
        </div>
        <div class="flex items-center gap-1.5 shrink-0">
          <a
            href={downloadUrl || url}
            download={name}
            class="inline-flex h-8 items-center gap-1.5 rounded-md border border-border px-2.5 text-xs font-medium hover:bg-accent"
          >
            <Download size={14} /> 下载
          </a>
          <Button size="icon" variant="ghost" onclick={close} aria-label="关闭预览">
            <X size={16} />
          </Button>
        </div>
      </div>

      <div class="flex-1 min-h-0 overflow-hidden">
        {#if loadErr}
          <div class="flex h-full items-center justify-center text-sm text-destructive">{loadErr}</div>
        {:else if !viewers[kind]}
          <div class="flex flex-col h-full items-center justify-center gap-3 text-sm text-muted-foreground">
            <p>暂不支持在线预览此文件类型</p>
            <a
              href={downloadUrl || url}
              download={name}
              class="inline-flex h-9 items-center gap-2 rounded-[var(--radius)] bg-primary px-4 text-sm font-medium text-primary-foreground"
            >
              <Download size={15} /> 下载文件
            </a>
          </div>
        {:else if LoadedViewer}
          {@const Comp = LoadedViewer}
          <Comp {url} {name} {mime} {kind} {saveUrl} {readOnly} {onSaved} />
        {:else}
          <div class="flex h-full items-center justify-center text-sm text-muted-foreground">正在加载预览器…</div>
        {/if}
      </div>
    </div>
  </div>
{/if}
