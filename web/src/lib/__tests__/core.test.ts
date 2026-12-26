import { describe, expect, it } from 'vitest';
import { classifyFile, isEditableText, isPreviewable } from '../file-kind';
import { formatMarkdownShare, getDirectLinkCapability } from '../direct-link';
import { formatPickupCode, normalizePickupCode } from '../pickup-code';
import { calcGridRange, calcListRange } from '../virtual';
import { parseRoute } from '../router.svelte';

describe('file-kind', () => {
  it('classifies common extensions accurately', () => {
    expect(classifyFile('photo.webp')).toBe('image');
    expect(classifyFile('clip.mp4')).toBe('video');
    expect(classifyFile('song.flac')).toBe('audio');
    expect(classifyFile('report.pdf')).toBe('pdf');
    expect(classifyFile('spec.docx')).toBe('docx');
    expect(classifyFile('budget.xlsx')).toBe('xlsx');
    expect(classifyFile('README.md')).toBe('markdown');
    expect(classifyFile('main.go')).toBe('text');
    expect(classifyFile('Dockerfile')).toBe('text');
    expect(classifyFile('archive.tar.gz')).toBe('archive');
    expect(classifyFile('dir', true)).toBe('folder');
  });

  it('routes HTML and SVG to sandboxed html kind', () => {
    expect(classifyFile('page.html')).toBe('html');
    expect(classifyFile('vector.svg')).toBe('html');
    expect(classifyFile('unknown', false, 'image/svg+xml')).toBe('html');
  });

  it('determines previewable and editable flags', () => {
    expect(isPreviewable('pdf')).toBe(true);
    expect(isPreviewable('archive')).toBe(false);
    expect(isEditableText('text')).toBe(true);
    expect(isEditableText('markdown')).toBe(true);
    expect(isEditableText('pdf')).toBe(false);
  });
});

describe('pickup-code', () => {
  it('normalizes ambiguous characters and strips hyphens/spaces', () => {
    expect(normalizePickupCode('abc-def')).toBe('ABCDEF');
    expect(normalizePickupCode('i l o 0 1')).toBe('11001');
    expect(normalizePickupCode('aI0-oL9')).toBe('A10019');
    expect(normalizePickupCode('U$#@ab-12')).toBe('AB12');
  });

  it('formats 6-char and 8-char codes cleanly', () => {
    expect(formatPickupCode('ab12cd')).toBe('AB1-2CD');
    expect(formatPickupCode('ab12cd34')).toBe('AB12-CD34');
  });
});

describe('virtualization math', () => {
  it('computes bounded list slice and offsets', () => {
    const r = calcListRange(1000, 40, 400, 400, 2);
    expect(r.totalHeight).toBe(40000);
    expect(r.startIndex).toBe(8);
    expect(r.endIndex).toBe(22);
    expect(r.offsetTop).toBe(320);
  });

  it('computes grid columns and slices', () => {
    const r = calcGridRange(100, 800, 150, 160, 12, 0, 500, 1);
    expect(r.columns).toBe(5);
    expect(r.startIndex).toBe(0);
    expect(r.endIndex).toBe(20);
  });
});

describe('router parser', () => {
  it('parses paths, segments, and query strings', () => {
    const r = parseRoute('/files/home/photos/', '?view=gallery&q=2026');
    expect(r.path).toBe('/files/home/photos');
    expect(r.segments).toEqual(['files', 'home', 'photos']);
    expect(r.query.get('view')).toBe('gallery');
    expect(r.query.get('q')).toBe('2026');
  });
});

describe('direct-link capability matrix', () => {
  it('maps scripts, media, html/svg, archives, and folders accurately', () => {
    expect(getDirectLinkCapability('docs', true)).toBeNull();

    const sh = getDirectLinkCapability('deploy.sh');
    expect(sh?.isRawText).toBe(true);
    expect(sh?.rawLabel).toBe('复制 AI 纯文本直链');
    expect(sh?.mdTemplate).toBe('link');

    const img = getDirectLinkCapability('cover.png');
    expect(img?.mdTemplate).toBe('embed');
    expect(img?.mdLabel).toBe('复制 Markdown 图片');

    const vid = getDirectLinkCapability('demo.mp4');
    expect(vid?.mdTemplate).toBe('embed');
    expect(vid?.mdLabel).toBe('复制 Markdown 视频');

    const aud = getDirectLinkCapability('track.mp3');
    expect(aud?.mdTemplate).toBe('embed');
    expect(aud?.mdLabel).toBe('复制 Markdown 音频');

    const svg = getDirectLinkCapability('logo.svg');
    expect(svg?.isRawText).toBe(true);
    expect(svg?.rawLabel).toBe('复制源码纯文本直链');
    expect(svg?.mdTemplate).toBe('link');

    const zip = getDirectLinkCapability('release.zip');
    expect(zip?.isRawText).toBe(false);
    expect(zip?.mdTemplate).toBe('link');
  });

  it('formats Obsidian/GitHub style Markdown snippets cleanly', () => {
    expect(formatMarkdownShare('demo.mp4', 'http://h/r/abc/demo.mp4', 'embed')).toBe('![demo.mp4](http://h/r/abc/demo.mp4)');
    expect(formatMarkdownShare('deploy.sh', 'http://h/r/abc/deploy.sh', 'link')).toBe('[deploy.sh](http://h/r/abc/deploy.sh)');
    expect(formatMarkdownShare('a[1].png', 'http://h/r/abc/a (1).png', 'embed')).toBe('![a\\[1\\].png](http://h/r/abc/a%20%281%29.png)');
  });
});
