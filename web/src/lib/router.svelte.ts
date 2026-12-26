// Lightweight zero-dependency History API router (~60 lines) using Svelte 5 runes.

function safeDecodeSegment(seg: string): string {
  try {
    return decodeURIComponent(seg);
  } catch {
    return seg;
  }
}

export function parseRoute(pathname: string, search = ''): { path: string; segments: string[]; query: URLSearchParams } {
  const normalized = pathname.replace(/\/+$/, '') || '/';
  const segments = normalized === '/' ? [] : normalized.slice(1).split('/').map(safeDecodeSegment);
  const query = new URLSearchParams(search.startsWith('?') ? search.slice(1) : search);
  return { path: normalized, segments, query };
}

class Router {
  path = $state('/');
  search = $state('');
  segments = $state<string[]>([]);
  query = $state(new URLSearchParams());

  constructor() {
    if (typeof window !== 'undefined') {
      this.sync();
      window.addEventListener('popstate', () => this.sync());
    }
  }

  sync() {
    const parsed = parseRoute(window.location.pathname, window.location.search);
    this.path = parsed.path;
    this.search = window.location.search;
    this.segments = parsed.segments;
    this.query = parsed.query;
  }

  push(to: string) {
    if (typeof window === 'undefined') return;
    const url = new URL(to, window.location.origin);
    if (url.pathname + url.search === window.location.pathname + window.location.search) return;
    window.history.pushState(null, '', url.pathname + url.search);
    this.sync();
  }

  replace(to: string) {
    if (typeof window === 'undefined') return;
    const url = new URL(to, window.location.origin);
    window.history.replaceState(null, '', url.pathname + url.search);
    this.sync();
  }
}

export const router = new Router();
