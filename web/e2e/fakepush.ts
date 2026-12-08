// A fake push service for the push e2e tests: it holds one subscription's
// user-agent keys (a P-256 key pair and a 16-byte auth secret), accepts the
// server's POSTs on its endpoint, and decrypts each body (RFC 8291,
// aes128gcm, one record) so tests can read the payload. Throwaway keys,
// generated per service.

import { createDecipheriv, createECDH, hkdfSync, randomBytes } from "node:crypto";
import { createServer, type IncomingMessage } from "node:http";

export interface PushKeys {
  endpoint: string;
  keys: { p256dh: string; auth: string };
}

export interface ReceivedPush {
  /** Request headers, lower-cased names. */
  headers: Record<string, string>;
  /** The decrypted body, parsed as JSON. */
  payload: any;
}

export interface FakePush {
  /** The service's origin, e.g. http://127.0.0.1:1234 (for --push-allow-endpoint). */
  url: string;
  /** The subscription a browser would hand out, as PushSubscription.toJSON() does. */
  subscription(): PushKeys;
  /** Every push received so far, in order. */
  received(): ReceivedPush[];
  close(): Promise<void>;
}

const b64url = (b: Buffer) => b.toString("base64url");

function readBody(req: IncomingMessage): Promise<Buffer> {
  return new Promise((resolve, reject) => {
    const chunks: Buffer[] = [];
    req.on("data", (c: Buffer) => chunks.push(c));
    req.on("end", () => resolve(Buffer.concat(chunks)));
    req.on("error", reject);
  });
}

/** Decrypts an aes128gcm body (RFC 8188 header + RFC 8291 keys) to its plaintext. */
export function decrypt(body: Buffer, uaPrivate: ReturnType<typeof createECDH>, auth: Buffer): Buffer {
  const salt = body.subarray(0, 16);
  const idlen = body[20];
  const asPublic = body.subarray(21, 21 + idlen);
  const ciphertext = body.subarray(21 + idlen);
  const uaPublic = uaPrivate.getPublicKey();
  const secret = uaPrivate.computeSecret(asPublic);
  const keyInfo = Buffer.concat([Buffer.from("WebPush: info\0"), uaPublic, asPublic]);
  const ikm = Buffer.from(hkdfSync("sha256", secret, auth, keyInfo, 32));
  const cek = Buffer.from(hkdfSync("sha256", ikm, salt, Buffer.from("Content-Encoding: aes128gcm\0"), 16));
  const nonce = Buffer.from(hkdfSync("sha256", ikm, salt, Buffer.from("Content-Encoding: nonce\0"), 12));
  const d = createDecipheriv("aes-128-gcm", cek, nonce);
  d.setAuthTag(ciphertext.subarray(ciphertext.length - 16));
  const padded = Buffer.concat([d.update(ciphertext.subarray(0, ciphertext.length - 16)), d.final()]);
  // The last record ends with the delimiter 0x02, then zero padding.
  let end = padded.length - 1;
  while (end >= 0 && padded[end] === 0) end--;
  if (padded[end] !== 2) throw new Error("bad padding delimiter");
  return padded.subarray(0, end);
}

export async function startFakePush(): Promise<FakePush> {
  const ua = createECDH("prime256v1");
  ua.generateKeys();
  const auth = randomBytes(16);
  const path = `/sub/${b64url(randomBytes(12))}`;
  const got: ReceivedPush[] = [];

  const server = createServer((req, res) => {
    void (async () => {
      const body = await readBody(req);
      if (req.method !== "POST" || req.url !== path) {
        res.writeHead(404).end();
        return;
      }
      const headers: Record<string, string> = {};
      for (const [k, v] of Object.entries(req.headers)) if (typeof v === "string") headers[k] = v;
      let payload: unknown;
      try {
        payload = JSON.parse(decrypt(body, ua, auth).toString("utf8"));
      } catch (e) {
        payload = { error: String(e) };
      }
      got.push({ headers, payload });
      res.writeHead(201).end();
    })();
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  const a = server.address();
  const url = `http://127.0.0.1:${typeof a === "object" && a ? a.port : 0}`;

  return {
    url,
    subscription: () => ({
      endpoint: url + path,
      keys: { p256dh: b64url(ua.getPublicKey()), auth: b64url(auth) },
    }),
    received: () => [...got],
    close: () => new Promise<void>((r) => server.close(() => r())),
  };
}
