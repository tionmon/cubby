// Extension & preview classification adapted from storageui (Apache-2.0 License).

export type FileKind =
  | 'folder'
  | 'image'
  | 'video'
  | 'audio'
  | 'pdf'
  | 'docx'
  | 'xlsx'
  | 'markdown'
  | 'html'
  | 'text'
  | 'archive'
  | 'binary';

const EXT_MAP: Record<string, FileKind> = {
  // Images
  png: 'image', jpg: 'image', jpeg: 'image', gif: 'image', webp: 'image',
  bmp: 'image', ico: 'image', avif: 'image', jxl: 'image', tiff: 'image', tif: 'image',
  // SVG intentionally goes to sandbox html viewer (never inline same-origin)
  svg: 'html',
  // Video
  mp4: 'video', webm: 'video', mov: 'video', mkv: 'video', m4v: 'video', ogv: 'video', avi: 'video',
  // Audio
  mp3: 'audio', wav: 'audio', ogg: 'audio', opus: 'audio', flac: 'audio', m4a: 'audio', aac: 'audio',
  // Documents
  pdf: 'pdf',
  docx: 'docx',
  xlsx: 'xlsx', xls: 'xlsx', csv: 'xlsx', ods: 'xlsx',
  // Markdown
  md: 'markdown', mdx: 'markdown', markdown: 'markdown',
  // HTML / XML (sandboxed)
  html: 'html', htm: 'html', xhtml: 'html',
  // Code & plain text
  txt: 'text', log: 'text', json: 'text', jsonc: 'text', yaml: 'text', yml: 'text', toml: 'text',
  ini: 'text', conf: 'text', cfg: 'text', env: 'text', xml: 'text',
  js: 'text', mjs: 'text', cjs: 'text', ts: 'text', mts: 'text', jsx: 'text', tsx: 'text',
  svelte: 'text', vue: 'text', css: 'text', scss: 'text', less: 'text',
  go: 'text', rs: 'text', py: 'text', rb: 'text', php: 'text', java: 'text', kt: 'text',
  c: 'text', h: 'text', cpp: 'text', hpp: 'text', cc: 'text', cs: 'text', swift: 'text',
  sh: 'text', bash: 'text', zsh: 'text', fish: 'text', ps1: 'text', bat: 'text', cmd: 'text',
  sql: 'text', graphql: 'text', gql: 'text', proto: 'text', dockerfile: 'text', makefile: 'text',
  gitignore: 'text', editorconfig: 'text',
  // Archives
  zip: 'archive', tar: 'archive', gz: 'archive', tgz: 'archive', bz2: 'archive', xz: 'archive',
  '7z': 'archive', rar: 'archive', zst: 'archive',
};

const TEXT_FILENAMES = new Set([
  'dockerfile', 'makefile', 'readme', 'license', 'changelog', 'procfile',
  '.gitignore', '.gitattributes', '.env', '.env.example', '.dockerignore', '.editorconfig',
]);

export function getExtension(name: string): string {
  const base = name.split('/').pop() || name;
  const dot = base.lastIndexOf('.');
  if (dot <= 0 || dot === base.length - 1) return '';
  return base.slice(dot + 1).toLowerCase();
}

export function classifyFile(name: string, isDir = false, mime = ''): FileKind {
  if (isDir) return 'folder';
  const base = (name.split('/').pop() || name).toLowerCase();
  const ext = getExtension(base);
  if (ext && EXT_MAP[ext]) return EXT_MAP[ext];
  if (TEXT_FILENAMES.has(base)) return 'text';
  if (mime) {
    const m = mime.toLowerCase();
    if (m === 'image/svg+xml' || m === 'text/html') return 'html';
    if (m.startsWith('image/')) return 'image';
    if (m.startsWith('video/')) return 'video';
    if (m.startsWith('audio/')) return 'audio';
    if (m === 'application/pdf') return 'pdf';
    if (m.startsWith('text/') || m === 'application/json' || m === 'application/xml') return 'text';
  }
  return 'binary';
}

export function isPreviewable(kind: FileKind): boolean {
  return kind !== 'folder' && kind !== 'archive' && kind !== 'binary';
}

export function isEditableText(kind: FileKind): boolean {
  return kind === 'text' || kind === 'markdown';
}
