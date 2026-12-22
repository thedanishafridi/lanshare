// Redraws the tray and exe icons from the page's own bee and ghost.
//   node scripts/icons.mjs <chrome.exe>
// Writes internal/tray/icons/*.png and cmd/lanshare/rsrc_windows_amd64.syso, which `go build` links
// into the exe by itself. Needed only after the drawings in index.html change.
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const chrome = process.argv[2] || 'C:/Program Files/Google/Chrome/Application/chrome.exe';
const html = readFileSync('internal/web/static/index.html', 'utf8');
const bee = decodeURIComponent(html.match(/rel="icon"[^>]*href="data:image\/svg\+xml,([^"]+)"/)[1]).replace(/<style>[\s\S]*?<\/style>/, '');
const ghost = html.match(/class="gh-fill"[^>]* d="([^"]+)"/)[1];
const tmp = mkdtempSync(join(tmpdir(), 'lsicons-'));

function render(svg, css, px) {
  const page = join(tmp, 'i.html');
  const png = join(tmp, 'i.png');
  writeFileSync(page, `<style>*{margin:0}body{width:${px}px;height:${px}px;overflow:hidden}svg{display:block;width:${px}px;height:${px}px}${css}</style>${svg}`);
  execFileSync(chrome, ['--headless=new', '--disable-gpu', '--hide-scrollbars', '--default-background-color=00000000', '--force-device-scale-factor=1',
    `--user-data-dir=${join(tmp, 'profile')}`, '--window-size=512,512', `--screenshot=${png}`, `file:///${page.replaceAll('\\', '/')}`], { stdio: 'ignore' });
  // The window can't be as small as an icon, so ffmpeg cuts the corner out.
  const out = join(tmp, 'o.png');
  execFileSync('ffmpeg', ['-y', '-loglevel', 'error', '-i', png, '-vf', `crop=${px}:${px}:0:0,format=rgba`, out]);
  return readFileSync(out);
}

const INK = '#131315';
const PAPER = '#f4f4f5';
const ghostSVG = `<svg viewBox="2 1 20 20"><path fill-rule="evenodd" d="${ghost}"/></svg>`;
const halo = (c) => `filter:${['3px 0', '-3px 0', '0 3px', '0 -3px'].map((o) => `drop-shadow(${o} 0 ${c})`).join(' ')}`;

mkdirSync('internal/tray/icons', { recursive: true });
for (const [name, color] of [['ink', INK], ['paper', PAPER]]) {
  writeFileSync(`internal/tray/icons/bee-${name}.png`, render(bee, `#b{fill:${color}}`, 64));
  writeFileSync(`internal/tray/icons/ghost-${name}.png`, render(ghostSVG, `path{fill:${color}}`, 64));
}

// ---------- The exe's icon and version, as a COFF object holding one .rsrc section ----------

const sizes = [16, 24, 32, 48, 64, 256];
const icons = sizes.map((px) => render(bee, `#b{fill:${INK};${halo('#fff')}}`, px));
const group = Buffer.alloc(6 + 14 * icons.length);
group.writeUInt16LE(1, 2);
group.writeUInt16LE(icons.length, 4);
icons.forEach((png, i) => {
  const o = 6 + 14 * i;
  group.writeUInt8(sizes[i] % 256, o);
  group.writeUInt8(sizes[i] % 256, o + 1);
  group.writeUInt16LE(1, o + 4);
  group.writeUInt16LE(32, o + 6);
  group.writeUInt32LE(png.length, o + 8);
  group.writeUInt16LE(i + 1, o + 12);
});

const pad4 = (b) => Buffer.concat([b, Buffer.alloc((4 - (b.length % 4)) % 4)]);
const wide = (s) => Buffer.from(`${s}\0`, 'utf16le');
function block(key, value, text, children = []) {
  const head = Buffer.alloc(6);
  const body = pad4(Buffer.concat([head, wide(key)]));
  const all = Buffer.concat([pad4(Buffer.concat([body, value])), ...children.map(pad4)]);
  all.writeUInt16LE(all.length, 0);
  all.writeUInt16LE(text ? value.length / 2 : value.length, 2);
  all.writeUInt16LE(text ? 1 : 0, 4);
  return all;
}
const fixed = Buffer.alloc(52);
[0xfeef04bd, 0x10000, 0x10000, 0, 0x10000, 0, 0x3f, 0, 0x40004, 1].forEach((v, i) => fixed.writeUInt32LE(v, i * 4));
const strings = { FileDescription: 'LANShare', ProductName: 'LANShare', InternalName: 'lanshare', OriginalFilename: 'lanshare.exe', FileVersion: '1.0', ProductVersion: '1.0' };
const version = block('VS_VERSION_INFO', fixed, false, [
  block('StringFileInfo', Buffer.alloc(0), true, [
    block('040904b0', Buffer.alloc(0), true, Object.entries(strings).map(([k, v]) => block(k, wide(v), true))),
  ]),
  block('VarFileInfo', Buffer.alloc(0), true, [block('Translation', Buffer.from([0x09, 0x04, 0xb0, 0x04]), false)]),
]);

// Types and ids must be in ascending order.
const tree = [[3, icons.map((d, i) => [i + 1, d])], [14, [[1, group]]], [16, [[1, version]]]];
const leaves = tree.flatMap(([, ids]) => ids.map(([, d]) => d));
const dirSize = (n) => 16 + 8 * n;
let at = dirSize(tree.length);
const typeAt = tree.map(([, ids]) => { const o = at; at += dirSize(ids.length); return o; });
const langAt = leaves.map(() => { const o = at; at += dirSize(1); return o; });
const entryAt = leaves.map(() => { const o = at; at += 16; return o; });
const dataAt = leaves.map((d) => { const o = at; at += (d.length + 7) & ~7; return o; });
const rsrc = Buffer.alloc(at);
const dir = (o, entries) => {
  rsrc.writeUInt16LE(entries.length, o + 14);
  entries.forEach(([id, to, sub], i) => {
    rsrc.writeUInt32LE(id, o + 16 + 8 * i);
    rsrc.writeUInt32LE((to | (sub ? 0x80000000 : 0)) >>> 0, o + 20 + 8 * i);
  });
};
dir(0, tree.map(([type], i) => [type, typeAt[i], true]));
let n = 0;
tree.forEach(([, ids], i) => dir(typeAt[i], ids.map(([id]) => [id, langAt[n++], true])));
leaves.forEach((d, i) => {
  dir(langAt[i], [[0x409, entryAt[i], false]]);
  rsrc.writeUInt32LE(dataAt[i], entryAt[i]); // the linker adds the section's address
  rsrc.writeUInt32LE(d.length, entryAt[i] + 4);
  d.copy(rsrc, dataAt[i]);
});

const relocs = Buffer.alloc(10 * leaves.length);
entryAt.forEach((o, i) => {
  relocs.writeUInt32LE(o, i * 10);
  relocs.writeUInt16LE(3, i * 10 + 8); // IMAGE_REL_AMD64_ADDR32NB
});
const head = Buffer.alloc(60);
head.writeUInt16LE(0x8664, 0);
head.writeUInt16LE(1, 2);
head.writeUInt32LE(60 + rsrc.length + relocs.length, 8);
head.writeUInt32LE(1, 12);
head.write('.rsrc', 20, 'latin1');
head.writeUInt32LE(rsrc.length, 36);
head.writeUInt32LE(60, 40);
head.writeUInt32LE(60 + rsrc.length, 44);
head.writeUInt16LE(leaves.length, 52);
head.writeUInt32LE(0x40000040, 56);
const symbol = Buffer.alloc(18 + 4);
symbol.write('.rsrc', 0, 'latin1');
symbol.writeUInt16LE(1, 12);
symbol.writeUInt8(3, 16);
symbol.writeUInt32LE(4, 18); // empty string table
writeFileSync('cmd/lanshare/rsrc_windows_amd64.syso', Buffer.concat([head, rsrc, relocs, symbol]));
rmSync(tmp, { recursive: true, force: true });
console.log(`icons ok, exe icon sizes ${sizes.join(' ')}`);
