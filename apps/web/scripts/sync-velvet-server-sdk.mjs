import { constants } from 'node:fs';
import { access, cp, copyFile, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { resolve } from 'node:path';
import prettier from 'prettier';

const webRoot = resolve(import.meta.dirname, '..');
const sourceRoot = resolve(webRoot, '..', 'server');
const copies = [
  ...[
    'cache.ts',
    'indexedDB.ts',
    'authorization.ts',
    'storage.ts',
    'scope.ts',
    'outbox.ts',
    'downloadCleanup.ts',
    'syncSession.ts',
    'downloads.ts',
    'account.ts',
    'clearGenerations.ts',
  ].map((file) => [`sdk/typescript/src/offline/${file}`, `src/platform/velvet/offline/${file}`]),
  ['sdk/typescript/src/generated/index.ts', 'src/platform/velvet/generated/index.ts'],
  ['sdk/typescript/src/generated/sdk.gen.ts', 'src/platform/velvet/generated/sdk.gen.ts'],
  ['sdk/typescript/src/generated/client.gen.ts', 'src/platform/velvet/generated/client.gen.ts'],
  ['sdk/typescript/src/generated/types.gen.ts', 'src/platform/velvet/generated/types.gen.ts'],
  ['sdk/typescript/src/presentationPolicy.ts', 'src/platform/velvet/presentationPolicy.ts'],
  ['sdk/typescript/src/nameMatchKey.ts', 'src/platform/velvet/nameMatchKey.ts'],
  ['sdk/typescript/src/nameMatchKeyFold.ts', 'src/platform/velvet/nameMatchKeyFold.ts'],
  ['sdk/typescript/src/nameMatchKeyUnicode.ts', 'src/platform/velvet/nameMatchKeyUnicode.ts'],
  [
    'api/fixtures/presentation-policy-cases.json',
    'src/platform/velvet/fixtures/presentation-policy-cases.json',
  ],
  ['api/fixtures/account-pin-cases.json', 'src/platform/velvet/fixtures/account-pin-cases.json'],
  [
    'api/fixtures/content-category-cases.json',
    'src/platform/velvet/fixtures/content-category-cases.json',
  ],
  ['api/fixtures/home-feed-cases.json', 'src/platform/velvet/fixtures/home-feed-cases.json'],
  [
    'api/fixtures/clear-generation-cases.json',
    'src/platform/velvet/fixtures/clear-generation-cases.json',
  ],
  [
    'api/fixtures/problem-report-redaction-cases.json',
    'src/platform/velvet/fixtures/problem-report-redaction-cases.json',
  ],
  [
    'api/fixtures/problem-report-schema.json',
    'src/platform/velvet/fixtures/problem-report-schema.json',
  ],
];

// Web's server loads this copy with Node's type stripping, which needs its siblings' real
// extension; the SDK names them .js.
const NODE_LOADED = new Set(['src/platform/velvet/nameMatchKey.ts']);

const prettierConfig = await prettier.resolveConfig(resolve(webRoot, '.prettierrc.json'));
const generatedSource = resolve(sourceRoot, 'sdk/typescript/src/generated');
const generatedDestination = resolve(webRoot, 'src/platform/velvet/generated');
// Validate every canonical input before replacing any checked-in consumer output.
const inputs = [generatedSource, ...copies.map(([source]) => resolve(sourceRoot, source))];
const missing = [];
for (const input of inputs) {
  try {
    await access(input, constants.R_OK);
  } catch {
    missing.push(input);
  }
}
if (missing.length) {
  throw new Error(
    `SDK sync aborted before changing outputs. Missing canonical inputs:\n${missing.join('\n')}\nComplete or synchronize the canonical SDK sources before retrying.`
  );
}

await rm(generatedDestination, { recursive: true, force: true });
await cp(generatedSource, generatedDestination, { recursive: true });

for (const [source, destination] of copies) {
  const sourcePath = resolve(sourceRoot, source);
  const destinationPath = resolve(webRoot, destination);
  await mkdir(resolve(destinationPath, '..'), { recursive: true });
  await copyFile(sourcePath, destinationPath);
  const contents = await readFile(destinationPath, 'utf8');
  const text = NODE_LOADED.has(destination)
    ? contents.replaceAll(/(from '\.\/[\w-]+)\.js';/g, "$1.ts';")
    : contents;
  const formatted = await prettier.format(text, {
    ...prettierConfig,
    filepath: destinationPath,
  });
  await writeFile(destinationPath, formatted);
}
