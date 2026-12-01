// Resolution bridge for the TypeScript 7 side-by-side setup.
//
// The hoisted `typescript` package is the TS7 native checker: it has no
// JavaScript compiler API. ts-jest (and any tool that require()s `typescript`
// inside the jest process tree) needs the TS6 API, which ships as
// @typescript/typescript6. jest loads its transformers with a native require,
// so jest moduleNameMapper cannot intercept these requires; inject this file
// through NODE_OPTIONS instead (see the test:unit script).
const Module = require('node:module');

const resolveFilename = Module._resolveFilename;
Module._resolveFilename = function (request, ...rest) {
  return resolveFilename.call(
    this,
    request === 'typescript' ? '@typescript/typescript6' : request,
    ...rest
  );
};
