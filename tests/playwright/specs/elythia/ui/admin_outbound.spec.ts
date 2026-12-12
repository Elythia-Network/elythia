/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 管理画面の「外向きの通信」(#4358)。経路の状態と、外向きの要求の件数を出す。
//
// このスタックは中継 Worker を使っていないので、実際の応答では中継の操作は出ない。止める・戻す
// のボタンは、admin/outbound/status の応答を中継のある形に差し替えて出し、押したときに
// admin/outbound/relay/update へ送る値までを見る (送る先も差し替え、スタックの meta は変えない)。

import { expect, test } from '@playwright/test';
import { rootFixture, signinAdmin } from '../../../fixtures/admin_table';
import { isTsBackend } from '../../../fixtures/backend';
import { coversRoutes, gotoRoute } from '../../../fixtures/ui_route';

test.describe('admin: outbound requests', () => {
  test.skip(isTsBackend, '外向きの通信の画面は Elythia だけにある');

  test('an administrator sees the routes and the counts', coversRoutes('/admin/outbound'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const loaded = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/admin/outbound/status', { timeout: 15_000 });
    await gotoRoute(page, baseURL!, '/admin/outbound');
    expect((await loaded).ok(), 'admin/outbound/status が失敗した').toBe(true);

    await expect(page.getByTestId('outbound-relay')).toBeVisible();
    await expect(page.getByTestId('outbound-relay-disable')).toHaveCount(0);
    await expect(page.getByTestId('outbound-routes')).toBeVisible();
    // 当日と過去 7 日の 8 行
    await expect(page.getByTestId('outbound-history-row')).toHaveCount(8);
  });

  test('the relay Worker can be turned off and back on', coversRoutes('/admin/outbound'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    let disabled = false;
    const sent: unknown[] = [];
    await page.route('**/api/admin/outbound/status', (route) => route.fulfill({
      json: {
        relay: { configured: true, disabled, dailyLimit: 90000, todayCount: 12, purposes: ['deliver', 'fetch'], preferFor: ['deliver'] },
        processes: [{ id: 'pw/1', role: 'both', updatedAt: new Date().toISOString(), routes: [
          { kind: 'workers', name: '', down: false, downSince: null, retryAt: null, quotaReached: false, disabled },
          { kind: 'proxy', name: 'proxy.example:3128', down: true, downSince: new Date().toISOString(), retryAt: new Date(Date.now() + 30_000).toISOString(), quotaReached: false, disabled: false },
        ] }],
        days: [{ date: '2026-12-06', counts: [
          { kind: 'workers', route: '', purpose: 'deliver', result: 'response', count: 12 },
          { kind: 'proxy', route: 'proxy.example:3128', purpose: 'deliver', result: 'retried', count: 2 },
        ] }],
      },
    }));
    await page.route('**/api/admin/outbound/relay/update', async (route) => {
      const body = JSON.parse(route.request().postData() ?? '{}') as { disabled: boolean };
      sent.push(body.disabled);
      disabled = body.disabled;
      await route.fulfill({ status: 204 });
    });
    await gotoRoute(page, baseURL!, '/admin/outbound');
    await expect(page.getByTestId('outbound-route')).toHaveCount(2);
    await expect(page.getByTestId('outbound-today-row')).toHaveCount(2);
    // 用途ごとに、中継を先に使うか、proxies の並びのとおりかを出す (#4413)。
    await expect(page.getByTestId('outbound-relay-purpose')).toHaveCount(2);
    await expect(page.getByTestId('outbound-relay-purpose').nth(0)).toContainText(/中継Workerを先に使う|Relay Worker first/);
    await expect(page.getByTestId('outbound-relay-purpose').nth(1)).toContainText(/proxiesの並びのとおりに使う|In the order of proxies/);

    await page.getByTestId('outbound-relay-disable').click();
    await page.getByTestId('modal-dialog-ok').click();
    await expect(page.getByTestId('outbound-relay-enable')).toBeVisible();
    await page.getByTestId('outbound-relay-enable').click();
    await page.getByTestId('modal-dialog-ok').click();
    await expect(page.getByTestId('outbound-relay-disable')).toBeVisible();
    expect(sent).toEqual([true, false]);
  });
});
