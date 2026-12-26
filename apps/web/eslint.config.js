import js from '@eslint/js';
import globals from 'globals';
import reactHooks from 'eslint-plugin-react-hooks';
import reactRefresh from 'eslint-plugin-react-refresh';
import tseslint from 'typescript-eslint';
import { globalIgnores } from 'eslint/config';

export default tseslint.config([
  globalIgnores(['dist', '.worktrees/**', 'src/locales/**/*.js']),
  {
    files: ['**/*.{ts,tsx}'],
    extends: [js.configs.recommended, tseslint.configs.recommended, reactRefresh.configs.vite],
    // The classic Rules of Hooks. eslint-plugin-react-hooks 7's recommended set also adds the
    // React Compiler rules (refs, set-state-in-effect, purity, ...), which this code base does
    // not satisfy yet.
    plugins: { 'react-hooks': reactHooks },
    languageOptions: {
      ecmaVersion: 2020,
      globals: globals.browser,
    },
    rules: {
      '@typescript-eslint/no-explicit-any': 'off',
      '@typescript-eslint/no-unused-vars': 'warn',
      'react-hooks/rules-of-hooks': 'error',
      'react-hooks/exhaustive-deps': 'warn',
    },
  },
  {
    // Query keys come from platform/query/keys.ts so one piece of data has one cache entry
    // and invalidations can find it.
    files: ['src/**/*.{ts,tsx}'],
    ignores: ['src/platform/query/keys.ts', 'src/**/__tests__/**', 'src/**/*.test.{ts,tsx}'],
    rules: {
      'no-restricted-syntax': [
        'error',
        {
          selector:
            "Property[key.name='queryKey'] > ArrayExpression, Property[key.name='queryKey'] > TSAsExpression > ArrayExpression",
          message: 'Build query keys with a queryKeys factory from src/platform/query/keys.ts.',
        },
      ],
    },
  },
  {
    // Browsers offer these only over HTTPS or on the same machine; Web also runs over plain HTTP.
    files: ['src/**/*.{ts,tsx}'],
    ignores: [
      'src/utils/{copyText,crypto}.ts',
      'src/modules/user-data/accountBuckets.ts',
      // Has its own copy fallback.
      'src/modules/jellyfin/pages/JellyfinLogin.tsx',
      // SDK copy: signed offline grants stay off without crypto.subtle.
      'src/platform/velvet/offline/**',
      'src/test/**',
      'src/**/__tests__/**',
      'src/**/*.test.{ts,tsx}',
    ],
    rules: {
      'no-restricted-properties': [
        'error',
        { property: 'randomUUID', message: 'Use randomUUID from src/utils/randomUUID.ts.' },
        { property: 'subtle', message: 'Use sha256Hex from accountBuckets.ts.' },
        { property: 'writeText', message: 'Use copyText from src/utils/copyText.ts.' },
      ],
    },
  },
  {
    // Web's server loads these with Node's type stripping (the Hub's Home composes with homeFeed.ts),
    // which resolves no extensionless import: a runtime import names its .ts file. A later
    // 'no-restricted-syntax' replaces the block above, so the query-key selector repeats here.
    files: [
      'src/modules/homepage/homeFeed.ts',
      'src/modules/homepage/homeFeedCore.ts',
      'src/utils/browseFilters.ts',
      'src/modules/recommendations/feed.ts',
      'src/modules/recommendations/feedbackOrder.ts',
      'src/modules/recommendations/exposureWindow.ts',
      'src/modules/user-data/sessionMode.ts',
      'src/platform/discovery/personalization.ts',
      'src/platform/settings/entityExclusions.ts',
      'src/platform/velvet/generatedAssetContent.ts',
      'src/platform/velvet/generatedAssetUrl.ts',
      'src/platform/velvet/sceneCardMedia.ts',
      'src/platform/velvet/nameMatchKey.ts',
      'src/platform/velvet/nameMatchKeyFold.ts',
      'src/platform/velvet/nameMatchKeyUnicode.ts',
      'src/utils/contentCategory.ts',
      'src/utils/recommendationScoring.ts',
      'src/app/pages/homepageRail.ts',
    ],
    rules: {
      'no-restricted-syntax': [
        'error',
        {
          selector:
            "Property[key.name='queryKey'] > ArrayExpression, Property[key.name='queryKey'] > TSAsExpression > ArrayExpression",
          message: 'Build query keys with a queryKeys factory from src/platform/query/keys.ts.',
        },
        {
          selector:
            "ImportDeclaration[importKind!='type'][source.value=/^\\.\\.?\\/.*(?<!\\.ts)$/], ExportNamedDeclaration[exportKind!='type'][source.value=/^\\.\\.?\\/.*(?<!\\.ts)$/], ExportAllDeclaration[exportKind!='type'][source.value=/^\\.\\.?\\/.*(?<!\\.ts)$/]",
          message:
            "Web's server loads this module in plain Node: a runtime import names its .ts file.",
        },
      ],
    },
  },
  {
    // Node gateway, server-side protocol adapters, bundled plugins and build scripts.
    files: [
      'src/server/**/*.js',
      'src/modules/**/server/**/*.js',
      'src/plugins/**/*.js',
      'scripts/*.{js,mjs}',
    ],
    extends: [js.configs.recommended],
    languageOptions: {
      ecmaVersion: 2024,
      sourceType: 'module',
      globals: { ...globals.node, ...globals.es2024 },
    },
    rules: {
      // Bug-class rules stay errors; style-only findings are warnings.
      'no-undef': 'error',
      'no-unused-vars': [
        'warn',
        { argsIgnorePattern: '^_', varsIgnorePattern: '^_', caughtErrors: 'none' },
      ],
      'no-empty': ['error', { allowEmptyCatch: true }],
    },
  },
  {
    // Gateway tests run under Vitest with globals enabled.
    files: [
      'src/server/**/*.test.js',
      'src/modules/**/server/**/*.test.js',
      'scripts/*.test.{js,mjs}',
    ],
    languageOptions: {
      globals: { ...globals.node, ...globals.vitest },
    },
  },
]);
