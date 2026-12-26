<script lang="ts">
  import { apiDelete, apiPost } from '$lib/api';
  import { appStore } from '$lib/auth.svelte';
  import { copyToClipboard } from '$lib/clipboard';
  import type { Share } from '$lib/types';
  import Modal from '$lib/ui/Modal.svelte';
  import Button from '$lib/ui/Button.svelte';
  import Input from '$lib/ui/Input.svelte';
  import Badge from '$lib/ui/Badge.svelte';
  import QRCodeBox from './QRCodeBox.svelte';
  import { Copy, Check, KeyRound, Link2, FolderInput } from '@lucide/svelte';

  interface Props {
    open?: boolean;
    initialKind?: 'code' | 'link' | 'dropzone';
    initialMountId?: string;
    initialPath?: string;
    initialPaths?: string[];
    onCreated?: (sh: Share) => void;
  }

  let {
    open = $bindable(false),
    initialKind = 'code',
    initialMountId = '',
    initialPath = '',
    initialPaths = [],
    onCreated,
  }: Props = $props();

  let kind = $state<'code' | 'link' | 'dropzone'>('code');
  let title = $state('');
  let textContent = $state('');
  let mountId = $state('');
  let targetPath = $state('');
  let slug = $state('');
  let password = $state('');
  let expireHours = $state('24');
  let maxDownloads = $state('0');
  let maxFileMB = $state('100');
  let minimal = $state(true);
  let uploadFiles = $state<File[]>([]);
  let submitting = $state(false);
  let error = $state('');
  let created = $state<Share | null>(null);
  let copied = $state('');

  $effect(() => {
    if (open) {
      kind = initialKind;
      mountId = initialMountId || appStore.mounts[0]?.id || '';
      targetPath =
        initialPath ||
        (initialPaths.length === 1 ? initialPaths[0] : initialKind === 'dropzone' ? 'inbox/dropzone' : '');
      title = '';
      textContent = '';
      slug = '';
      password = '';
      expireHours = '24';
      maxDownloads = initialKind === 'code' ? '5' : '0';
      minimal = true;
      uploadFiles = [];
      error = '';
      created = null;
    }
  });

  function shareUrl(sh: Share): string {
    const origin = window.location.origin;
    if (sh.kind === 'dropzone') return `${origin}/d/${sh.slug || sh.id}`;
    if (sh.kind === 'code' && sh.code) return `${origin}/c?code=${sh.code}`;
    return `${origin}/s/${sh.slug || sh.id}`;
  }

  async function copyText(key: string, val: string) {
    const ok = await copyToClipboard(val);
    copied = ok ? key : 'fail';
    setTimeout(() => (copied = ''), 1800);
  }

  async function submit() {
    submitting = true;
    error = '';
    try {
      const expireSec = Math.max(0, Number(expireHours) || 0) * 3600;
      const maxDl = Math.max(0, Number(maxDownloads) || 0);
      const maxFile = kind === 'dropzone' && Number(maxFileMB) > 0 ? Number(maxFileMB) * 1024 * 1024 : 0;

      const payload: Record<string, unknown> = {
        kind,
        title: title.trim(),
        password: password.trim(),
        expire_seconds: expireSec,
        max_downloads: maxDl,
      };
      if (kind === 'code') {
        payload.text_content = textContent;
        if (initialMountId && (initialPaths.length > 0 || initialPath)) {
          payload.mount_id = initialMountId;
          payload.paths = initialPaths.length > 0 ? initialPaths : [initialPath];
        }
      } else if (kind === 'link') {
        payload.mount_id = mountId;
        if (initialPaths.length > 1) {
          payload.paths = initialPaths;
        } else {
          payload.path = targetPath;
        }
        if (slug.trim()) payload.slug = slug.trim();
      } else if (kind === 'dropzone') {
        payload.mount_id = mountId;
        payload.path = targetPath;
        payload.minimal = minimal;
        if (maxFile > 0) payload.max_file_size = maxFile;
        if (slug.trim()) payload.slug = slug.trim();
      }

      const sh = await apiPost<Share>('/api/shares', payload);

      // Upload local files attached in pickup code tab
      if (kind === 'code' && uploadFiles.length > 0) {
        const fd = new FormData();
        for (const f of uploadFiles) fd.append('file', f);
        let upRes: Response;
        try {
          upRes = await fetch(`/api/shares/${encodeURIComponent(sh.id)}/upload`, {
            method: 'POST',
            credentials: 'same-origin',
            headers: { 'X-Cubby': '1' },
            body: fd,
          });
        } catch (upErr) {
          await apiDelete(`/api/shares/${encodeURIComponent(sh.id)}`).catch(() => {});
          throw upErr;
        }
        if (!upRes.ok) {
          let upMsg = `附件上传失败 (HTTP ${upRes.status})`;
          const raw = await upRes.text().catch(() => '');
          if (raw) {
            try {
              const data = JSON.parse(raw);
              if (data?.error) upMsg = data.error;
            } catch {
              upMsg = raw.slice(0, 200);
            }
          }
          await apiDelete(`/api/shares/${encodeURIComponent(sh.id)}`).catch(() => {});
          throw new Error(upMsg);
        }
      }

      created = sh;
      onCreated?.(sh);
    } catch (e) {
      error = e instanceof Error ? e.message : '创建失败';
    } finally {
      submitting = false;
    }
  }
</script>

<Modal bind:open title={created ? '分享已生成' : '创建分享'} maxWidth="max-w-lg">
  {#if created}
    {@const url = shareUrl(created)}
    <div class="space-y-4 text-center">
      {#if created.code_formatted}
        <div class="space-y-1">
          <div class="text-xs text-muted-foreground">取件码</div>
          <div class="text-3xl font-mono font-bold tracking-[0.2em] text-foreground select-all">
            {created.code_formatted}
          </div>
        </div>
      {/if}

      <div class="flex justify-center">
        <QRCodeBox value={url} size={172} />
      </div>

      <div class="flex items-center gap-2 rounded-[var(--radius)] border border-border bg-muted/40 px-3 py-2 text-xs">
        <span class="truncate flex-1 font-mono text-left">{url}</span>
        <Button size="sm" variant="primary" onclick={() => copyText('url', url)}>
          {#if copied === 'url'}<Check size={13} /> 已复制{:else}<Copy size={13} /> 复制链接{/if}
        </Button>
      </div>

      <div class="flex items-center justify-center gap-2 text-xs text-muted-foreground">
        {#if created.code_formatted}
          <Button size="sm" variant="outline" onclick={() => copyText('code', created!.code_formatted || '')}>
            {copied === 'code' ? '已复制取件码' : '仅复制取件码'}
          </Button>
        {/if}
        <Badge variant="outline">
          {created.max_downloads ? `限 ${created.max_downloads} 次` : '不限次数'}
        </Badge>
      </div>

      <div class="pt-2">
        <Button variant="secondary" class="w-full" onclick={() => (open = false)}>完成</Button>
      </div>
    </div>
  {:else}
    <div class="space-y-4">
      <!-- Kind Tabs -->
      <div class="grid grid-cols-3 gap-1 rounded-[var(--radius)] bg-muted p-1 text-xs">
        <button
          type="button"
          onclick={() => (kind = 'code')}
          class={['flex items-center justify-center gap-1.5 py-1.5 rounded-md font-medium cursor-pointer transition-colors', kind === 'code' ? 'bg-card text-foreground shadow-xs' : 'text-muted-foreground hover:text-foreground']}
        >
          <KeyRound size={13} /> 取件码
        </button>
        <button
          type="button"
          onclick={() => (kind = 'link')}
          class={['flex items-center justify-center gap-1.5 py-1.5 rounded-md font-medium cursor-pointer transition-colors', kind === 'link' ? 'bg-card text-foreground shadow-xs' : 'text-muted-foreground hover:text-foreground']}
        >
          <Link2 size={13} /> 正式链接
        </button>
        <button
          type="button"
          onclick={() => (kind = 'dropzone')}
          class={['flex items-center justify-center gap-1.5 py-1.5 rounded-md font-medium cursor-pointer transition-colors', kind === 'dropzone' ? 'bg-card text-foreground shadow-xs' : 'text-muted-foreground hover:text-foreground']}
        >
          <FolderInput size={13} /> 收集箱
        </button>
      </div>

      <div class="space-y-3 text-xs">
        <div>
          <label class="block text-muted-foreground mb-1" for="sh-title">标题（可选）</label>
          <Input id="sh-title" bind:value={title} placeholder={kind === 'dropzone' ? '例如：2026 项目资料收集' : '默认使用文件名或自动生成'} />
        </div>

        {#if kind === 'code'}
          {#if initialPaths.length > 0 || initialPath}
            <div class="rounded-md border border-border bg-muted/40 px-3 py-2 text-muted-foreground">
              已选文件：{initialPaths.length > 0 ? `${initialPaths.length} 个项目` : initialPath}
            </div>
          {:else}
            <div>
              <label class="block text-muted-foreground mb-1" for="sh-text">文本内容（可与文件一起发送）</label>
              <textarea
                id="sh-text"
                bind:value={textContent}
                rows="3"
                placeholder="粘贴代码片段、临时口令或消息…"
                class="w-full rounded-[var(--radius)] border border-input bg-background p-2.5 text-sm outline-none focus:ring-2 focus:ring-ring"
              ></textarea>
            </div>
            <div>
              <label class="block text-muted-foreground mb-1" for="sh-files">附加本地文件（可选）</label>
              <input
                id="sh-files"
                type="file"
                multiple
                onchange={(e) => (uploadFiles = Array.from((e.currentTarget as HTMLInputElement).files || []))}
                class="block w-full text-xs file:mr-2 file:rounded-md file:border file:border-border file:bg-secondary file:px-2.5 file:py-1 file:text-xs file:cursor-pointer"
              />
            </div>
          {/if}
        {:else}
          {#if kind === 'link' && initialPaths.length > 1}
            <div class="rounded-md border border-border bg-muted/40 px-3 py-2 text-muted-foreground">
              已选择 <strong>{initialPaths.length}</strong> 个文件（存储：{mountId}）
            </div>
          {:else}
            <div class="grid grid-cols-2 gap-2.5">
              <div>
                <label class="block text-muted-foreground mb-1" for="sh-mount">存储挂载</label>
                <select
                  id="sh-mount"
                  bind:value={mountId}
                  class="h-8.5 w-full rounded-[var(--radius)] border border-input bg-background px-2.5 text-sm"
                >
                  {#each appStore.mounts as m}
                    <option value={m.id}>{m.name} ({m.id})</option>
                  {/each}
                </select>
              </div>
              <div>
                <label class="block text-muted-foreground mb-1" for="sh-path">
                  {kind === 'dropzone' ? '落地目录' : '文件/目录路径'}
                </label>
                <Input id="sh-path" bind:value={targetPath} placeholder={kind === 'dropzone' ? 'inbox/drops' : 'photos/2026'} />
              </div>
            </div>
          {/if}
          <div>
            <label class="block text-muted-foreground mb-1" for="sh-slug">自定义短链（可选，如 team-docs）</label>
            <Input id="sh-slug" bind:value={slug} placeholder="留空自动生成随机链接" />
          </div>
        {/if}

        <div class="grid grid-cols-3 gap-2.5">
          <div>
            <label class="block text-muted-foreground mb-1" for="sh-exp">有效期（小时，0=永久）</label>
            <Input id="sh-exp" type="number" min="0" bind:value={expireHours} />
          </div>
          {#if kind !== 'dropzone'}
            <div>
              <label class="block text-muted-foreground mb-1" for="sh-dl">次数限制（0=不限）</label>
              <Input id="sh-dl" type="number" min="0" bind:value={maxDownloads} />
            </div>
          {:else}
            <div>
              <label class="block text-muted-foreground mb-1" for="sh-maxf">单文件上限 (MB)</label>
              <Input id="sh-maxf" type="number" min="1" bind:value={maxFileMB} />
            </div>
          {/if}
          <div>
            <label class="block text-muted-foreground mb-1" for="sh-pw">访问口令（可选）</label>
            <Input id="sh-pw" type="password" bind:value={password} placeholder="留空无需密码" />
          </div>
        </div>

        {#if kind === 'dropzone'}
          <label class="flex items-center gap-2 pt-1 cursor-pointer">
            <input type="checkbox" bind:checked={minimal} class="rounded" />
            <span>极简投递模式（投递页仅展示拖拽区和确认提示，不回显任何链接）</span>
          </label>
        {/if}
      </div>

      {#if error}
        <div class="rounded-md bg-red-500/10 border border-red-500/20 px-3 py-2 text-xs text-destructive">{error}</div>
      {/if}

      <div class="flex justify-end gap-2 pt-1">
        <Button variant="ghost" onclick={() => (open = false)}>取消</Button>
        <Button variant="primary" disabled={submitting} onclick={submit}>
          {submitting ? '生成中…' : '创建分享'}
        </Button>
      </div>
    </div>
  {/if}
</Modal>
