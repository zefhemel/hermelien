// The bot settings API (internal/server/bots.go). Changes are written to the
// bot in Hermes itself, so they show in Hermes Desktop too.

import { noteUnauthorized } from "../server";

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

async function failure(res: Response): Promise<Error> {
  if (res.status === 401) noteUnauthorized();
  try {
    const body = (await res.json()) as { error?: string };
    if (body.error) return new Error(body.error);
  } catch {
    // not JSON
  }
  return new Error(`Couldn't save (HTTP ${res.status}).`);
}

export async function getBotSettings(agentId: string): Promise<BotSettings> {
  const res = await fetch(`${base(agentId)}/settings`, { headers: { Accept: "application/json" } });
  if (!res.ok) throw await failure(res);
  return (await res.json()) as BotSettings;
}

export async function updateBotSettings(agentId: string, u: BotUpdate): Promise<BotSettings> {
  const res = await fetch(`${base(agentId)}/settings`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json", Accept: "application/json" },
    body: JSON.stringify(u),
  });
  if (!res.ok) throw await failure(res);
  return (await res.json()) as BotSettings;
}

/** Uploads a picture, or removes it (null). */
export async function setBotPicture(agentId: string, picture: Blob | null): Promise<void> {
  const res = await fetch(`${base(agentId)}/picture`, {
    method: picture ? "PUT" : "DELETE",
    headers: picture ? { "Content-Type": picture.type } : undefined,
    body: picture ?? undefined,
  });
  if (!res.ok) throw await failure(res);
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
