export type ThemePref = 'light' | 'dark' | 'system';

class ThemeState {
  pref = $state<ThemePref>('system');
  resolved = $state<'light' | 'dark'>('light');

  constructor() {
    if (typeof window !== 'undefined') {
      const saved = (localStorage.getItem('cubby-theme') as ThemePref | null) || 'system';
      this.pref = saved === 'light' || saved === 'dark' || saved === 'system' ? saved : 'system';
      this.apply();
      const mq = window.matchMedia('(prefers-color-scheme: dark)');
      mq.addEventListener('change', () => {
        if (this.pref === 'system') this.apply();
      });
    }
  }

  set(next: ThemePref) {
    this.pref = next;
    if (typeof window !== 'undefined') {
      localStorage.setItem('cubby-theme', next);
    }
    this.apply();
  }

  cycle() {
    const order: ThemePref[] = ['light', 'dark', 'system'];
    const idx = order.indexOf(this.pref);
    this.set(order[(idx + 1) % order.length]);
  }

  private apply() {
    if (typeof window === 'undefined') return;
    const isDark =
      this.pref === 'dark' ||
      (this.pref === 'system' && window.matchMedia('(prefers-color-scheme: dark)').matches);
    this.resolved = isDark ? 'dark' : 'light';
    document.documentElement.classList.toggle('dark', isDark);
    const meta = document.querySelector('meta[name="theme-color"]');
    if (meta) meta.setAttribute('content', isDark ? '#09090b' : '#ffffff');
  }
}

export const theme = new ThemeState();
