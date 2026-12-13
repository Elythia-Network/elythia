/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 管理画面の独自の API のうち、画面の spec で通っているが応答の型を見ていなかったもの
// (健康状態・連合・IP・サーバーの情報・バックアップの一覧) を叩き、応答を /api.json の
// 宣言で照合する (#4093)。

import { randomUUID } from 'node:crypto';
import { expect, test } from '@playwright/test';
import { callApi } from '../../../fixtures/api';
import { callChecked, expectApiResponse } from '../../../fixtures/api_schema';
import { rootFixture } from '../../../fixtures/admin_table';
import { randomUsername, signupUser } from '../../../fixtures/auth';
import { isTsBackend } from '../../../fixtures/backend';
import { resetRateLimit } from '../../../fixtures/rate_limit';
import { totpAdmin } from '../../../fixtures/reauth';

// 解決されない予約の名前 (RFC 6761)。ルールの対象にしても、ほかの spec の連合に効かない
const HOST = 'pw-read.invalid';

/**
 * Calls an endpoint whose rows come and go with the other specs, and checks
 * it against the declaration.
 */
async function callWithRows<T = unknown>(request: Parameters<typeof callApi>[0], endpoint: string, body: Record<string, unknown>): Promise<T> {
  const resp = await callApi(request, endpoint, body);
  return expectApiResponse<T>(request, endpoint, resp);
}

test.describe('admin: the Elythia endpoints that read answer as declared', () => {
  test.skip(isTsBackend, 'ここで叩く口は Elythia 独自');

  test.beforeAll(() => {
    resetRateLimit();
  });

  test('the health and the information of the server', async ({ request }) => {
    const { token } = rootFixture();
    await callChecked(request, 'admin/database-health', { i: token });
    await callChecked(request, 'admin/drive/usage', { i: token });
    await callChecked(request, 'admin/server-metrics', { i: token });
    await callChecked(request, 'admin/server-plugins', { i: token });
  });

  // 配送の記録や消えたサーバーの行は、ほかの spec の配送 (リレーの Follow など) で増え減りする。
  // このスタックでは空のことが多く、そのときは外側の型だけを照合している
  test('the health of the federation, and the gone instances', async ({ request }) => {
    const { token } = rootFixture();
    await callWithRows(request, 'admin/federation/delivery-health', { i: token });
    await callWithRows(request, 'admin/federation/delivery-activities', { i: token });
    await callWithRows(request, 'admin/federation/inbox-health', { i: token });
    await callWithRows(request, 'admin/federation/gone-instances', { i: token });
  });

  // アクセストークンの棚卸し (#3065)。管理者だけ。管理の権限を持つトークンを 1 つ発行して
  // から読み、一覧の要素の宣言も実際の値で照合する (発行したトークンは最後に失効させる)
  test('the inventory of access tokens', async ({ request }) => {
    const { token } = rootFixture();
    const name = `pw-admin-scoped-${randomUUID().slice(0, 8)}`;
    const gen = await callApi(request, 'miauth/gen-token', { i: token, session: randomUUID(), name, permission: ['read:account', 'write:admin:meta'] });
    expect(gen.status()).toBe(200);
    const issuedToken = ((await gen.json()) as { token: string }).token;
    try {
      const apps = await callWithRows<{ totalGroups: number; groups: { name: string | null; tokens: number }[] }>(request, 'admin/access-tokens/apps', { i: token });
      // 返すのは多い順に 200 まで。全部が入っているときだけ、名前のまとまりがあることを見る
      if (apps.totalGroups <= apps.groups.length) {
        expect(apps.groups.some((g) => g.name === name && g.tokens === 1), `totalGroups=${apps.totalGroups}`).toBe(true);
      }
      const scoped = await callWithRows<{ id: string; name: string | null; user: { id: string } | null; adminPermission: string[] }[]>(request, 'admin/access-tokens/admin-scoped', { i: token, limit: 100 });
      const issued = scoped.find((t) => t.name === name);
      expect(issued, '発行したトークンが一覧に無い').toBeDefined();
      expect(issued!.user).not.toBeNull();
      expect(issued!.adminPermission).toEqual(['write:admin:meta']);
      expect(JSON.stringify(scoped)).not.toContain(issuedToken);
      await callWithRows(request, 'admin/access-tokens/admin-scoped', { i: token, limit: 5, untilId: null });
    } finally {
      // 途中で落ちても失効させる (id でなく、発行で受け取った値で指す)
      const revoked = await callApi(request, 'i/revoke-token', { i: token, token: issuedToken });
      expect(revoked.status()).toBe(204);
    }
  });

  // 連合の配送元の IP (#4339)。署名を確かめた受信を処理するたびに記録されるので、ほかの spec の
  // 配送で増え減りする。host で引く形と ip で引く形の両方を、宣言で照合する
  test('the source IPs of the federation', async ({ request }) => {
    const { token } = rootFixture();
    await callWithRows(request, 'admin/federation/inbound-ips', { i: token, host: HOST });
    await callWithRows(request, 'admin/federation/inbound-ips', { i: token, ip: '192.0.2.1', limit: 5 });
    // host と ip の両方は、宣言は通すが専用のエラーで断る
    const both = await callApi(request, 'admin/federation/inbound-ips', { i: token, host: HOST, ip: '192.0.2.1' });
    expect(both.status()).toBe(400);
    expect(((await both.json()) as { error: { code: string } }).error.code).toBe('BOTH_HOST_AND_IP');
  });

  // 連合の失敗の記録 (#4419)。受信・送信の失敗が 1 分ごとにまとめて書かれるので、ほかの spec の
  // 配送で増え減りする。絞らない形と絞る形を、宣言で照合する
  test('the failures of the federation', async ({ request }) => {
    const { token } = rootFixture();
    await callWithRows(request, 'admin/federation/errors', { i: token });
    await callWithRows(request, 'admin/federation/errors', { i: token, host: HOST, direction: 'outbound', reason: 'server_error', limit: 5, untilId: null });
    // 知らない相手の @user@host は、空の一覧にせず専用のエラーで断る
    const unknown = await callApi(request, 'admin/federation/errors', { i: token, actor: `@nobody@${HOST}` });
    expect(unknown.status()).toBe(400);
    expect(((await unknown.json()) as { error: { code: string } }).error.code).toBe('NO_SUCH_ACTOR');
  });

  // 同じ絞り込みでの件数 (#4421)。ほかの spec の配送で増え減りするので、形を宣言で照合する
  test('the count of the failures of the federation', async ({ request }) => {
    const { token } = rootFixture();
    await callWithRows(request, 'admin/federation/errors/summary', { i: token });
    await callWithRows(request, 'admin/federation/errors/summary', { i: token, host: HOST, direction: 'outbound', reason: 'server_error' });
    const unknown = await callApi(request, 'admin/federation/errors/summary', { i: token, actor: `@nobody@${HOST}` });
    expect(unknown.status()).toBe(400);
    expect(((await unknown.json()) as { error: { code: string } }).error.code).toBe('NO_SUCH_ACTOR');
  });

  // 定期処理の一覧と最後の実行 (#3050)。このスタックは spec の準備で Redis を FLUSHDB するので、
  // cron の一覧 (と mkq の cron の登録) が消えて空のことが多い。宣言との照合だけを見る
  test('the periodic jobs', async ({ request }) => {
    const { token } = rootFixture();
    const report = await callWithRows<{ timeZone: string; jobs: unknown[] }>(request, 'admin/queue/cron-jobs', { i: token });
    expect(typeof report.timeZone).toBe('string');
    expect(Array.isArray(report.jobs)).toBe(true);
  });

  // リレーごとの受信と、リレーへ送った配送の失敗 (#3059)。このスタックのリレーは何も届けない
  // ので、宣言との照合を見る
  test('the receipts of the relays', async ({ request }) => {
    const { token } = rootFixture();
    const report = await callWithRows<{ staleAfterDays: number; relays: unknown[] }>(request, 'admin/relays/health', { i: token });
    expect(report.staleAfterDays).toBe(7);
    expect(Array.isArray(report.relays)).toBe(true);
  });

  // 外向きの通信の経路の状態と件数 (#4358)。件数はほかの spec の外向きの要求で増え減りする
  // ので、宣言で照合する。このスタックは中継 Worker を使っていない
  test('the outbound routes and request counts', async ({ request }) => {
    const { token } = rootFixture();
    const st = await callWithRows<{ relay: { configured: boolean }; days: unknown[] }>(request, 'admin/outbound/status', { i: token });
    expect(st.relay.configured).toBe(false);
    expect(st.days).toHaveLength(8);
    // 止める・戻すは meta に書くだけなので、中継を使っていない構成でも応える。最後に戻す
    for (const disabled of [true, false]) {
      const resp = await callApi(request, 'admin/outbound/relay/update', { i: token, disabled });
      expect(resp.status()).toBe(204);
      const after = await callWithRows<{ relay: { disabled: boolean } }>(request, 'admin/outbound/status', { i: token });
      expect(after.relay.disabled).toBe(disabled);
    }
    const bad = await callApi(request, 'admin/outbound/relay/update', { i: token });
    expect(bad.status()).toBe(400);
  });

  test('list and update a federation rule', async ({ request }) => {
    const { token } = rootFixture();
    const created = await callApi(request, 'admin/federation/rules/create', { i: token, name: 'pw read', mode: 'record', target: 'note', hosts: [HOST], unlist: true });
    expect(created.status(), await created.text()).toBe(200);
    const ruleId = ((await created.json()) as { id: string }).id;
    try {
      const rules = await callChecked<{ id: string }[]>(request, 'admin/federation/rules/list', { i: token });
      expect(rules.map((r) => r.id)).toContain(ruleId);
      const updated = await callChecked<{ id: string; name: string }>(request, 'admin/federation/rules/update', {
        i: token, ruleId, name: 'pw read (updated)', mode: 'record', target: 'note', hosts: [HOST], unlist: true,
      });
      expect(updated).toMatchObject({ id: ruleId, name: 'pw read (updated)' });
    } finally {
      expect((await callApi(request, 'admin/federation/rules/delete', { i: token, ruleId })).status()).toBe(204);
    }
  });

  test('the accounts by IP, the related accounts and the lookup log', async ({ request }) => {
    const { token } = rootFixture();
    const user = await signupUser(request, randomUsername('admip'));
    // 記録は回をまたいで残るので、照会する IP を回ごとに変えて、この回の照会を見分ける (文書用の範囲)
    // 0 にすると正規化で `2001:db8::` になり、記録と一致しなくなるので 1 から
    const ip = `2001:db8::${(1 + Math.floor(Math.random() * 0xfffe)).toString(16)}`;
    await callChecked(request, 'admin/ip/accounts', { i: token, ip });
    await callChecked(request, 'admin/ip/related-accounts', { i: token, userId: user.id });
    // 上の 2 つの照会は記録に残る
    const log = await callChecked<{ entries: { kind: string; ip?: string; targetUserId?: string }[] }>(request, 'admin/ip/lookup-log', { i: token });
    expect(log.entries.some((e) => e.ip === ip), 'the lookup by IP is logged').toBe(true);
    expect(log.entries.some((e) => e.targetUserId === user.id), 'the lookup by user is logged').toBe(true);
  });

  // モデレーターの投稿の調査 (#3424)。利用者が root をブロックしていても、公開の投稿は返り、
  // フォロワー限定は返らない。調べたことはモデレーションのログに残る。一般の利用者は呼べない
  test('the notes of a user who blocks the moderator', async ({ request }) => {
    const root = rootFixture();
    const user = await signupUser(request, randomUsername('admnotes'));
    const other = await signupUser(request, randomUsername('admnotx'));
    expect((await callApi(request, 'blocking/create', { i: user.token, userId: root.id })).status()).toBe(200);
    const created = await callApi(request, 'notes/create', { i: user.token, text: 'public note for the investigation', visibility: 'public' });
    expect(created.status()).toBe(200);
    const publicId = ((await created.json()) as { createdNote: { id: string } }).createdNote.id;
    const followers = await callApi(request, 'notes/create', { i: user.token, text: 'followers note', visibility: 'followers' });
    expect(followers.status()).toBe(200);
    const followersId = ((await followers.json()) as { createdNote: { id: string } }).createdNote.id;

    // users/notes は本家の口なので、宣言の照合 (callChecked) ではなく応答だけを見る
    const normal = await callApi(request, 'users/notes', { i: root.token, userId: user.id });
    expect(normal.status()).toBe(200);
    expect(await normal.json(), 'users/notes keeps the block').toEqual([]);

    const notes = await callChecked<{ id: string }[]>(request, 'admin/show-user-notes', { i: root.token, userId: user.id });
    const ids = notes.map((n) => n.id);
    expect(ids).toContain(publicId);
    expect(ids).not.toContain(followersId);

    // ログは非同期に書くので、現れるまで待つ
    await expect.poll(async () => {
      const resp = await callApi(request, 'admin/show-moderation-logs', { i: root.token, type: 'viewUserNotes', limit: 10 });
      expect(resp.status()).toBe(200);
      const logs = (await resp.json()) as { info: { userId?: string } }[];
      return logs.some((l) => l.info.userId === user.id);
    }, { message: 'the read is logged' }).toBe(true);

    const denied = await callApi(request, 'admin/show-user-notes', { i: other.token, userId: user.id });
    expect(denied.status()).toBe(403);
  });

  test('the generations of the backups, after re-authenticating with the password and TOTP', async ({ request }) => {
    const root = rootFixture();
    const reauth = await totpAdmin(request, root, 'admbk');
    try {
      // このスタックにはバックアップのデーモンが無く、世代も置かないので、外側の型だけを照合している
      await callWithRows(request, 'admin/backup/list', { i: reauth.admin.token, password: reauth.password, token: reauth.code(1) });
    } finally {
      expect((await callApi(request, 'admin/roles/delete', { i: root.token, roleId: reauth.roleId })).status()).toBe(204);
    }
  });
});
