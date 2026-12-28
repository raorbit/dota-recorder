// Flat-config ESLint 9 for the renderer (React + TypeScript) and its Vite/vitest configs.
//
// Deliberately NOT recommendedTypeChecked: type-aware rules would flag every narrowing `as` cast
// in src/api/client.ts (hand-kept wire types). We run the syntactic recommended set only; the full
// typecheck is `npm run typecheck`.
import js from 'typescript-eslint';
import reactHooks from 'eslint-plugin-react-hooks';
import reactRefresh from 'eslint-plugin-react-refresh';
import eslintConfigPrettier from 'eslint-config-prettier';
import globals from 'globals';

export default js.config(
  {
    // Build output, dependencies, declaration files and the Wails-generated bindings never lint.
    ignores: [
      'dist/**',
      'playwright-report/**',
      'test-results/**',
      'node_modules/**',
      'bindings/**',
      '**/*.d.ts',
    ],
  },
  // Base recommended set for every TS/TSX file. no-explicit-any stays a warning (the wire
  // types in client.ts narrow JSON with a few casts); unused args prefixed `_` are allowed.
  {
    files: ['**/*.{ts,tsx}'],
    extends: [js.configs.recommended],
    rules: {
      '@typescript-eslint/no-explicit-any': 'warn',
      '@typescript-eslint/no-unused-vars': ['error', { argsIgnorePattern: '^_' }],
    },
  },
  // Renderer: browser globals, React hooks + Fast Refresh rules. exhaustive-deps stays a
  // warning by design — the settings container and its extracted hooks (useScenePreview,
  // useStorageUsage) keep mount-only useEffect(..., []) one-shot loads, not stale-closure bugs.
  {
    files: ['src/**/*.{ts,tsx}'],
    languageOptions: {
      globals: globals.browser,
    },
    plugins: {
      'react-hooks': reactHooks,
      'react-refresh': reactRefresh,
    },
    rules: {
      ...reactHooks.configs['recommended-latest'].rules,
      ...reactRefresh.configs.vite.rules,
    },
  },
  // Node context: the vite/vitest configs.
  {
    files: ['*.config.ts', '*.config.mjs'],
    languageOptions: {
      globals: globals.node,
    },
  },
  // Test files reach into internals: non-null assertions and `any` are fine in a test.
  {
    files: ['**/*.test.{ts,tsx}'],
    rules: {
      '@typescript-eslint/no-non-null-assertion': 'off',
      '@typescript-eslint/no-explicit-any': 'off',
    },
  },
  // Browser tests: a box or row the test has just waited for is known to be there.
  {
    files: ['e2e/**/*.ts'],
    rules: {
      '@typescript-eslint/no-non-null-assertion': 'off',
      '@typescript-eslint/no-unused-vars': [
        'error',
        { argsIgnorePattern: '^_', varsIgnorePattern: '^_' },
      ],
    },
  },
  // Must be LAST: turns off every rule that would collide with Prettier's formatting.
  eslintConfigPrettier,
);
