<script lang="ts">
  import { classifyFile } from '$lib/file-kind';
  import {
    Folder,
    Image,
    Film,
    Music,
    FileText,
    FileSpreadsheet,
    FileCode,
    FileArchive,
    File,
    Globe,
  } from '@lucide/svelte';

  interface Props {
    name: string;
    isDir?: boolean;
    mime?: string;
    size?: number;
  }

  let { name, isDir = false, mime = '', size = 18 }: Props = $props();
  let kind = $derived(classifyFile(name, isDir, mime));
</script>

{#if kind === 'folder'}
  <Folder {size} class="text-amber-500 shrink-0 fill-amber-500/15" />
{:else if kind === 'image'}
  <Image {size} class="text-sky-500 shrink-0" />
{:else if kind === 'video'}
  <Film {size} class="text-purple-500 shrink-0" />
{:else if kind === 'audio'}
  <Music {size} class="text-pink-500 shrink-0" />
{:else if kind === 'pdf'}
  <FileText {size} class="text-red-500 shrink-0" />
{:else if kind === 'docx'}
  <FileText {size} class="text-blue-500 shrink-0" />
{:else if kind === 'xlsx'}
  <FileSpreadsheet {size} class="text-emerald-500 shrink-0" />
{:else if kind === 'markdown' || kind === 'text'}
  <FileCode {size} class="text-neutral-500 dark:text-neutral-400 shrink-0" />
{:else if kind === 'html'}
  <Globe {size} class="text-orange-500 shrink-0" />
{:else if kind === 'archive'}
  <FileArchive {size} class="text-yellow-600 dark:text-yellow-400 shrink-0" />
{:else}
  <File {size} class="text-muted-foreground shrink-0" />
{/if}
