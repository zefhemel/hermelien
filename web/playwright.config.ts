import { defineConfig, devices } from "@playwright/test";

// Every test starts its own Hermelien server (e2e/fixtures.ts), so there is
// no shared webServer: the fake gateway replays each recorded reply once per
// server, and tests must not see each other's journals.
export default defineConfig({
  testDir: "e2e",
  globalSetup: "./e2e/global-setup.ts",
  timeout: 60_000,
  expect: { timeout: 10_000 },
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  reporter: [["list"]],
  use: {
    trace: "retain-on-failure",
  },
  projects: [
    {
      name: "chromium",
      use: { ...devices["Desktop Chrome"] },
      testIgnore: /keyboard\.spec/,
    },
    {
      name: "webkit",
      use: { ...devices["Desktop Safari"] },
      testIgnore: /(keyboard|perf)\.spec/,
    },
    {
      name: "firefox",
      use: { ...devices["Desktop Firefox"] },
      testIgnore: /(keyboard|perf)\.spec/,
    },
    {
      name: "mobile-webkit",
      use: { ...devices["iPhone 15"] },
      testMatch: /(keyboard|queue|chats)\.spec/,
    },
  ],
});
