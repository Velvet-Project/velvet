import { readdir, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { promisify } from 'node:util';
import { brotliCompress, gzip } from 'node:zlib';
import type { Plugin } from 'vite';

const br = promisify(brotliCompress);
const gz = promisify(gzip);

// Compress both representations from the same bytes. Include public/ assets copied by Vite.
export const precompress = (): Plugin => ({
  name: 'velvet-precompress',
  apply: 'build',
  async writeBundle({ dir }) {
    if (!dir) return;
    const files = (await readdir(dir, { recursive: true })).filter((file) =>
      /\.(?:js|css|html|svg|json)$/.test(file)
    );
    // Bound memory while compressing large player and XR chunks.
    const worker = async () => {
      for (let file; (file = files.pop());) {
        const path = join(dir, file);
        const bytes = await readFile(path);
        if (bytes.length < 256) continue;
        await Promise.all([
          br(bytes).then((data) => writeFile(path + '.br', data)),
          gz(bytes, { level: 9 }).then((data) => writeFile(path + '.gz', data)),
        ]);
      }
    };
    await Promise.all([worker(), worker()]);
  },
});
