import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';
import tailwindcss from '@tailwindcss/vite';
import { resolve } from 'node:path';

export default defineConfig({
  plugins: [tailwindcss(), svelte()],
  resolve: {
    alias: {
      $lib: resolve(import.meta.dirname, 'src/lib'),
    },
  },
  build: {
    outDir: resolve(import.meta.dirname, '../internal/webassets/dist'),
    emptyOutDir: true,
    target: 'es2022',
    minify: true,
    cssMinify: true,
    rollupOptions: {
      input: {
        index: resolve(import.meta.dirname, 'index.html'),
        p: resolve(import.meta.dirname, 'p.html'),
      },
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': 'http://127.0.0.1:8080',
      '/dav': 'http://127.0.0.1:8080',
      '/mcp': 'http://127.0.0.1:8080',
    },
  },
});
