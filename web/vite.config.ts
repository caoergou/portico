import { writeFileSync } from "node:fs"
import { resolve } from "node:path"
import tailwindcss from "@tailwindcss/vite"
import react from "@vitejs/plugin-react"
import type { Plugin } from "vite"
import { defineConfig } from "vitest/config"

const outDir = resolve(import.meta.dirname, "../internal/gateway/webui/dist")

// emptyOutDir removes the committed .gitkeep that lets Go embed the directory.
const keepEmbedDir: Plugin = {
  name: "tollarch-keep-embed-dir",
  closeBundle() {
    writeFileSync(resolve(outDir, ".gitkeep"), "")
  },
}

export default defineConfig({
  base: "/",
  plugins: [react(), tailwindcss(), keepEmbedDir],
  resolve: {
    alias: {
      "@": resolve(import.meta.dirname, "./src"),
    },
  },
  build: {
    outDir,
    emptyOutDir: true,
    assetsDir: "assets",
  },
  server: {
    proxy: Object.fromEntries(
      ["/portal/api", "/admin/api", "/auth", "/v1", "/v1beta"].map((p) => [p, "http://127.0.0.1:8080"]),
    ),
  },
  test: {
    environment: "node",
    include: ["src/**/*.test.{ts,tsx}"],
    setupFiles: ["src/test/setup.ts"],
  },
})
