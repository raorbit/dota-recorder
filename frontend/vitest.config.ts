import { defineConfig } from 'vitest/config';

// Unit tests run in Node (no jsdom, no vite-react pipeline): they cover the renderer's PURE,
// React-free logic modules (src/lib/, src/api, src/store, src/data). React components themselves
// are intentionally not covered here. localStorage is stubbed by the tests that need it.
export default defineConfig({
  test: {
    environment: 'node',
    include: ['src/**/*.test.ts'],
  },
});
