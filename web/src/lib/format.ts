export function formatBytes(bytes: number | undefined | null): string {
  if (bytes === undefined || bytes === null || bytes < 0) return '—';
  if (bytes === 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let v = bytes;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`;
}

export function formatRelativeTime(input: string | number | Date | undefined | null): string {
  if (!input) return '—';
  const date = typeof input === 'number' ? new Date(input < 1e12 ? input * 1000 : input) : new Date(input);
  const diffSec = Math.round((Date.now() - date.getTime()) / 1000);
  if (Math.abs(diffSec) < 45) return '刚刚';
  const mins = Math.round(diffSec / 60);
  if (Math.abs(mins) < 60) return mins > 0 ? `${mins} 分钟前` : `${-mins} 分钟后`;
  const hrs = Math.round(mins / 60);
  if (Math.abs(hrs) < 24) return hrs > 0 ? `${hrs} 小时前` : `${-hrs} 小时后`;
  const days = Math.round(hrs / 24);
  if (Math.abs(days) < 30) return days > 0 ? `${days} 天前` : `${-days} 天后`;
  return date.toLocaleDateString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit' });
}

export function formatDateTime(input: string | number | Date | undefined | null): string {
  if (!input) return '—';
  const date = typeof input === 'number' ? new Date(input < 1e12 ? input * 1000 : input) : new Date(input);
  return date.toLocaleString('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
}

export function joinPath(base: string, name: string): string {
  const b = base.replace(/^\/+|\/+$/g, '');
  const n = name.replace(/^\/+|\/+$/g, '');
  if (!b) return n;
  if (!n) return b;
  return `${b}/${n}`;
}

export function parentPath(p: string): string {
  const clean = p.replace(/^\/+|\/+$/g, '');
  const idx = clean.lastIndexOf('/');
  return idx <= 0 ? '' : clean.slice(0, idx);
}

export function baseName(p: string): string {
  const clean = p.replace(/^\/+|\/+$/g, '');
  const idx = clean.lastIndexOf('/');
  return idx < 0 ? clean : clean.slice(idx + 1);
}
