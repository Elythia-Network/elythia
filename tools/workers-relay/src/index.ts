// SPDX-FileCopyrightText: Elythia-Network
// SPDX-License-Identifier: AGPL-3.0-only

/**
 * The relay Worker of Elythia (#4304): it sends one outbound request of the
 * server to its destination, so that the server can deliver while its
 * forward proxies are down.
 *
 * The protocol is described in README.md and implemented on the server side
 * in internal/safehttp/workers_relay.go.
 */

export const VERSION = "1";

export interface Env {
  /** The shared secret. */
  RELAY_SECRET?: string;
  /** The previous secret, accepted while the secret is being replaced. */
  RELAY_SECRET_PREVIOUS?: string;
  /** The largest request body accepted, in bytes (default 4 MiB). */
  MAX_BODY_BYTES?: string;
  /** How long to wait for the destination, in milliseconds (default 15 s). */
  TIMEOUT_MS?: string;
}

const HEADER_PREFIX = "x-elythia-relay";
const HEADER_URL = "x-elythia-relay-url";
const HEADER_AUTH = "x-elythia-relay-auth";
const HEADER_ACCEPT = "x-elythia-relay-accept";
const HEADER_OK = "x-elythia-relay";
const HEADER_ERROR = "x-elythia-relay-error";

const DEFAULT_MAX_BODY_BYTES = 4 * 1024 * 1024;
const DEFAULT_TIMEOUT_MS = 15_000;

/**
 * The request headers sent to the destination. Everything else (the secret,
 * the destination URL, the headers Cloudflare adds) is dropped.
 *
 * 署名 (HTTP Signatures) に入れるヘッダー (date、digest、host) は書き換えない。
 * host は宛先の URL から決まる。
 */
const FORWARDED_HEADERS = [
  "accept-language",
  "content-type",
  "date",
  "digest",
  "if-modified-since",
  "if-none-match",
  "range",
  "signature",
  "user-agent",
];

/**
 * The statuses Cloudflare answers with, with a cf-error-type header, when it
 * could not reach the destination: DNS (530), connection (521, 522, 523) and
 * TLS (525, 526). The request did not reach the destination.
 *
 * cf-error-type が付かない 52x は、宛先の origin 自身が返したかもしれないので、
 * 宛先の応答としてそのまま返す (届いたものとして扱う)。
 */
const UNREACHABLE_STATUSES = new Set([521, 522, 523, 525, 526, 530]);

type ErrorKind = "auth" | "protocol" | "input" | "unreachable" | "unknown";

function relayError(kind: ErrorKind, status: number): Response {
  return new Response(null, { status, headers: { [HEADER_ERROR]: kind } });
}

function positiveInt(raw: string | undefined, fallback: number): number {
  const n = Number(raw);
  return Number.isInteger(n) && n > 0 ? n : fallback;
}

async function digest(s: string): Promise<Uint8Array> {
  return new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(s)));
}

/**
 * Compares a and b in time that does not depend on where they differ.
 *
 * 長さの違いも漏らさないよう、ハッシュどうしを比べる。
 */
async function sameSecret(a: string, b: string): Promise<boolean> {
  const [x, y] = await Promise.all([digest(a), digest(b)]);
  let diff = 0;
  for (let i = 0; i < x.length; i++) {
    diff |= x[i] ^ y[i];
  }
  return diff === 0;
}

async function authorized(request: Request, env: Env): Promise<boolean> {
  const given = request.headers.get(HEADER_AUTH);
  if (!given) {
    return false;
  }
  let ok = false;
  for (const secret of [env.RELAY_SECRET, env.RELAY_SECRET_PREVIOUS]) {
    if (secret && (await sameSecret(given, secret))) {
      ok = true;
    }
  }
  return ok;
}

/** Parses the destination URL, or returns null when it is not relayed. */
function destination(raw: string | null): URL | null {
  if (!raw) {
    return null;
  }
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return null;
  }
  if (u.protocol !== "https:" || u.username !== "" || u.password !== "") {
    return null;
  }
  // Workers は IP アドレスの宛先へつながない。名前で書かれたものだけを受ける。
  const host = u.hostname;
  if (host.startsWith("[") || /^[0-9.]+$/.test(host) || host === "localhost" || host.endsWith(".localhost")) {
    return null;
  }
  return u;
}

function log(fields: Record<string, string | number>): void {
  // 出すのは宛先のホスト、ステータス、所要時間、失敗の種類だけ。body、署名、
  // シークレットは出さない。
  console.log(JSON.stringify(fields));
}

async function relay(request: Request, env: Env): Promise<Response> {
  const dest = destination(request.headers.get(HEADER_URL));
  if (!dest) {
    log({ kind: "input", reason: "destination" });
    return relayError("input", 400);
  }
  const maxBody = positiveInt(env.MAX_BODY_BYTES, DEFAULT_MAX_BODY_BYTES);
  let body: ArrayBuffer | undefined;
  if (request.method === "POST") {
    const length = Number(request.headers.get("content-length") ?? "NaN");
    if (!Number.isInteger(length) || length > maxBody) {
      log({ host: dest.host, kind: "input", reason: "body size" });
      return relayError("input", 413);
    }
    // 要求の body は読み切ってから送る。Content-Length の付いた要求として宛先へ
    // 届けるため (署名の Digest は body のバイト列に掛かる)。
    body = await request.arrayBuffer();
    if (body.byteLength > maxBody) {
      log({ host: dest.host, kind: "input", reason: "body size" });
      return relayError("input", 413);
    }
  }

  const headers = new Headers();
  for (const name of FORWARDED_HEADERS) {
    const v = request.headers.get(name);
    if (v !== null) {
      headers.set(name, v);
    }
  }
  const accept = request.headers.get(HEADER_ACCEPT);
  if (accept !== null) {
    headers.set("accept", accept);
  }

  const started = Date.now();
  let upstream: Response;
  try {
    upstream = await fetch(dest.toString(), {
      method: request.method,
      headers,
      body,
      redirect: "manual",
      signal: AbortSignal.timeout(positiveInt(env.TIMEOUT_MS, DEFAULT_TIMEOUT_MS)),
    });
  } catch (e) {
    // 例外 (接続が切れた、時間切れ、内部の失敗) は、宛先へ届いたか分からない。
    log({ host: dest.host, kind: "unknown", ms: Date.now() - started, error: e instanceof Error ? e.name : "error" });
    return relayError("unknown", 502);
  }
  const ms = Date.now() - started;

  if (upstream.headers.has("cf-error-type") && UNREACHABLE_STATUSES.has(upstream.status)) {
    await upstream.body?.cancel();
    log({ host: dest.host, kind: "unreachable", status: upstream.status, ms });
    return relayError("unreachable", 502);
  }

  const out = new Headers(upstream.headers);
  // 宛先が目印を偽れないよう、宛先の付けたものは消す。
  for (const name of [...out.keys()]) {
    if (name.toLowerCase().startsWith(HEADER_PREFIX)) {
      out.delete(name);
    }
  }
  out.set(HEADER_OK, "ok");
  // body は読まずにそのまま渡す (ストリームのまま。CPU の時間を使わない)。
  // 宛先の応答で組み立てに失敗したら (範囲外の status など)、Worker の例外
  // (目印の無い 1101) にせず、届いたか分からない失敗として返す。目印の無い
  // 応答では Elythia が中継を止めるので、宛先に止めさせない。
  let res: Response;
  try {
    res = new Response(upstream.body, { status: upstream.status, statusText: upstream.statusText, headers: out });
  } catch (e) {
    await upstream.body?.cancel();
    log({ host: dest.host, kind: "unknown", status: upstream.status, ms, error: e instanceof Error ? e.name : "error" });
    return relayError("unknown", 502);
  }
  log({ host: dest.host, status: upstream.status, ms });
  return res;
}

export default {
  async fetch(request: Request, env: Env): Promise<Response> {
    if (!(await authorized(request, env))) {
      return relayError("auth", 401);
    }
    const path = new URL(request.url).pathname;
    if (path === "/health" && request.method === "GET") {
      return Response.json({ version: VERSION });
    }
    // パスとメソッドの不一致は、endpoint か Worker の版の誤り (protocol)。
    // Elythia は中継を止めて知らせる。要求ごとの拒否 (input) と分ける。
    if (path !== "/relay") {
      return relayError("protocol", 404);
    }
    if (request.method !== "GET" && request.method !== "POST") {
      return relayError("protocol", 405);
    }
    return relay(request, env);
  },
};
