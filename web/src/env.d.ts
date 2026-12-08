/// <reference types="vite/client" />

/** Build ID injected by vite.config.ts (git short SHA + timestamp, or VITE_BUILD_ID). */
declare const __BUILD_ID__: string;

interface Window {
  __hermelien?: { build: string };
}
