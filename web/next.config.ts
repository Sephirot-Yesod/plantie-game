import path from "node:path";
import type { NextConfig } from "next";

// Where the Go server listens. The simulator never calls it cross-origin: /api and /dev are
// proxied through this Next.js server (as plantie's plantiemoji app does in development),
// so the backend needs no CORS setup.
// (127.0.0.1 and not "localhost": the server listens on IPv4 loopback only.)
const backend = (process.env.BACKEND_URL ?? "http://127.0.0.1:8400").replace(/\/+$/, "");

// The bundled fallback texts are imported from ../server/seed/i18n (not copied), so the
// bundler has to be allowed to read from the repository root.
const repoRoot = path.join(__dirname, "..");

const config: NextConfig = {
  // The container image (infra/Dockerfile.web) is built as a self-contained server.
  output: process.env.NEXT_OUTPUT === "standalone" ? "standalone" : undefined,
  turbopack: { root: repoRoot },
  outputFileTracingRoot: repoRoot,
  devIndicators: false,
  async rewrites() {
    return [
      { source: "/api/:path*", destination: `${backend}/api/:path*` },
      { source: "/dev/:path*", destination: `${backend}/dev/:path*` },
    ];
  },
};

export default config;
