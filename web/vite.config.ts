import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// In development, stand in for the web proxy: forward /api to the API server
// and add the token, so the browser never sees it.
const target = process.env.AUDIO2NOTE_API_URL ?? "http://127.0.0.1:8484";

export default defineConfig({
  plugins: [react()],
  // Keep small fonts as files: the content security policy blocks data: fonts.
  build: { assetsInlineLimit: 0 },
  server: {
    proxy: {
      "/api": {
        target,
        rewrite: (path) => path.replace(/^\/api/, ""),
        headers: { Authorization: `Bearer ${process.env.AUDIO2NOTE_API_TOKEN ?? ""}` },
      },
    },
  },
});
