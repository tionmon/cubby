import { apiPost } from './api';
import { classifyFile, type FileKind } from './file-kind';
import type { Share } from './types';

export interface DirectLinkCapability {
  kind: FileKind;
  rawLabel: string;
  mdLabel: string;
  mdTemplate: 'embed' | 'link';
  isRawText: boolean;
}

export interface EnsureDirectResp {
  share: Share;
  token: string;
  filename: string;
  raw_url: string;
}

// Per-file capability matrix: maps every file kind to its appropriate direct-link & Markdown share actions.
// Directories return null (single-file direct raw links do not apply to folders).
export function getDirectLinkCapability(name: string, isDir = false, mime = ''): DirectLinkCapability | null {
  if (isDir) return null;
  const kind = classifyFile(name, false, mime);
  switch (kind) {
    case 'text':
    case 'markdown':
      return {
        kind,
        rawLabel: '复制 AI 纯文本直链',
        mdLabel: '复制 Markdown 链接',
        mdTemplate: 'link',
        isRawText: true,
      };
    case 'html':
      return {
        kind,
        rawLabel: '复制源码纯文本直链',
        mdLabel: '复制 Markdown 链接',
        mdTemplate: 'link',
        isRawText: true,
      };
    case 'image':
      return {
        kind,
        rawLabel: '复制图片直链',
        mdLabel: '复制 Markdown 图片',
        mdTemplate: 'embed',
        isRawText: false,
      };
    case 'video':
      return {
        kind,
        rawLabel: '复制视频直链',
        mdLabel: '复制 Markdown 视频',
        mdTemplate: 'embed',
        isRawText: false,
      };
    case 'audio':
      return {
        kind,
        rawLabel: '复制音频直链',
        mdLabel: '复制 Markdown 音频',
        mdTemplate: 'embed',
        isRawText: false,
      };
    default:
      return {
        kind,
        rawLabel: '复制文件直链',
        mdLabel: '复制 Markdown 链接',
        mdTemplate: 'link',
        isRawText: false,
      };
  }
}

// Formats a Markdown share snippet (Obsidian / GitHub style: ![name](url) for image/video/audio, [name](url) for others).
export function formatMarkdownShare(name: string, url: string, template: 'embed' | 'link'): string {
  const safeLabel = name.replace(/([\\[\]])/g, '\\$1');
  const safeUrl = url.replace(/ /g, '%20').replace(/\(/g, '%28').replace(/\)/g, '%29');
  return template === 'embed' ? `![${safeLabel}](${safeUrl})` : `[${safeLabel}](${safeUrl})`;
}

// In-memory cache so repeated right-click copy calls for the same file are instant & synchronous.
const directUrlCache = new Map<string, string>();

export function getCachedDirectRawUrl(mountId: string, path: string): string | undefined {
  return directUrlCache.get(`${mountId}:${path}`);
}

export async function ensureDirectRawUrl(mountId: string, path: string): Promise<string> {
  const res = await apiPost<EnsureDirectResp>('/api/shares/direct', { mount_id: mountId, path });
  const abs = `${window.location.origin}${res.raw_url}`;
  directUrlCache.set(`${mountId}:${path}`, abs);
  return abs;
}

export function invalidateDirectRawUrlCache(mountId?: string, path?: string) {
  if (!mountId) {
    directUrlCache.clear();
    return;
  }
  if (path === undefined) {
    const prefix = `${mountId}:`;
    for (const key of directUrlCache.keys()) {
      if (key.startsWith(prefix)) directUrlCache.delete(key);
    }
    return;
  }
  const cleanPath = path.replace(/^\/+|\/+$/g, '');
  const exactKey = `${mountId}:${path}`;
  const normKey = `${mountId}:${cleanPath}`;
  const childPrefix = cleanPath ? `${mountId}:${cleanPath}/` : `${mountId}:`;
  for (const key of directUrlCache.keys()) {
    if (key === exactKey || key === normKey || key.startsWith(childPrefix)) {
      directUrlCache.delete(key);
    }
  }
}

// Builds the direct /r/{token}[/{filename}] URL for a single-file link share in SharesPage.
export function buildShareDirectRawUrl(sh: Share): string | null {
  if (sh.kind !== 'link' || sh.is_dir || !sh.items || sh.items.length !== 1) return null;
  const origin = window.location.origin;
  const token = sh.slug || sh.id;
  const name = sh.items[0].name || sh.title;
  if (sh.slug && sh.slug.includes('.')) {
    return `${origin}/r/${encodeURIComponent(token)}`;
  }
  return `${origin}/r/${encodeURIComponent(token)}/${encodeURIComponent(name)}`;
}
