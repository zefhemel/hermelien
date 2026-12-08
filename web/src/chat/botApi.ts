// The bot settings API (internal/server/bots.go). Changes are written to the
// bot in Hermes itself, so they show in Hermes Desktop too.

import { apiFetch } from "../api";

export interface BotSettings {
  title: string;
  color: string;
  shape: string;
  description: string;
  /** The bot's persona (SOUL.md). */
  soul: string;
  /** Whether the bot has an uploaded picture. */
  picture: boolean;
}

export type BotUpdate = Partial<Pick<BotSettings, "title" | "color" | "shape" | "description" | "soul">>;

const base = (agentId: string) => `/api/agents/${encodeURIComponent(agentId)}`;

const failed = "Couldn't save";

export function getBotSettings(agentId: string): Promise<BotSettings> {
  return apiFetch<BotSettings>(`${base(agentId)}/settings`, { headers: { Accept: "application/json" }, fallback: failed });
}

export function updateBotSettings(agentId: string, u: BotUpdate): Promise<BotSettings> {
  return apiFetch<BotSettings>(`${base(agentId)}/settings`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json", Accept: "application/json" },
    body: JSON.stringify(u),
    fallback: failed,
  });
}

/** Uploads a picture, or removes it (null). */
export async function setBotPicture(agentId: string, picture: Blob | null): Promise<void> {
  await apiFetch<unknown>(`${base(agentId)}/picture`, {
    method: picture ? "PUT" : "DELETE",
    headers: picture ? { "Content-Type": picture.type } : undefined,
    body: picture ?? undefined,
    fallback: failed,
  });
}

/** Edge of the square a chosen photo is cropped and scaled to. */
export const PICTURE_PX = 512;

/** Crops a chosen photo to a centered square and scales it to PICTURE_PX (JPEG). */
export async function preparePicture(file: Blob): Promise<Blob> {
  const img = await createImageBitmap(file);
  const side = Math.min(img.width, img.height);
  const out = Math.min(PICTURE_PX, side);
  const canvas = document.createElement("canvas");
  canvas.width = canvas.height = out;
  const ctx = canvas.getContext("2d")!;
  ctx.imageSmoothingQuality = "high";
  ctx.drawImage(img, (img.width - side) / 2, (img.height - side) / 2, side, side, 0, 0, out, out);
  img.close();
  return new Promise((resolve, reject) =>
    canvas.toBlob((b) => (b ? resolve(b) : reject(new Error("Couldn't read that picture."))), "image/jpeg", 0.9),
  );
}
