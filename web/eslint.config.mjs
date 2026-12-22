// @ts-check

import eslint from '@eslint/js';
import globals from 'globals';
import { createRequire } from 'node:module';

// typescript@7 is the native compiler: it ships the tsc binary used by
// `yarn test:typecheck`, but no JavaScript compiler API. typescript-eslint
// and its parser still require that API and hard-fail on TS >= 7
// (typescript-eslint/typescript-eslint#10940). Following the side-by-side
// guidance in the TypeScript 7.0 announcement, TS 7 stays installed for
// type-checking while @typescript/typescript6 provides the API to tools
// that need it. ts-jest gets it via the `compiler` option in jest.config.js;
// this config loads before typescript-eslint, so serve the TS 6 API under
// the `typescript` specifier that typescript-eslint requires.
const require = createRequire(import.meta.url);
require('typescript'); // seed the loader cache with the typescript@7 stub
require.cache[require.resolve('typescript')].exports = require('@typescript/typescript6');

const { default: tseslint } = await import('typescript-eslint');

export default tseslint.config(
  eslint.configs.recommended,
  ...tseslint.configs.recommended,
  {
    files: ['**/*.js', '**/*.jsx'],
    ignores: ['**/*{.,-}min.js'],
    languageOptions: {
      globals: {
        ...globals.browser,
        ...globals.node,
        ...globals.jest,
        React: 'readonly',
      },
    },
  },
  {
    files: ['**/*.ts', '**/*.tsx'],
    rules: {
      '@typescript-eslint/ban-ts-comment': 'off', // TODO: remove this once all are fixed
    },
  },
);
