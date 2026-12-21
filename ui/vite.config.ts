import { defineConfig } from "vite";

export default defineConfig({
  base: "./",
  build: {
    outDir: "../cmd/koifind/dist",
    emptyOutDir: true,
    assetsDir: "assets",
    sourcemap: false
  }
});
