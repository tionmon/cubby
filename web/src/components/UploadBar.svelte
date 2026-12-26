<script lang="ts">
  import { uploader } from '$lib/uploader.svelte';
  import { formatBytes } from '$lib/format';
  import Button from '$lib/ui/Button.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import { UploadCloud, ChevronUp, ChevronDown, X, CheckCircle2, AlertCircle } from '@lucide/svelte';

  let failedCount = $derived(uploader.tasks.filter((t) => t.status === 'error').length);
</script>

{#if uploader.tasks.length > 0}
  <div class="border-t border-border bg-card text-xs shrink-0">
    <div class="flex items-center justify-between px-4 h-9">
      <button
        type="button"
        onclick={() => (uploader.expanded = !uploader.expanded)}
        class="flex items-center gap-2 text-foreground font-medium cursor-pointer"
      >
        {#if uploader.activeCount > 0}
          <UploadCloud size={14} class="text-info animate-pulse" />
          <span>上传队列：{uploader.activeCount} 个进行中 · {formatBytes(uploader.totalSpeed)}/s</span>
        {:else if failedCount > 0}
          <AlertCircle size={14} class="text-destructive" />
          <span class="text-destructive">上传失败 {failedCount} 项</span>
        {:else}
          <UploadCloud size={14} class="text-success" />
          <span>上传完成（共 {uploader.tasks.length} 项）</span>
        {/if}
      </button>
      <div class="flex items-center gap-1.5">
        <Button size="sm" variant="ghost" onclick={() => uploader.clearDone()}>清除已完成</Button>
        <Button size="sm" variant="ghost" onclick={() => (uploader.expanded = !uploader.expanded)}>
          {#if uploader.expanded}
            收起 <ChevronDown size={13} />
          {:else}
            展开 <ChevronUp size={13} />
          {/if}
        </Button>
      </div>
    </div>

    {#if uploader.expanded}
      <div class="max-h-52 overflow-y-auto border-t border-border divide-y divide-border/60">
        {#each uploader.tasks as t (t.id)}
          {@const pct = t.size > 0 ? Math.min(100, Math.round((t.loaded / t.size) * 100)) : t.status === 'done' ? 100 : 0}
          <div class="flex items-center gap-3 px-4 py-2">
            <div class="min-w-0 flex-1 space-y-1">
              <div class="flex items-center gap-2">
                <span class="truncate font-medium text-foreground">{t.name}</span>
                {#if t.mode}
                  <Badge variant="outline">{t.mode === 'direct-s3' ? 'S3直传' : 'tus续传'}</Badge>
                {/if}
                {#if t.status === 'done'}
                  <CheckCircle2 size={13} class="text-success shrink-0" />
                {:else if t.status === 'error'}
                  <AlertCircle size={13} class="text-destructive shrink-0" />
                  <span class="text-destructive truncate">{t.error}</span>
                {/if}
              </div>
              <div class="flex items-center gap-2">
                <div class="flex-1 h-1.5 rounded-full bg-muted overflow-hidden">
                  <div
                    class={[
                      'h-full transition-all duration-150',
                      t.status === 'error' ? 'bg-destructive' : t.status === 'done' ? 'bg-success' : 'bg-info',
                    ]}
                    style={`width:${pct}%`}
                  ></div>
                </div>
                <span class="font-mono text-[11px] text-muted-foreground shrink-0">
                  {formatBytes(t.loaded)} / {formatBytes(t.size)} ({pct}%)
                </span>
              </div>
            </div>
            <button
              type="button"
              onclick={() => uploader.cancel(t.id)}
              class="p-1 rounded hover:bg-accent text-muted-foreground hover:text-foreground cursor-pointer"
              title="移除"
            >
              <X size={13} />
            </button>
          </div>
        {/each}
      </div>
    {/if}
  </div>
{/if}
