// Shared lazy-loaded Markdown renderer with code syntax highlighting (yaml, py, js, ts, go, bash, json, sql, etc.),
// DOMPurify sanitization, copy-code buttons, and on-demand Mermaid diagram rendering.
import './markdown.css';

let hljsPromise: Promise<any> | null = null;

async function getHighlighter() {
  if (!hljsPromise) {
    hljsPromise = (async () => {
      const [
        { default: hljs },
        yaml,
        python,
        javascript,
        typescript,
        go,
        bash,
        json,
        sql,
        xml,
        css,
        rust,
        dockerfile,
        ini,
        diff,
        markdown,
        java,
        cpp,
        nginx,
      ] = await Promise.all([
        import('highlight.js/lib/core'),
        import('highlight.js/lib/languages/yaml'),
        import('highlight.js/lib/languages/python'),
        import('highlight.js/lib/languages/javascript'),
        import('highlight.js/lib/languages/typescript'),
        import('highlight.js/lib/languages/go'),
        import('highlight.js/lib/languages/bash'),
        import('highlight.js/lib/languages/json'),
        import('highlight.js/lib/languages/sql'),
        import('highlight.js/lib/languages/xml'),
        import('highlight.js/lib/languages/css'),
        import('highlight.js/lib/languages/rust'),
        import('highlight.js/lib/languages/dockerfile'),
        import('highlight.js/lib/languages/ini'),
        import('highlight.js/lib/languages/diff'),
        import('highlight.js/lib/languages/markdown'),
        import('highlight.js/lib/languages/java'),
        import('highlight.js/lib/languages/cpp'),
        import('highlight.js/lib/languages/nginx'),
      ]);
      hljs.registerLanguage('yaml', yaml.default);
      hljs.registerLanguage('yml', yaml.default);
      hljs.registerLanguage('python', python.default);
      hljs.registerLanguage('py', python.default);
      hljs.registerLanguage('javascript', javascript.default);
      hljs.registerLanguage('js', javascript.default);
      hljs.registerLanguage('jsx', javascript.default);
      hljs.registerLanguage('typescript', typescript.default);
      hljs.registerLanguage('ts', typescript.default);
      hljs.registerLanguage('tsx', typescript.default);
      hljs.registerLanguage('go', go.default);
      hljs.registerLanguage('golang', go.default);
      hljs.registerLanguage('bash', bash.default);
      hljs.registerLanguage('sh', bash.default);
      hljs.registerLanguage('shell', bash.default);
      hljs.registerLanguage('zsh', bash.default);
      hljs.registerLanguage('json', json.default);
      hljs.registerLanguage('sql', sql.default);
      hljs.registerLanguage('xml', xml.default);
      hljs.registerLanguage('html', xml.default);
      hljs.registerLanguage('svg', xml.default);
      hljs.registerLanguage('css', css.default);
      hljs.registerLanguage('rust', rust.default);
      hljs.registerLanguage('rs', rust.default);
      hljs.registerLanguage('dockerfile', dockerfile.default);
      hljs.registerLanguage('docker', dockerfile.default);
      hljs.registerLanguage('ini', ini.default);
      hljs.registerLanguage('toml', ini.default);
      hljs.registerLanguage('diff', diff.default);
      hljs.registerLanguage('markdown', markdown.default);
      hljs.registerLanguage('md', markdown.default);
      hljs.registerLanguage('java', java.default);
      hljs.registerLanguage('cpp', cpp.default);
      hljs.registerLanguage('c', cpp.default);
      hljs.registerLanguage('nginx', nginx.default);
      return hljs;
    })();
  }
  return hljsPromise;
}

function escapeHtml(s: string): string {
  return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}

export async function renderMarkdown(md: string): Promise<string> {
  const [{ Marked }, dompurifyMod, hljs] = await Promise.all([
    import('marked'),
    import('dompurify'),
    getHighlighter(),
  ]);

  const marked = new Marked({
    gfm: true,
    breaks: true,
    renderer: {
      code({ text, lang }: { text: string; lang?: string }) {
        const cleanLang = (lang || '').trim().toLowerCase().split(/\s+/)[0];
        if (cleanLang === 'mermaid') {
          return `<pre class="cubby-mermaid"><code class="language-mermaid">${escapeHtml(text)}</code></pre>`;
        }
        let highlighted: string;
        if (cleanLang && hljs.getLanguage(cleanLang)) {
          highlighted = hljs.highlight(text, { language: cleanLang, ignoreIllegals: true }).value;
        } else {
          highlighted = escapeHtml(text);
        }
        const label = cleanLang || 'text';
        return `<div class="cubby-code-block"><div class="cubby-code-head"><span>${escapeHtml(label)}</span><button type="button" class="cubby-copy-code" data-copy-code="1">复制</button></div><pre><code class="hljs language-${escapeHtml(label)}">${highlighted}</code></pre></div>`;
      },
    },
  });

  const rawHtml = await marked.parse(md || '');
  return dompurifyMod.default.sanitize(rawHtml, {
    ADD_ATTR: ['data-copy-code', 'class', 'target'],
  });
}

/**
 * Enhances a rendered Markdown DOM container:
 *  - Upgrades Obsidian/GitHub-style `![demo.mp4](url)` / `![bgm.mp3](url)` images into native video/audio players
 *  - Wires up all `.cubby-copy-code` buttons using our HTTP-safe copyToClipboard
 *  - Lazily loads & renders Mermaid diagrams ONLY if `.language-mermaid` blocks exist
 */
const VIDEO_SRC_RE = /\.(mp4|webm|mov|m4v|ogv)(?:[?#].*)?$/i;
const AUDIO_SRC_RE = /\.(mp3|wav|ogg|opus|m4a|flac|aac)(?:[?#].*)?$/i;

export async function hydrateMarkdownContainer(container: HTMLElement, isDark: boolean) {
  const { copyToClipboard } = await import('./clipboard');

  // Upgrade Obsidian/GitHub-style video/audio embeds (`![clip.mp4](url)` / `![song.mp3](url)`)
  container.querySelectorAll<HTMLImageElement>('img[src]').forEach((img) => {
    const src = img.getAttribute('src') || '';
    if (!src) return;
    if (VIDEO_SRC_RE.test(src)) {
      const video = document.createElement('video');
      video.src = src;
      video.controls = true;
      video.playsInline = true;
      video.preload = 'metadata';
      video.className = 'cubby-md-video';
      if (img.alt) video.title = img.alt;
      img.replaceWith(video);
    } else if (AUDIO_SRC_RE.test(src)) {
      const audio = document.createElement('audio');
      audio.src = src;
      audio.controls = true;
      audio.preload = 'metadata';
      audio.className = 'cubby-md-audio';
      if (img.alt) audio.title = img.alt;
      img.replaceWith(audio);
    }
  });

  // Wire code copy buttons
  container.querySelectorAll<HTMLButtonElement>('button[data-copy-code]').forEach((btn) => {
    if (btn.dataset.wired) return;
    btn.dataset.wired = '1';
    btn.addEventListener('click', async () => {
      const codeEl = btn.closest('.cubby-code-block')?.querySelector('pre code');
      const ok = await copyToClipboard(codeEl?.textContent || '');
      btn.textContent = ok ? '已复制 ✓' : '复制失败';
      setTimeout(() => {
        btn.textContent = '复制';
      }, 1500);
    });
  });

  // Conditionally lazy-load Mermaid only when mermaid blocks exist
  const blocks = container.querySelectorAll('pre code.language-mermaid');
  if (blocks.length === 0) return;
  const mermaidMod = await import('mermaid');
  const mermaid = mermaidMod.default;
  mermaid.initialize({
    startOnLoad: false,
    theme: isDark ? 'dark' : 'neutral',
    securityLevel: 'strict',
  });
  for (let i = 0; i < blocks.length; i++) {
    const code = blocks[i];
    const src = code.textContent || '';
    try {
      const { svg } = await mermaid.render(`mmd-${Date.now()}-${i}`, src);
      const wrap = document.createElement('div');
      wrap.className = 'my-3 flex justify-center overflow-x-auto';
      wrap.innerHTML = svg;
      code.parentElement?.replaceWith(wrap);
    } catch {}
  }
}
