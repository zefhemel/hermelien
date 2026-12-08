/// <reference types="vite/client" />

/** Build ID injected by vite.config.ts (git short SHA + timestamp, or VITE_BUILD_ID). */
declare const __BUILD_ID__: string;

interface Window {
  __hermelien?: { build: string };
  /** QA builds only (src/qa/metrics.ts): label scenario phases, flush samples. */
  __qa?: { setScenario(name: string): void; scenario(): string; flush(): Promise<void> };
}

interface ImportMetaEnv {
  /** "1" builds a QA build: it includes src/qa/metrics.ts, which runs when opened with ?qa=1. Other builds leave it out. */
  readonly VITE_QA?: string;
}
