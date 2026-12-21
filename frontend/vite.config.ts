import { fileURLToPath } from "node:url";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

const backend = process.env.RELAY_LEAF_DEV_BACKEND ?? "http://127.0.0.1:8080";
const backendOrigin = new URL(backend).origin;

export default defineConfig({
  base: "/admin/",
  plugins: [react(), tailwindcss()],
  server: {
    host: "127.0.0.1",
    fs: {
      allow: [
        fileURLToPath(new URL(".", import.meta.url)),
        fileURLToPath(new URL("../docs/public", import.meta.url)),
      ],
    },
    proxy: {
      "/api/admin/v1": {
        target: backend,
        changeOrigin: true,
        configure(proxy) {
          proxy.on("proxyReq", (proxyReq, req) => {
            if (req.headers.origin) {
              proxyReq.setHeader("origin", backendOrigin);
            }
          });
        },
      },
    },
  },
});
