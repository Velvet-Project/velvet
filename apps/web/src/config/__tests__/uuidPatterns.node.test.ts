// @vitest-environment node

import fs from 'fs';
import path from 'path';
import { fileURLToPath } from 'url';

import { describe, expect, it } from 'vitest';

// Core issues version 7 ids for new catalog items, and older items keep version 4. An id check
// that pins the version digit rejects new items, so every UUID pattern accepts any version.
const VERSION_PINNED = /\[0-9a-f\]\{4\}-\[(?:\d-\d|\d+)\]\[0-9a-f\]\{3\}/i;

const srcRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');

const sourceFiles = (dir: string): string[] =>
  fs.readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) return entry.name === '__tests__' ? [] : sourceFiles(full);
    return /\.(js|ts|tsx)$/.test(entry.name) && !/\.test\./.test(entry.name) ? [full] : [];
  });

describe('UUID patterns', () => {
  it('accept every UUID version', () => {
    const pinned = sourceFiles(srcRoot).flatMap((file) =>
      fs
        .readFileSync(file, 'utf8')
        .split('\n')
        .flatMap((line, index) =>
          VERSION_PINNED.test(line) ? [`${path.relative(srcRoot, file)}:${index + 1}`] : []
        )
    );
    expect(pinned).toEqual([]);
  });

  it('flags a pinned version digit', () => {
    expect(VERSION_PINNED.test('[0-9a-f]{4}-[1-5][0-9a-f]{3}')).toBe(true);
    expect(VERSION_PINNED.test('[0-9a-f]{4}-[4][0-9a-f]{3}')).toBe(true);
    expect(VERSION_PINNED.test('[0-9a-f]{4}-[0-9a-f]{4}')).toBe(false);
  });
});
