/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// サーバーの情報のページの「このサーバーへの接続」(#4511)。管理者のときだけ置き、経路と
// IPv4/IPv6 を選ぶとその場で admin/federation/update-instance に送る。
//
// このスタックには連合の相手がいないので、instance の行を DB に入れて開き、終わったら消す
// (fixtures/db.ts)。選んだ値が送られ、DB に残り、開き直しても出ることまでを見る。
// API の書き込みが外向きの接続の引く設定に入ることと、その設定が接続に効くことは、Go の
// テスト (internal/server の outbound_host_policy_admin_test.go と outbound_host_policy_test.go) が見る。

import { expect, type Page, test } from '@playwright/test';
import { pickSelect, rootFixture, signinAdmin } from '../../../fixtures/admin_table';
import { isTsBackend } from '../../../fixtures/backend';
import { rowId, withDb } from '../../../fixtures/db';
import { coversRoutes, gotoRoute } from '../../../fixtures/ui_route';

// 選ぶと送り、応答 (204) を待って、送った本文を返す。
async function pickAndSave(page: Page, testId: string, label: string): Promise<Record<string, unknown>> {
  const saved = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/admin/federation/update-instance', { timeout: 15_000 });
  await pickSelect(page, page.getByTestId(testId), label);
  const resp = await saved;
  expect(resp.status(), 'admin/federation/update-instance が失敗した').toBe(204);
  // 本文には認証の token (i) も入るので外して比べる
  const { i: _token, ...body } = JSON.parse(resp.request().postData() ?? '{}') as Record<string, unknown>;
  return body;
}

async function stored(id: string): Promise<{ outboundRoute: string; outboundAddressFamily: string }> {
  return withDb(async (db) => (await db.query('SELECT "outboundRoute", "outboundAddressFamily" FROM instance WHERE id = $1', [id])).rows[0]);
}

test.describe('admin: the connection route to a federated server', () => {
  test.skip(isTsBackend, '連合先ごとの経路は Elythia だけにある');

  test('an administrator changes the route and the IP version, and they stay after a reload', coversRoutes('/instance-info/:host'), async ({ page, baseURL }) => {
    const id = rowId();
    const host = `pw-${id}.invalid`;
    try {
      await withDb((db) => db.query('INSERT INTO instance (id, host, "firstRetrievedAt", "suspensionState") VALUES ($1, $2, now(), $3)', [id, host, 'none']));
      await signinAdmin(page, baseURL!, rootFixture());
      await gotoRoute(page, baseURL!, `/instance-info/${host}`);

      const section = page.getByTestId('outbound-policy');
      await expect(section).toBeVisible({ timeout: 15_000 });
      await expect(page.getByTestId('outbound-route')).toContainText('Default');
      await expect(page.getByTestId('outbound-family')).toContainText('Default');

      // 変えた方だけを送る (もう片方はサーバーが今の値のまま残す)
      expect(await pickAndSave(page, 'outbound-route', 'Connect directly')).toEqual({ host, outboundRoute: 'direct' });
      await expect(page.getByTestId('outbound-route')).toContainText('this server\'s IP address');
      expect(await pickAndSave(page, 'outbound-family', 'IPv6 first')).toEqual({ host, outboundAddressFamily: 'prefer-ipv6' });
      expect(await stored(id)).toEqual({ outboundRoute: 'direct', outboundAddressFamily: 'prefer-ipv6' });

      await page.reload();
      await expect(section).toBeVisible({ timeout: 15_000 });
      await expect(page.getByTestId('outbound-route')).toContainText('Connect directly');
      await expect(page.getByTestId('outbound-family')).toContainText('IPv6 first');

      // 既定へ戻せる
      expect(await pickAndSave(page, 'outbound-route', 'Default')).toEqual({ host, outboundRoute: 'default' });
      expect(await stored(id)).toEqual({ outboundRoute: 'default', outboundAddressFamily: 'prefer-ipv6' });
    } finally {
      await withDb((db) => db.query('DELETE FROM instance WHERE id = $1', [id]));
    }
  });
});
