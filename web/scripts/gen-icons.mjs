// Generates the PWA icons in public/icons from one small geometric mark.
// Run: node scripts/gen-icons.mjs  (no dependencies; output is committed)
import { writeFileSync } from "node:fs";
import { deflateSync } from "node:zlib";

const INK = [0x1d, 0x1c, 0x1a];
const CREAM = [0xf4, 0xef, 0xe6];

// Mark in unit coordinates: a cream speech bubble with an ink dot.
function inMark(x, y) {
  const dx = x - 0.5, dy = y - 0.46;
  const inCircle = dx * dx + dy * dy <= 0.27 * 0.27;
  const inTail = inTriangle(x, y, [0.27, 0.8], [0.33, 0.58], [0.5, 0.68]);
  const ex = x - 0.5, ey = y - 0.46;
  const inDot = ex * ex + ey * ey <= 0.075 * 0.075;
  return (inCircle || inTail) && !inDot;
}
function inTriangle(x, y, a, b, c) {
  const s = (p, q) => (x - q[0]) * (p[1] - q[1]) - (p[0] - q[0]) * (y - q[1]);
  const d1 = s(a, b), d2 = s(b, c), d3 = s(c, a);
  return !((d1 < 0 || d2 < 0 || d3 < 0) && (d1 > 0 || d2 > 0 || d3 > 0));
}
function inRoundRect(x, y, r) {
  const qx = Math.max(Math.abs(x - 0.5) - (0.5 - r), 0);
  const qy = Math.max(Math.abs(y - 0.5) - (0.5 - r), 0);
  return qx * qx + qy * qy <= r * r;
}

/** scale < 1 shrinks the mark into the maskable safe zone; radius 0 = full bleed. */
function render(size, { scale = 1, radius = 0 }) {
  const SS = 4;
  const px = Buffer.alloc(size * size * 4);
  for (let j = 0; j < size; j++) {
    for (let i = 0; i < size; i++) {
      let bg = 0, mark = 0;
      for (let sj = 0; sj < SS; sj++) {
        for (let si = 0; si < SS; si++) {
          const x = (i + (si + 0.5) / SS) / size;
          const y = (j + (sj + 0.5) / SS) / size;
          if (radius > 0 && !inRoundRect(x, y, radius)) continue;
          bg++;
          if (inMark(0.5 + (x - 0.5) / scale, 0.5 + (y - 0.5) / scale)) mark++;
        }
      }
      const o = (j * size + i) * 4;
      const t = bg ? mark / bg : 0;
      for (let k = 0; k < 3; k++) px[o + k] = Math.round(INK[k] + (CREAM[k] - INK[k]) * t);
      px[o + 3] = Math.round((bg / (SS * SS)) * 255);
    }
  }
  return png(size, px);
}

function png(size, rgba) {
  const raw = Buffer.alloc((size * 4 + 1) * size);
  for (let y = 0; y < size; y++) rgba.copy(raw, y * (size * 4 + 1) + 1, y * size * 4, (y + 1) * size * 4);
  const chunk = (type, data) => {
    const len = Buffer.alloc(4);
    len.writeUInt32BE(data.length);
    const td = Buffer.concat([Buffer.from(type), data]);
    const crc = Buffer.alloc(4);
    crc.writeUInt32BE(crc32(td) >>> 0);
    return Buffer.concat([len, td, crc]);
  };
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(size, 0);
  ihdr.writeUInt32BE(size, 4);
  ihdr[8] = 8; ihdr[9] = 6; // 8-bit RGBA
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk("IHDR", ihdr),
    chunk("IDAT", deflateSync(raw, { level: 9 })),
    chunk("IEND", Buffer.alloc(0)),
  ]);
}
function crc32(buf) {
  let c = ~0;
  for (const b of buf) {
    c ^= b;
    for (let k = 0; k < 8; k++) c = (c >>> 1) ^ (0xedb88320 & -(c & 1));
  }
  return ~c;
}

const out = new URL("../public/icons/", import.meta.url);
writeFileSync(new URL("icon-192.png", out), render(192, { radius: 0.22 }));
writeFileSync(new URL("icon-512.png", out), render(512, { radius: 0.22 }));
writeFileSync(new URL("icon-maskable-512.png", out), render(512, { scale: 0.78 }));
writeFileSync(new URL("apple-touch-icon.png", out), render(180, { scale: 0.9 }));
console.log("icons written");
