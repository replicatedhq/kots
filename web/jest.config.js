module.exports = {
  // Use jsdom environment for DOM testing
  testEnvironment: 'jsdom',

  // Setup files to run before tests
  setupFilesAfterEnv: ['<rootDir>/src/jest-setup.ts'],

  // Transform files with babel and ts-jest
  // The ts wrapper (jest-ts6-transformer.cjs) serves the TypeScript 6 compiler
  // API to ts-jest's hard-coded require('typescript'); typescript@7 is the
  // native port used only for `yarn test:typecheck`.
  transform: {
    '^.+\\.(js|jsx|mjs)$': 'babel-jest',
    '^.+\\.(ts|tsx)$': ['./jest-ts6-transformer.cjs', {
      useESM: true,
      compiler: '@typescript/typescript6'
    }],
  },

  // Handle ES modules
  extensionsToTreatAsEsm: ['.ts', '.tsx'],

  // Transform ignore patterns for ES modules
  transformIgnorePatterns: [
    'node_modules/(?!(query-string|intersection-observer|@tanstack|msw|@mswjs|@open-draft|decode-uri-component|filter-obj|split-on-first|until-async|rettime|outvariant|strict-event-emitter|headers-polyfill|is-node-process)/)'
  ],

  // Module name mapping for imports
  moduleNameMapper: {
    '\\.(jpg|jpeg|png|gif|eot|otf|webp|svg|ttf|woff|woff2|mp4|webm|wav|mp3|m4a|aac|oga)$': '<rootDir>/__mocks__/fileMock.js',
    '\\.(scss|css|less)$': '<rootDir>/__mocks__/styleMock.js',
    '@components/(.*)$': '<rootDir>/src/components/$1',
    '@features/(.*)$': '<rootDir>/src/features/$1',
    '@stores/(.*)$': '<rootDir>/src/stores/$1',
    '@types': '<rootDir>/src/types/index',
    '@utils': '<rootDir>/src/utilities/index',
    'handlebars': '<rootDir>/handlebars/dist/handlebars.js',
    '@src/(.*)$': '<rootDir>/src/$1'
  },

  // Test environment options
  testEnvironmentOptions: {
    customExportConditions: [''],
  },

  // Jest worker configuration to prevent process exceptions
  maxWorkers: 1,
  workerIdleMemoryLimit: '512MB',

  // Timeout configuration
  testTimeout: 10000,

  // Coverage configuration
  collectCoverageFrom: [
    'src/**/*.{js,jsx,ts,tsx}',
    '!src/**/*.d.ts',
    '!src/**/*.stories.{js,jsx,ts,tsx}',
    '!src/**/*.test.{js,jsx,ts,tsx}',
    '!src/**/index.{js,jsx,ts,tsx}',
  ],

  // Test file patterns
  testMatch: [
    '<rootDir>/src/**/__tests__/**/*.{js,jsx,ts,tsx}',
    '<rootDir>/src/**/*.{test,spec}.{js,jsx,ts,tsx}',
  ],

  // Module file extensions
  moduleFileExtensions: ['js', 'jsx', 'ts', 'tsx', 'json'],

  // Clear mocks between tests
  clearMocks: true,

  // Restore mocks between tests
  restoreMocks: true,

  // Reset modules between tests
  resetModules: true,

  // Collect coverage
  collectCoverage: false,

  // Coverage directory
  coverageDirectory: 'coverage',

  // Coverage reporters
  coverageReporters: ['text', 'lcov', 'html'],

  // Coverage thresholds
  coverageThreshold: {
    global: {
      branches: 80,
      functions: 80,
      lines: 80,
      statements: 80,
    },
  },

  // Verbose output
  verbose: true,

  // Force exit after tests
  forceExit: true,

  // Detect open handles
  detectOpenHandles: true,
};
