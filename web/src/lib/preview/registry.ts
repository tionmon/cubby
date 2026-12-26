import type { Component } from 'svelte';
import type { FileKind } from '../file-kind';

export interface ViewerProps {
  url: string;
  name: string;
  mime?: string;
  kind?: FileKind;
  saveUrl?: string;
  readOnly?: boolean;
  onSaved?: () => void;
}

export const viewers: Partial<Record<FileKind, () => Promise<{ default: Component<ViewerProps> }>>> = {
  image: () => import('./ImageViewer.svelte'),
  video: () => import('./MediaViewer.svelte'),
  audio: () => import('./MediaViewer.svelte'),
  pdf: () => import('./PdfViewer.svelte'),
  docx: () => import('./DocxViewer.svelte'),
  xlsx: () => import('./XlsxViewer.svelte'),
  text: () => import('./CodeViewer.svelte'),
  markdown: () => import('./MarkdownViewer.svelte'),
  html: () => import('./SandboxViewer.svelte'),
};
