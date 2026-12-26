/**
 * Copies text to the system clipboard reliably on BOTH HTTPS/localhost (Clipboard API)
 * and LAN HTTP origins (e.g. http://192.168.x.x:8080 where navigator.clipboard is unavailable).
 */
export async function copyToClipboard(text: string): Promise<boolean> {
  if (!text) return false;

  // 1. Modern Clipboard API in secure contexts
  if (typeof navigator !== 'undefined' && window.isSecureContext && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Fall through to execCommand fallback
    }
  }

  // 2. Fallback for non-HTTPS LAN HTTP origins (http://192.168.x.x)
  try {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.top = '0';
    ta.style.left = '-9999px';
    ta.style.opacity = '0';
    document.body.appendChild(ta);

    const active = document.activeElement as HTMLElement | null;
    ta.focus({ preventScroll: true });
    ta.select();
    ta.setSelectionRange(0, text.length);
    const ok = document.execCommand('copy');
    document.body.removeChild(ta);
    active?.focus?.({ preventScroll: true });
    return ok;
  } catch {
    return false;
  }
}
