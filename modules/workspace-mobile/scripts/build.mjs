import { build } from 'esbuild';
import { mkdir, readFile, writeFile, cp } from 'node:fs/promises';
import { randomBytes } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import path from 'node:path';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const desktop = path.resolve(root, '../workspace-electron');
const output = path.join(root, 'dist');
const nonce = randomBytes(24).toString('base64');
const manifest = JSON.parse(await readFile(path.join(root, 'package.json'), 'utf8'));
const alias = Object.fromEntries(Object.keys(manifest.dependencies)
  .filter(name => name.startsWith('@codemirror/') || name.startsWith('@lezer/'))
  .map(name => [name, fileURLToPath(import.meta.resolve(name))]));
await mkdir(output, { recursive: true });
await build({ entryPoints: [path.join(root, 'renderer/app.js')], outfile: path.join(output, 'app.js'),
  bundle: true, format: 'esm', platform: 'browser', target: 'safari17',
  alias, nodePaths: [path.join(root, 'node_modules')], define: { __LOOM_EDITOR_NONCE__: JSON.stringify(nonce) } });
await writeFile(path.join(output, 'index.html'), (await readFile(path.join(root, 'renderer/index.html'), 'utf8')).replaceAll('LOOM_STYLE_NONCE', nonce));
await cp(path.join(root, 'renderer/styles.css'), path.join(output, 'mobile.css'));
await cp(path.join(desktop, 'renderer/themes.css'), path.join(output, 'themes.css'));
await cp(path.join(desktop, 'renderer/work.css'), path.join(output, 'work.css'));
await cp(path.join(desktop, 'renderer/inbox.css'), path.join(output, 'inbox.css'));
// Reuse document styling, not desktop navigation, titlebars or dashboard layout.
const desktopCSS = await readFile(path.join(desktop, 'renderer/styles.css'), 'utf8');
await writeFile(path.join(output, 'editor.css'), `@scope (.editor-host, .loom-pdf) {\n${desktopCSS}\n}\n`);
const katex = path.join(root, 'node_modules/katex/dist');
await cp(path.join(katex, 'katex.min.css'), path.join(output, 'katex.css'));
await cp(path.join(katex, 'fonts'), path.join(output, 'fonts'), { recursive: true });
const pdf = path.join(root, 'node_modules/pdfjs-dist');
await cp(path.join(pdf, 'build/pdf.worker.mjs'), path.join(output, 'pdf.worker.mjs'));
for (const [source, destination] of [['cmaps', 'pdf-cmaps'], ['standard_fonts', 'pdf-fonts'], ['wasm', 'pdf-wasm'], ['web/images', 'pdf-images']])
  await cp(path.join(pdf, source), path.join(output, destination), { recursive: true });
const pdfCSS = (await readFile(path.join(pdf, 'web/pdf_viewer.css'), 'utf8')).replaceAll(':root', ':scope').replaceAll('url(images/', 'url(pdf-images/');
await writeFile(path.join(output, 'pdf-viewer.css'), `@scope (.loom-pdf) {\n${pdfCSS}\n}\n`);
