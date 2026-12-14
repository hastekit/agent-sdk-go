import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [react()],
  // @hastekit/react is linked from this repository; it must use this React.
  resolve: { dedupe: ["react"] },
  server: {
    port: 5190,
    proxy: { "/api": process.env.HASTEKIT_URL ?? "http://127.0.0.1:8087" },
  },
});
