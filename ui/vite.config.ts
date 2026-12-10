// The live view is built into the Go package that embeds it, so `go install` builds a gateway
// with its page from source alone: no Node is needed to install quartermaster, only to change the
// page (D-023). The built files are committed, and the gate checks they match this source.
import { defineConfig } from 'vitest/config';

export default defineConfig({
  build: {
    outDir: '../internal/webui/dist',
    emptyOutDir: true,
    // The page's policy allows no inline script, so nothing is put inline: no preload polyfill,
    // and every asset is a file of its own.
    modulePreload: { polyfill: false },
    assetsInlineLimit: 0,
    reportCompressedSize: false,
  },
  test: {
    environment: 'node',
    include: ['src/**/*.test.ts'],
  },
});
