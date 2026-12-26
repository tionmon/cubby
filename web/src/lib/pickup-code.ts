// Crockford Base32 pickup code normalization & formatting (matches Go backend).

export const CROCKFORD_ALPHABET = '0123456789ABCDEFGHJKMNPQRSTVWXYZ';
const VALID_SET = new Set(CROCKFORD_ALPHABET.split(''));

/**
 * Normalizes user pickup code input:
 * - Uppercase, strips spaces and hyphens
 * - Auto-corrects ambiguous characters: I/L -> 1, O -> 0
 * - Drops any non-Crockford characters
 */
export function normalizePickupCode(input: string): string {
  const mapped = input
    .toUpperCase()
    .replace(/[\s-]+/g, '')
    .replace(/[IL]/g, '1')
    .replace(/O/g, '0');
  let out = '';
  for (const ch of mapped) {
    if (VALID_SET.has(ch)) out += ch;
  }
  return out;
}

/** Formats 6-char code as ABC-DEF, 8-char code as ABCD-EFGH. */
export function formatPickupCode(raw: string): string {
  const clean = normalizePickupCode(raw);
  if (clean.length === 6) return `${clean.slice(0, 3)}-${clean.slice(3)}`;
  if (clean.length === 8) return `${clean.slice(0, 4)}-${clean.slice(4)}`;
  return clean;
}
