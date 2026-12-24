// Makes the app icon, the start picture and the Android and web icons in
// assets/images from our mark, scripts/mark.svg. Any Chrome draws them, no
// extra package:
//
//     CHROME=/path/to/chrome node scripts/make_pictures.cjs
/* global __dirname, Buffer */

const { execFileSync } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');
const zlib = require('node:zlib');

const MARK = fs.readFileSync(path.join(__dirname, 'mark.svg'), 'utf8');
const HEIGHT = 204;
// What stands in the middle, from the left of the mark. It looks centred between
// the middle of its box (81) and the middle of its area (74.5).
const CENTRE = 78;

const DARK = ['#1A1A22', '#0B0B0F'];
const BLACK = ['#000000', '#000000'];
const BLUE = ['#1F6BFF', '#19C6FF'];
const GREY = ['#8A8A8A', '#D0D0D0'];
const WHITE = ['#FFFFFF', '#FFFFFF'];

// mark: its height, as a part of the picture. Without `ground` a picture is transparent.
const APP = 0.58;
const ANDROID = 48 / 108; // Google: at least 48 dp of the 108, and inside the middle 66
const PICTURES = {
  'icon.png': { ground: DARK, mark: APP },
  'icon-dark.png': { mark: APP }, // iOS puts its own dark ground behind it
  'icon-tinted.png': { ground: BLACK, mark: APP, half: GREY }, // iOS gives it one colour
  'splash-icon.png': { mark: APP },
  'android-icon-background.png': { ground: DARK },
  'android-icon-foreground.png': { mark: ANDROID },
  'android-icon-monochrome.png': { mark: ANDROID, half: WHITE },
  'favicon.png': { size: 48, ground: DARK, corner: 14 / 64, mark: 40 / 64 },
};

function svg({ size = 1024, ground, corner = 0, mark, half = BLUE }) {
  const scale = size * mark / HEIGHT;
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${size}" height="${size}">${ground ? `
    <linearGradient id="ground" x1="0" y1="0" x2="0.4" y2="1">
      <stop offset="0" stop-color="${ground[0]}"/><stop offset="1" stop-color="${ground[1]}"/>
    </linearGradient>
    <rect width="${size}" height="${size}" rx="${size * corner}" fill="url(#ground)"/>` : ''}${mark ? `
    <g transform="translate(${size / 2 - CENTRE * scale} ${size * (1 - mark) / 2}) scale(${scale})">
      ${MARK.replaceAll(BLUE[0], half[0]).replaceAll(BLUE[1], half[1])}
    </g>` : ''}
  </svg>`;
}

const base64 = text => Buffer.from(text).toString('base64');
const page = `<body>${Object.entries(PICTURES).map(([name, p]) =>
  `<img id="${name}" src="data:image/svg+xml;base64,${base64(svg(p))}">`).join('')}
<script>
addEventListener('load', () => {
  document.body.textContent = [...document.images].map(img => {
    const canvas = document.createElement('canvas'), pen = canvas.getContext('2d');
    canvas.width = canvas.height = img.naturalWidth;
    pen.drawImage(img, 0, 0);
    const { data } = pen.getImageData(0, 0, canvas.width, canvas.height);
    return img.id + ' ' + btoa(Array.from(data, b => String.fromCharCode(b)).join(''));
  }).join('\\n');
});
</script>`;

/** A small PNG: no metadata, and an alpha channel only if something shines through. Apple refuses an icon with one. */
function png(rgba) {
  const size = Math.sqrt(rgba.length / 4);
  const channels = rgba.every((b, i) => i % 4 !== 3 || b === 255) ? 3 : 4;
  const pixels = rgba.filter((_, i) => i % 4 < channels), row = size * channels;
  const lines = Buffer.alloc((row + 1) * size, 1); // each line: the filter "minus the left neighbour", then its bytes
  pixels.forEach((b, i) => {
    const x = i % row;
    lines[i + Math.floor(i / row) + 1] = x < channels ? b : b - pixels[i - channels];
  });
  const u32 = n => { const b = Buffer.alloc(4); b.writeUInt32BE(n); return b; };
  const chunk = (type, data) => {
    const body = Buffer.concat([Buffer.from(type), data]);
    return Buffer.concat([u32(data.length), body, u32(zlib.crc32(body))]);
  };
  return Buffer.concat([
    Buffer.from('\x89PNG\r\n\x1a\n', 'latin1'),
    chunk('IHDR', Buffer.concat([u32(size), u32(size), Buffer.from([8, channels === 3 ? 2 : 6, 0, 0, 0])])),
    chunk('IDAT', zlib.deflateSync(lines, { level: 9 })),
    chunk('IEND', Buffer.alloc(0)),
  ]);
}

const out = execFileSync(process.env.CHROME || 'google-chrome', [
  '--headless', '--no-sandbox', '--force-color-profile=srgb', '--dump-dom', `data:text/html;base64,${base64(page)}`,
], { encoding: 'utf8', maxBuffer: 1 << 28, stdio: ['ignore', 'pipe', 'inherit'] });
const made = [...out.matchAll(/([\w-]+\.png) ([\w+/=]+)/g)];
if (made.length !== Object.keys(PICTURES).length) throw new Error(`Chrome made ${made.length} pictures`);
for (const [, name, data] of made) {
  fs.writeFileSync(path.join(__dirname, '../assets/images', name), png(Buffer.from(data, 'base64')));
}
