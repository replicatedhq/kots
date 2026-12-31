'use strict';

// Jest loads this transformer through a real Node require, in the same module
// cache ts-jest uses for its own hard-coded require('typescript') calls (its
// `compiler` option only covers ConfigSet, not the transpiler helpers).
// typescript@7 is the native compiler port: it ships the tsc binary used by
// `yarn test:typecheck`, but exposes no JavaScript compiler API. Following the
// side-by-side guidance in the TypeScript 7.0 announcement, seed the loader
// cache with the typescript@7 stub and serve the @typescript/typescript6 API
// under the 'typescript' specifier instead, then load ts-jest so every module
// in it (Importer, ts-compiler, transpile-module) sees the TS 6 API. Jest 30
// accepts a transformer factory (an object with createTransformer); re-export
// ts-jest's own default factory so the transform options in jest.config.js
// reach TsJestTransformer unchanged.
const ts6 = require('@typescript/typescript6');
const stubPath = require.resolve('typescript');
if (!require.cache[stubPath]) {
  require('typescript');
}
require.cache[stubPath].exports = ts6;

module.exports = require('ts-jest').default;
