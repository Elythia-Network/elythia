// SPDX-FileCopyrightText: Elythia-Network
// SPDX-License-Identifier: AGPL-3.0-only

import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, it } from "node:test";

import worker, { VERSION, type Env } from "../src/index.ts";

const env: Env = { RELAY_SECRET: "secret", RELAY_SECRET_PREVIOUS: "old" };

type Call = { url: string; init: RequestInit };

let calls: Call[] = [];
let reply: (call: Call) => Promise<Response> = async () => new Response("ok");
let logs: string[] = [];
const realFetch = globalThis.fetch;
const realLog = console.log;

beforeEach(() => {
  calls = [];
  logs = [];
  reply = async () => new Response("ok");
  globalThis.fetch = (async (url: string, init: RequestInit) => {
    const call = { url, init };
    calls.push(call);
    return reply(call);
  }) as typeof fetch;
  console.log = (line: string) => {
    logs.push(line);
  };
});

afterEach(() => {
  globalThis.fetch = realFetch;
  console.log = realLog;
});

function relayRequest(init: { method?: string; headers?: Record<string, string>; body?: string; path?: string } = {}): Request {
  const headers: Record<string, string> = {
    "x-elythia-relay-auth": "secret",
    "x-elythia-relay-url": "https://remote.example/inbox",
    ...init.headers,
  };
  if (init.body !== undefined && headers["content-length"] === undefined) {
    headers["content-length"] = String(new TextEncoder().encode(init.body).byteLength);
  }
  return new Request(`https://relay.example${init.path ?? "/relay"}`, {
    method: init.method ?? "POST",
    headers,
    body: init.body,
  });
}

async function errorKind(res: Response): Promise<string | null> {
  await res.body?.cancel();
  return res.headers.get("x-elythia-relay-error");
}

describe("authentication", () => {
  it("refuses a request without the secret or with a wrong one", async () => {
    for (const auth of [undefined, "wrong", "secretx", ""]) {
      const headers: Record<string, string> = { "x-elythia-relay-url": "https://remote.example/inbox" };
      if (auth !== undefined) {
        headers["x-elythia-relay-auth"] = auth;
      }
      const res = await worker.fetch(new Request("https://relay.example/relay", { headers }), env);
      assert.equal(res.status, 401);
      assert.equal(await errorKind(res), "auth");
    }
    assert.equal(calls.length, 0);
  });

  it("accepts the previous secret while it is replaced", async () => {
    const res = await worker.fetch(relayRequest({ method: "GET", headers: { "x-elythia-relay-auth": "old" } }), env);
    assert.equal(res.status, 200);
    assert.equal(calls.length, 1);
  });

  it("refuses everything when no secret is configured", async () => {
    const res = await worker.fetch(relayRequest({ method: "GET", headers: { "x-elythia-relay-auth": "" } }), {});
    assert.equal(await errorKind(res), "auth");
  });
});

describe("health", () => {
  it("returns the version", async () => {
    const res = await worker.fetch(relayRequest({ method: "GET", path: "/health" }), env);
    assert.equal(res.status, 200);
    assert.deepEqual(await res.json(), { version: VERSION });
    assert.equal(calls.length, 0);
  });
});

describe("input", () => {
  const cases: Array<[string, Parameters<typeof relayRequest>[0]]> = [
    ["no destination", { method: "GET", headers: { "x-elythia-relay-url": "" } }],
    ["bad destination", { method: "GET", headers: { "x-elythia-relay-url": "not a url" } }],
    ["http destination", { method: "GET", headers: { "x-elythia-relay-url": "http://remote.example/" } }],
    ["ipv4 destination", { method: "GET", headers: { "x-elythia-relay-url": "https://10.0.0.1/" } }],
    ["numeric destination", { method: "GET", headers: { "x-elythia-relay-url": "https://0x7f.1/" } }],
    ["ipv6 destination", { method: "GET", headers: { "x-elythia-relay-url": "https://[::1]/" } }],
    ["localhost", { method: "GET", headers: { "x-elythia-relay-url": "https://localhost/" } }],
    ["credentials", { method: "GET", headers: { "x-elythia-relay-url": "https://u:p@remote.example/" } }],
    ["too large a body", { body: "x".repeat(11) }],
    ["no content-length", { body: "x", headers: { "content-length": "unknown" } }],
  ];
  for (const [name, init] of cases) {
    it(`refuses: ${name}`, async () => {
      const res = await worker.fetch(relayRequest(init), { ...env, MAX_BODY_BYTES: "10" });
      assert.ok(res.status >= 400 && res.status < 500, String(res.status));
      assert.equal(await errorKind(res), "input");
      assert.equal(calls.length, 0, "宛先へ送らない");
    });
  }
});

describe("protocol", () => {
  const cases: Array<[string, Parameters<typeof relayRequest>[0]]> = [
    ["unknown path", { path: "/other", method: "GET" }],
    ["method", { method: "PUT", body: "x" }],
  ];
  for (const [name, init] of cases) {
    it(`refuses: ${name}`, async () => {
      const res = await worker.fetch(relayRequest(init), env);
      assert.ok(res.status >= 400 && res.status < 500, String(res.status));
      assert.equal(await errorKind(res), "protocol");
      assert.equal(calls.length, 0);
    });
  }
});

describe("relay", () => {
  it("sends the request with the allowed headers only", async () => {
    const res = await worker.fetch(
      relayRequest({
        body: '{"type":"Create"}',
        headers: {
          accept: "application/problem+json",
          "x-elythia-relay-accept": "application/activity+json",
          "content-type": "application/activity+json",
          date: "Mon, 30 Nov 2026 00:00:00 GMT",
          digest: "SHA-256=abc",
          signature: 'keyId="k",signature="s"',
          "user-agent": "Elythia/1",
          "cf-connecting-ip": "203.0.113.1",
          cookie: "a=b",
          authorization: "Bearer token",
        },
      }),
      env,
    );
    assert.equal(res.status, 200);
    assert.equal(await res.text(), "ok");

    assert.equal(calls.length, 1);
    const { url, init } = calls[0];
    assert.equal(url, "https://remote.example/inbox");
    assert.equal(init.method, "POST");
    assert.equal(init.redirect, "manual");
    assert.ok(init.signal instanceof AbortSignal);
    assert.equal(new TextDecoder().decode(init.body as ArrayBuffer), '{"type":"Create"}');
    const sent = Object.fromEntries(new Headers(init.headers).entries());
    assert.deepEqual(sent, {
      accept: "application/activity+json",
      "content-type": "application/activity+json",
      date: "Mon, 30 Nov 2026 00:00:00 GMT",
      digest: "SHA-256=abc",
      signature: 'keyId="k",signature="s"',
      "user-agent": "Elythia/1",
    });
  });

  it("sends a GET without a body and without an accept when none was given", async () => {
    await worker.fetch(relayRequest({ method: "GET" }), env);
    assert.equal(calls[0].init.method, "GET");
    assert.equal(calls[0].init.body, undefined);
    assert.equal(new Headers(calls[0].init.headers).has("accept"), false);
  });

  it("returns the destination's response as is, marked, without forged relay headers", async () => {
    reply = async () =>
      new Response("moved", {
        status: 302,
        headers: { location: "https://other.example/", "x-elythia-relay-error": "auth", "X-Elythia-Relay-Url": "x" },
      });
    const res = await worker.fetch(relayRequest({ method: "GET" }), env);
    assert.equal(res.status, 302);
    assert.equal(res.headers.get("location"), "https://other.example/");
    assert.equal(res.headers.get("x-elythia-relay"), "ok");
    assert.equal(res.headers.get("x-elythia-relay-error"), null);
    assert.equal(res.headers.get("x-elythia-relay-url"), null);
    assert.equal(await res.text(), "moved");
  });

  it("reports Cloudflare's failures to reach the destination as unreachable", async () => {
    for (const status of [521, 522, 523, 525, 526, 530]) {
      reply = async () => new Response("error", { status, headers: { "cf-error-type": String(status) } });
      const res = await worker.fetch(relayRequest({ method: "GET" }), env);
      assert.equal(res.status, 502);
      assert.equal(await errorKind(res), "unreachable");
    }
  });

  it("returns a 52x without cf-error-type as the destination's response", async () => {
    reply = async () => new Response("origin", { status: 522 });
    const res = await worker.fetch(relayRequest({ method: "GET" }), env);
    assert.equal(res.status, 522);
    assert.equal(res.headers.get("x-elythia-relay"), "ok");
    await res.body?.cancel();

    reply = async () => new Response("error", { status: 520, headers: { "cf-error-type": "520" } });
    const unknown = await worker.fetch(relayRequest({ method: "GET" }), env);
    assert.equal(unknown.headers.get("x-elythia-relay"), "ok", "520 は届いたか分からないので送り直させない");
    await unknown.body?.cancel();
  });

  it("reports a response it cannot rebuild as unknown, marked", async () => {
    // Node の Response は status 200-599 しか作れない。範囲外を返す相手の代わり。
    reply = async () => ({ status: 99, statusText: "", headers: new Headers(), body: null }) as unknown as Response;
    const res = await worker.fetch(relayRequest({ method: "GET" }), env);
    assert.equal(res.status, 502);
    assert.equal(await errorKind(res), "unknown");
  });

  it("reports an exception of fetch as unknown", async () => {
    reply = async () => {
      throw new Error("Network connection lost.");
    };
    const res = await worker.fetch(relayRequest({ method: "GET" }), env);
    assert.equal(res.status, 502);
    assert.equal(await errorKind(res), "unknown");
  });

  it("logs neither the body, the signature nor the secret", async () => {
    await worker.fetch(relayRequest({ body: "BODY-SECRET", headers: { signature: "SIG-SECRET" } }), env);
    reply = async () => {
      throw new Error("x");
    };
    await worker.fetch(relayRequest({ body: "BODY-SECRET", headers: { signature: "SIG-SECRET" } }), env);
    assert.equal(logs.length, 2);
    for (const line of logs) {
      assert.ok(!/BODY-SECRET|SIG-SECRET|secret/.test(line), line);
      assert.equal(JSON.parse(line).host, "remote.example");
    }
  });

  it("uses the timeout of the environment", async () => {
    let signal: AbortSignal | undefined;
    reply = async (call) => {
      signal = call.init.signal ?? undefined;
      await new Promise((r) => setTimeout(r, 30));
      return new Response("late");
    };
    await (await worker.fetch(relayRequest({ method: "GET" }), { ...env, TIMEOUT_MS: "5" })).body?.cancel();
    assert.equal(signal?.aborted, true);
  });
});
