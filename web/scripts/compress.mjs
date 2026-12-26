import fs from 'node:fs';
import path from 'node:path';
import zlib from 'node:zlib';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const distDir = path.resolve(__dirname, '../../internal/webassets/dist');

const BUDGETS = {
  appBrotliKB: 90,
  pubBrotliKB: 40,
};

const COMPRESSIBLE_EXT = new Set(['.html', '.js', '.mjs', '.css', '.svg', '.json', '.txt', '.xml', '.wasm']);

function walk(dir, out = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      walk(full, out);
    } else if (entry.isFile()) {
      out.push(full);
    }
  }
  return out;
}

function parseEntryAssets(htmlPath) {
  if (!fs.existsSync(htmlPath)) return [];
  const html = fs.readFileSync(htmlPath, 'utf8');
  const refs = new Set();
  const patterns = [
    /<script[^>]+src=["']([^"']+)["']/g,
    /<link[^>]+rel=["'](?:stylesheet|modulepreload)["'][^>]+href=["']([^"']+)["']/g,
    /<link[^>]+href=["']([^"']+)["'][^>]+rel=["'](?:stylesheet|modulepreload)["']/g,
  ];
  for (const re of patterns) {
    let m;
    while ((m = re.exec(html)) !== null) {
      const ref = m[1];
      if (ref.startsWith('/assets/') || ref.startsWith('assets/')) {
        refs.add(ref.replace(/^\//, ''));
      }
    }
  }
  return [...refs];
}

if (!fs.existsSync(distDir)) {
  console.error(`dist directory not found: ${distDir}`);
  process.exit(1);
}

const files = walk(distDir).filter((f) => !f.endsWith('.br') && !f.endsWith('.gz'));
const brSizes = new Map();

for (const file of files) {
  const ext = path.extname(file).toLowerCase();
  if (!COMPRESSIBLE_EXT.has(ext)) continue;
  const raw = fs.readFileSync(file);
  if (raw.length < 256) continue;

  const br = zlib.brotliCompressSync(raw, {
    params: {
      [zlib.constants.BROTLI_PARAM_QUALITY]: 11,
      [zlib.constants.BROTLI_PARAM_SIZE_HINT]: raw.length,
    },
  });
  const gz = zlib.gzipSync(raw, { level: 9 });

  fs.writeFileSync(`${file}.br`, br);
  fs.writeFileSync(`${file}.gz`, gz);

  const rel = path.relative(distDir, file).split(path.sep).join('/');
  brSizes.set(rel, { raw: raw.length, br: br.length, gz: gz.length });

  // Remove uncompressed copy for large assets (> 2 KB) so the Go binary only embeds .br + .gz
  // (webassets.Handler serves .br/.gz directly and transparently gunzips .gz if a client sends no Accept-Encoding).
  if (raw.length > 2048 && (ext === '.js' || ext === '.mjs' || ext === '.css')) {
    fs.unlinkSync(file);
  }
}

const sumEntry = (htmlName) => {
  const refs = parseEntryAssets(path.join(distDir, htmlName));
  let brTotal = 0;
  let rawTotal = 0;
  for (const rel of refs) {
    const info = brSizes.get(rel);
    if (info) {
      brTotal += info.br;
      rawTotal += info.raw;
    } else {
      const full = path.join(distDir, rel);
      if (fs.existsSync(full)) {
        const len = fs.statSync(full).size;
        brTotal += len;
        rawTotal += len;
      }
    }
  }
  return { refs, brKB: brTotal / 1024, rawKB: rawTotal / 1024 };
};

const appEntry = sumEntry('index.html');
const pubEntry = sumEntry('p.html');
const entrySet = new Set([...appEntry.refs, ...pubEntry.refs]);

console.log('\n=== Cubby Frontend Compression & Size Budget Report ===');
console.log(`App entry (index.html): ${appEntry.brKB.toFixed(2)} KB br (${appEntry.rawKB.toFixed(1)} KB raw) [budget <= ${BUDGETS.appBrotliKB} KB]`);
for (const r of appEntry.refs) {
  const s = brSizes.get(r);
  console.log(`  - ${r}: ${s ? (s.br / 1024).toFixed(2) : '?'} KB br`);
}

console.log(`Public entry (p.html):  ${pubEntry.brKB.toFixed(2)} KB br (${pubEntry.rawKB.toFixed(1)} KB raw) [budget <= ${BUDGETS.pubBrotliKB} KB]`);
for (const r of pubEntry.refs) {
  const s = brSizes.get(r);
  console.log(`  - ${r}: ${s ? (s.br / 1024).toFixed(2) : '?'} KB br`);
}

const lazyChunks = [...brSizes.entries()]
  .filter(([rel]) => rel.startsWith('assets/') && !entrySet.has(rel))
  .sort((a, b) => b[1].br - a[1].br);

if (lazyChunks.length > 0) {
  console.log(`Lazy chunks (${lazyChunks.length}):`);
  for (const [rel, s] of lazyChunks.slice(0, 15)) {
    console.log(`  - ${rel}: ${(s.br / 1024).toFixed(2)} KB br (${(s.raw / 1024).toFixed(1)} KB raw)`);
  }
}

let failed = false;
if (appEntry.brKB > BUDGETS.appBrotliKB) {
  console.error(`FAIL: App entry core (${appEntry.brKB.toFixed(2)} KB) exceeds ${BUDGETS.appBrotliKB} KB Brotli budget!`);
  failed = true;
}
if (pubEntry.brKB > BUDGETS.pubBrotliKB) {
  console.error(`FAIL: Public entry core (${pubEntry.brKB.toFixed(2)} KB) exceeds ${BUDGETS.pubBrotliKB} KB Brotli budget!`);
  failed = true;
}

if (failed) {
  process.exit(1);
}
fs.writeFileSync(path.join(distDir, '.gitkeep'), '');
console.log('PASS: All frontend size budgets satisfied.\n');
