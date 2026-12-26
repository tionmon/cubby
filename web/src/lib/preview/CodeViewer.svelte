<script lang="ts">
  import { untrack } from 'svelte';
  import type { Compartment } from '@codemirror/state';
  import type { EditorView } from '@codemirror/view';
  import type { ViewerProps } from './registry';
  import { getExtension } from '$lib/file-kind';
  import { theme } from '$lib/theme.svelte';
  import Button from '$lib/ui/Button.svelte';

  let { url, name, saveUrl, readOnly = false, onSaved }: ViewerProps = $props();
  let hostEl = $state<HTMLDivElement | null>(null);
  let loading = $state(true);
  let error = $state('');
  let dirty = $state(false);
  let saving = $state(false);
  let saveMsg = $state('');

  let viewInstance = $state.raw<EditorView | null>(null);
  let themeCompartment: Compartment | null = null;

  async function loadLanguage(ext: string) {
    switch (ext) {
      case 'js': case 'mjs': case 'cjs': case 'jsx':
        return (await import('@codemirror/lang-javascript')).javascript({ jsx: ext === 'jsx' });
      case 'ts': case 'mts': case 'tsx':
        return (await import('@codemirror/lang-javascript')).javascript({ typescript: true, jsx: ext === 'tsx' });
      case 'json': case 'jsonc':
        return (await import('@codemirror/lang-json')).json();
      case 'md': case 'markdown':
        return (await import('@codemirror/lang-markdown')).markdown();
      case 'py':
        return (await import('@codemirror/lang-python')).python();
      case 'go':
        return (await import('@codemirror/lang-go')).go();
      case 'html': case 'htm': case 'xml': case 'svg': case 'svelte':
        return (await import('@codemirror/lang-html')).html();
      case 'css': case 'scss':
        return (await import('@codemirror/lang-css')).css();
      default:
        return null;
    }
  }

  async function save() {
    if (!saveUrl || !viewInstance || readOnly || saving) return;
    saving = true;
    saveMsg = '';
    try {
      const content = viewInstance.state.doc.toString();
      const res = await fetch(saveUrl, {
        method: 'PUT',
        credentials: 'same-origin',
        headers: { 'X-Cubby': '1', 'Content-Type': 'text/plain; charset=utf-8' },
        body: content,
      });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      dirty = false;
      saveMsg = '已保存';
      onSaved?.();
      setTimeout(() => (saveMsg = ''), 2000);
    } catch (e) {
      saveMsg = e instanceof Error ? e.message : '保存失败';
    } finally {
      saving = false;
    }
  }

  $effect(() => {
    const srcUrl = url;
    const fileName = name;
    const isReadOnly = readOnly || !saveUrl;
    const host = hostEl;
    if (!host) return;
    let cancelled = false;
    loading = true;
    error = '';
    dirty = false;

    (async () => {
      try {
        const res = await fetch(srcUrl, { credentials: 'same-origin' });
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const text = await res.text();
        if (cancelled) return;

        const [{ basicSetup, EditorView: CMView }, { EditorState, Compartment: CMCompartment }, langExt] = await Promise.all([
          import('codemirror'),
          import('@codemirror/state'),
          loadLanguage(getExtension(fileName)),
        ]);
        if (cancelled) return;

        const compartment = new CMCompartment();
        let initialThemeExt: any = [];
        if (untrack(() => theme.resolved === 'dark')) {
          const { oneDark } = await import('@codemirror/theme-one-dark');
          if (cancelled) return;
          initialThemeExt = oneDark;
        }

        const extensions: any[] = [
          basicSetup,
          CMView.updateListener.of((u) => {
            if (u.docChanged) dirty = true;
          }),
          CMView.theme({
            '&': { height: '100%', fontSize: '13px', fontFamily: 'var(--font-mono)' },
            '.cm-scroller': { overflow: 'auto' },
          }),
          compartment.of(initialThemeExt),
        ];
        if (langExt) extensions.push(langExt);
        if (isReadOnly) {
          extensions.push(EditorState.readOnly.of(true));
        }

        host.innerHTML = '';
        themeCompartment = compartment;
        viewInstance = new CMView({
          doc: text,
          extensions,
          parent: host,
        });
        loading = false;
      } catch (e) {
        if (!cancelled) {
          error = e instanceof Error ? e.message : '加载文本失败';
          loading = false;
        }
      }
    })();

    return () => {
      cancelled = true;
      viewInstance?.destroy();
      viewInstance = null;
      themeCompartment = null;
    };
  });

  $effect(() => {
    const view = viewInstance;
    const compartment = themeCompartment;
    const isDark = theme.resolved === 'dark';
    if (!view || !compartment) return;
    let cancelled = false;

    (async () => {
      let ext: any = [];
      if (isDark) {
        const { oneDark } = await import('@codemirror/theme-one-dark');
        if (cancelled) return;
        ext = oneDark;
      }
      if (cancelled || viewInstance !== view) return;
      view.dispatch({ effects: compartment.reconfigure(ext) });
    })();

    return () => {
      cancelled = true;
    };
  });

  function handleKeydown(e: KeyboardEvent) {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's' && saveUrl && !readOnly) {
      e.preventDefault();
      void save();
    }
  }
</script>

<svelte:window onkeydown={handleKeydown} />

<div class="flex flex-col h-full w-full">
  {#if saveUrl && !readOnly}
    <div class="flex items-center justify-between border-b border-border px-3 py-1.5 bg-surface/60 text-xs">
      <span class="text-muted-foreground">{dirty ? '有未保存更改 (Ctrl+S)' : saveMsg || '可编辑'}</span>
      <Button size="sm" variant={dirty ? 'primary' : 'secondary'} disabled={!dirty || saving} onclick={save}>
        {saving ? '保存中…' : '保存更改'}
      </Button>
    </div>
  {/if}
  {#if loading}
    <div class="py-16 text-center text-sm text-muted-foreground">正在加载代码编辑器…</div>
  {/if}
  {#if error}
    <div class="py-16 text-center text-sm text-destructive">{error}</div>
  {/if}
  <div bind:this={hostEl} class="flex-1 overflow-hidden"></div>
</div>
