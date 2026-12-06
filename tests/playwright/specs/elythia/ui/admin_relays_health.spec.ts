/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 管理画面の「リレー」に、リレーごとの受信と、リレーへ送った配送の失敗を出す (#3059)。
//
// このスタックのリレーは届かない宛先 (.invalid) なので、実際には何も受け取らない。
// 本物の endpoint が応答することを確かめてから、一覧と受信の応答を差し替えて、
// 止まったリレーの警告・受信の合計・配送の失敗の描画を見る。

import { expect, test } from '@playwright/test';
import { rootFixture, signinAdmin } from '../../../fixtures/admin_table';
import { isTsBackend } from '../../../fixtures/backend';
import { coversRoutes, gotoRoute } from '../../../fixtures/ui_route';

const isHealth = (r: { url(): string }) => new URL(r.url()).pathname === '/api/admin/relays/health';

test.describe('admin: relay receipts', () => {
  test.skip(isTsBackend, 'リレーの受信の記録は Elythia だけにある');

  test('the relays page shows what each relay delivered', coversRoutes('/admin/relays'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const loaded = page.waitForResponse(isHealth, { timeout: 15_000 });
    await gotoRoute(page, baseURL!, '/admin/relays');
    const resp = await loaded;
    expect(resp.ok(), 'admin/relays/health が失敗した').toBe(true);
    expect(Array.isArray((await resp.json()).relays), 'catchall の {} ではなく本物の endpoint').toBe(true);

    await page.route('**/api/admin/relays/list', (route) => route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify([
        { id: 'r1', inbox: 'https://relay1.example/inbox', status: 'accepted' },
        { id: 'r2', inbox: 'https://relay2.example/inbox', status: 'accepted' },
      ]),
    }));
    await page.route('**/api/admin/relays/health', (route) => route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        trackingSince: '2026-12-01T00:00:00.000Z',
        staleAfterDays: 7,
        dropped: 0,
        relays: [
          {
            id: 'r1', inbox: 'https://relay1.example/inbox', status: 'accepted', lastReceivedAt: '2026-12-06T00:00:00.000Z', acceptedAt: null, stale: false,
            received: [
              { date: '2026-12-06', counts: [{ kind: 'Announce', count: 3 }, { kind: 'Create/Note', count: 1 }] },
              { date: '2026-12-05', counts: [{ kind: 'Announce', count: 2 }] },
            ],
            deliveryFailures: [],
          },
          {
            id: 'r2', inbox: 'https://relay2.example/inbox', status: 'accepted', lastReceivedAt: null, acceptedAt: null, stale: true,
            received: [{ date: '2026-12-06', counts: [] }],
            deliveryFailures: [{ kind: 'Create/Note', class: 'serverError', count: 4 }],
          },
        ],
      }),
    }));
    await gotoRoute(page, baseURL!, '/admin/relays');

    const rows = page.getByTestId('relay-row');
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0).getByTestId('relay-health-received')).toHaveText('6');
    await expect(rows.nth(0)).toContainText('Announce');
    await expect(rows.nth(0).getByTestId('relay-health-stale')).toHaveCount(0);
    await expect(rows.nth(1).getByTestId('relay-health-stale')).toContainText('7 days');
    await expect(rows.nth(1).getByTestId('relay-health-failure')).toContainText('serverError');
    await expect(page.getByText('Receipts from relays are counted since')).toBeVisible();
  });
});
