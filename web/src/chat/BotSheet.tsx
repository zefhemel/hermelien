// The bot's settings, in a sheet that slides up when you tap its face or name:
// name, look (shape, color or a photo) and personality (a short description
// and its persona, SOUL.md). Saving writes them to the bot in Hermes.

import { useEffect, useId, useMemo, useRef, useState } from "preact/hooks";
import { BotFace, SHAPES } from "./Header";
import {
  getBotSettings,
  preparePicture,
  setBotPicture,
  updateBotSettings,
  type BotSettings,
  type BotUpdate,
} from "./botApi";
import type { Look } from "./look";

export const COLORS = [
  "hsl(270 68% 58%)",
  "hsl(214 84% 56%)",
  "hsl(180 62% 38%)",
  "hsl(146 52% 42%)",
  "hsl(38 92% 50%)",
  "hsl(10 78% 58%)",
  "hsl(330 72% 58%)",
  "hsl(220 9% 38%)",
];

/** Picture edits: keep, a new photo, or remove the current one. */
type PictureEdit = { kind: "keep" } | { kind: "set"; blob: Blob; url: string } | { kind: "remove" };

export interface BotSheetProps {
  agentId: string;
  look: Look;
  online: boolean;
  onClose: () => void;
  /** Logs out of Hermelien; the button only shows when set (the server has a login). */
  onLogout?: () => void;
  /** For tests. */
  api?: {
    get: typeof getBotSettings;
    update: typeof updateBotSettings;
    setPicture: typeof setBotPicture;
    prepare: typeof preparePicture;
  };
}

const DEFAULT_API = {
  get: getBotSettings,
  update: updateBotSettings,
  setPicture: setBotPicture,
  prepare: preparePicture,
};

/** The fields of `draft` that differ from `saved`. */
export function changes(saved: BotSettings, draft: BotSettings): BotUpdate {
  const u: BotUpdate = {};
  for (const k of ["title", "color", "shape", "description", "soul"] as const) {
    if (draft[k] !== saved[k]) u[k] = draft[k];
  }
  return u;
}

export function BotSheet({ agentId, look, online, onClose, onLogout, api = DEFAULT_API }: BotSheetProps) {
  const ids = useId();
  // Until the full settings load, start from what the header already knows.
  const initial: BotSettings = {
    title: look.title,
    color: look.color,
    shape: look.shape,
    description: "",
    soul: "",
    picture: look.avatar !== "",
  };
  const [saved, setSaved] = useState<BotSettings | null>(null);
  const [draft, setDraft] = useState<BotSettings>(initial);
  const [picture, setPicture] = useState<PictureEdit>({ kind: "keep" });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [closing, setClosing] = useState(false);
  const sheet = useRef<HTMLDivElement>(null);
  const file = useRef<HTMLInputElement>(null);

  useEffect(() => {
    let live = true;
    api.get(agentId).then(
      (st) => {
        if (!live) return;
        setSaved(st);
        setDraft(st);
      },
      (err: Error) => live && setError(err.message || "Couldn't load the settings."),
    );
    sheet.current?.focus();
    return () => {
      live = false;
    };
  }, [agentId]);

  useEffect(() => () => (picture.kind === "set" ? URL.revokeObjectURL(picture.url) : undefined), [picture]);

  const close = () => {
    if (closing) return;
    setClosing(true);
    setTimeout(onClose, 180);
  };

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && close();
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });

  const diff = useMemo(() => (saved ? changes(saved, draft) : {}), [saved, draft]);
  const dirty = Object.keys(diff).length > 0 || picture.kind !== "keep";
  const titleOk = draft.title.trim() !== "";
  const canSave = online && !!saved && dirty && titleOk && !busy;

  const set = <K extends keyof BotSettings>(k: K, v: BotSettings[K]) => setDraft((d) => ({ ...d, [k]: v }));

  const choosePhoto = async (e: Event) => {
    const f = (e.currentTarget as HTMLInputElement).files?.[0];
    (e.currentTarget as HTMLInputElement).value = "";
    if (!f) return;
    try {
      const blob = await api.prepare(f);
      setPicture({ kind: "set", blob, url: URL.createObjectURL(blob) });
      setError("");
    } catch {
      setError("Couldn't read that picture. Try a PNG or JPEG.");
    }
  };

  const save = async () => {
    if (!canSave) return;
    setBusy(true);
    setError("");
    try {
      if (Object.keys(diff).length > 0) setSaved(await api.update(agentId, diff));
      if (picture.kind === "set") await api.setPicture(agentId, picture.blob);
      if (picture.kind === "remove") await api.setPicture(agentId, null);
      close();
    } catch (err) {
      setError((err as Error).message || "Couldn't save.");
      setBusy(false);
    }
  };

  const showPhoto = picture.kind === "set" ? picture.url : picture.kind === "remove" ? "" : look.avatar;
  const hasPhoto = showPhoto !== "";

  return (
    <div class={`sheet-backdrop${closing ? " is-closing" : ""}`} onClick={(e) => e.target === e.currentTarget && close()}>
      <div
        class="sheet"
        role="dialog"
        aria-modal="true"
        aria-labelledby={`${ids}-h`}
        tabIndex={-1}
        ref={sheet}
      >
        <div class="sheet-head">
          <button type="button" class="sheet-btn" onClick={close}>
            Cancel
          </button>
          <h2 id={`${ids}-h`}>Edit {look.title}</h2>
          <button type="button" class="sheet-btn is-primary" disabled={!canSave} onClick={save}>
            {busy ? "Saving…" : "Save"}
          </button>
        </div>

        <div class="sheet-body">
          <div class="sheet-preview" style={draft.color ? { "--face-color": draft.color } : undefined}>
            <BotFace mood="idle" picture={showPhoto} shape={draft.shape} color={draft.color || undefined} />
          </div>

          <label class="field">
            <span class="field-label">Name</span>
            <input
              type="text"
              value={draft.title}
              maxLength={60}
              autocomplete="off"
              onInput={(e) => set("title", e.currentTarget.value)}
            />
          </label>

          <div class="field">
            <span class="field-label">Look</span>
            <div class="shape-row" role="radiogroup" aria-label="Face shape">
              {SHAPES.map((s) => (
                <button
                  key={s}
                  type="button"
                  role="radio"
                  aria-checked={!hasPhoto && (draft.shape || "squircle") === s}
                  aria-label={s}
                  class="shape-pick"
                  style={draft.color ? { "--face-color": draft.color } : undefined}
                  onClick={() => {
                    set("shape", s);
                    if (hasPhoto) setPicture(look.avatar ? { kind: "remove" } : { kind: "keep" });
                  }}
                >
                  <BotFace mood="idle" picture="" shape={s} color={draft.color || undefined} />
                </button>
              ))}
            </div>
            <div class="color-row" role="radiogroup" aria-label="Color">
              {COLORS.map((c) => (
                <button
                  key={c}
                  type="button"
                  role="radio"
                  aria-checked={draft.color === c}
                  aria-label={c}
                  class="color-pick"
                  style={{ background: c }}
                  onClick={() => set("color", c)}
                />
              ))}
              <label class="color-pick color-custom" aria-label="Other color">
                <input
                  type="color"
                  value={/^#[0-9a-f]{6}$/i.test(draft.color) ? draft.color : "#8b5cf6"}
                  onInput={(e) => set("color", e.currentTarget.value)}
                />
              </label>
            </div>
            <div class="photo-row">
              <button type="button" class="sheet-btn is-quiet" onClick={() => file.current?.click()}>
                {hasPhoto ? "Change photo…" : "Use a photo…"}
              </button>
              {hasPhoto && (
                <button
                  type="button"
                  class="sheet-btn is-quiet"
                  onClick={() => setPicture(look.avatar ? { kind: "remove" } : { kind: "keep" })}
                >
                  Remove photo
                </button>
              )}
              <input ref={file} type="file" accept="image/png,image/jpeg,image/webp" hidden onChange={choosePhoto} />
            </div>
          </div>

          <label class="field">
            <span class="field-label">About</span>
            <textarea
              rows={2}
              maxLength={500}
              placeholder="A short line about what this bot is for."
              value={draft.description}
              disabled={!saved}
              onInput={(e) => set("description", e.currentTarget.value)}
            />
          </label>

          <label class="field">
            <span class="field-label">Personality</span>
            <textarea
              class="soul"
              rows={8}
              placeholder="How it thinks, talks and behaves."
              value={draft.soul}
              disabled={!saved}
              onInput={(e) => set("soul", e.currentTarget.value)}
            />
            <span class="field-hint">Used from the next message on. Saved to the bot's SOUL.md in Hermes.</span>
          </label>

          {!online && <p class="sheet-note">You're offline. Changes can be saved once you're back.</p>}
          {error && (
            <p class="sheet-error" role="alert">
              {error}
            </p>
          )}

          {onLogout && (
            <div class="sheet-foot">
              <button type="button" class="sheet-btn is-quiet is-danger" onClick={onLogout}>
                Log out
              </button>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
