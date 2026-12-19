import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import path from "path";

export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "./src"),
    },
  },
  server: {
    port: 3000,
    proxy: {
      "/api": {
        target: "http://localhost:9440",
        changeOrigin: true,
      },
      "/healthz": {
        target: "http://localhost:9440",
        changeOrigin: true,
      },
      "/docs": {
        target: "http://localhost:9440",
        changeOrigin: true,
      },
      "/v1/traces": {
        target: "http://localhost:9440",
        changeOrigin: true,
      },
    },
  },
  build: {
    outDir: "../internal/ui/dist",
    emptyOutDir: false,
    rollupOptions: {
      output: {
        manualChunks: {
          "vendor-react": ["react", "react-dom", "react-router-dom", "@tanstack/react-query"],
          "vendor-d3": ["d3-force", "d3-selection", "d3-zoom"],
        },
      },
    },
  },
});
