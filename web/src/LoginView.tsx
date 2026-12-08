// The login form, shown instead of the chat when the server has a login
// (HERMELIEN_USERNAME / HERMELIEN_PASSWORD) and this browser has no session.

import { useEffect, useId, useRef, useState } from "preact/hooks";
import { BotFace } from "./chat/Header";
import { readLook } from "./chat/look";
import { login } from "./server";
import "./login.css";

export interface LoginViewProps {
  /** After a successful login (the app reloads). */
  onLoggedIn: () => void;
  /** For tests. */
  api?: { login: typeof login };
}

export function LoginView({ onLoggedIn, api = { login } }: LoginViewProps) {
  const ids = useId();
  const look = readLook();
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const user = useRef<HTMLInputElement>(null);

  useEffect(() => user.current?.focus(), []);

  const submit = async (e: Event) => {
    e.preventDefault();
    if (busy || !username || !password) return;
    setBusy(true);
    setError("");
    try {
      await api.login(username, password);
      onLoggedIn();
    } catch (err) {
      setError((err as Error).message || "Couldn't log in.");
      setPassword("");
      setBusy(false);
    }
  };

  return (
    <main class="login" aria-labelledby={`${ids}-h`}>
      <form class="login-card" onSubmit={submit}>
        <div class="login-face" style={look?.color ? { "--face-color": look.color } : undefined}>
          <BotFace mood="idle" picture="" shape={look?.shape ?? ""} color={look?.color || undefined} />
        </div>
        <h1 id={`${ids}-h`} class="login-title">
          Hermelien
        </h1>
        <label class="field">
          <span class="field-label">Username</span>
          <input
            ref={user}
            type="text"
            name="username"
            autocomplete="username"
            autocapitalize="none"
            spellcheck={false}
            value={username}
            onInput={(e) => setUsername(e.currentTarget.value)}
          />
        </label>
        <label class="field">
          <span class="field-label">Password</span>
          <input
            type="password"
            name="password"
            autocomplete="current-password"
            value={password}
            onInput={(e) => setPassword(e.currentTarget.value)}
          />
        </label>
        {error && (
          <p class="sheet-error" role="alert">
            {error}
          </p>
        )}
        <button type="submit" class="sheet-btn is-primary login-btn" disabled={busy || !username || !password}>
          {busy ? "Logging in…" : "Log in"}
        </button>
      </form>
    </main>
  );
}
