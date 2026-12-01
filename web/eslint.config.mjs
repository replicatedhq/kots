// @ts-check

import eslint from '@eslint/js';
import globals from 'globals';
import Module from 'node:module';

// typescript-eslint requires the TS6 compiler API; the hoisted `typescript` is
// the TS7 native checker, which does not expose it (typescript-eslint#10940).
// Redirect bare `typescript` resolution to the side-by-side TS6 build before
// importing typescript-eslint. Dynamic import: static imports would hoist first.
const resolveFilename = Module._resolveFilename;
Module._resolveFilename = function (request, ...rest) {
  return resolveFilename.call(this, request === 'typescript' ? '@typescript/typescript6' : request, ...rest);
};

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
