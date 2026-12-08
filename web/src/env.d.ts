/// <reference types="vite/client" />

/** Build ID injected by vite.config.ts (git short SHA + timestamp, or VITE_BUILD_ID). */
declare const __BUILD_ID__: string;

interface Window {
  __hermelien?: {
    build: string;
    /** Loads and starts the QA instrumentation (src/qa/metrics.ts) on demand. */
    startQA?: () => Promise<void>;
  };
  /** QA builds only (src/qa/metrics.ts): label scenario phases, flush samples. */
  __qa?: { setScenario(name: string): void; scenario(): string; flush(): Promise<void> };
}

interface ImportMetaEnv {
  /** "1" builds a QA build: src/qa/metrics.ts runs without ?qa=1. */
  readonly VITE_QA?: string;
}
