/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// サーバーの情報のページの「配送元のIP」の節 (#4339)。管理者のときだけ置き、
// admin/federation/inbound-ips を host で引いて出す。
//
// このスタックには連合の相手がいないので、federation/show-instance はどのホストにも空を
// 返し、ページは中身を描かない。そこでサーバーの行だけを差し替えて返す。
// admin/federation/inbound-ips は差し替えず、実際の API が応え、読めたときの表示
// (「記録はありません」か、IP の行) が出ることまでを見る。

import { expect, test } from '@playwright/test';
import { rootFixture, signinAdmin } from '../../../fixtures/admin_table';
import { isTsBackend } from '../../../fixtures/backend';
import { coversRoutes, gotoRoute } from '../../../fixtures/ui_route';

const HOST = 'remote.example';

/** A minimal federation instance row for federation/show-instance. */
const INSTANCE = {
  id: 'pwinboundip0001', firstRetrievedAt: '2026-12-01T00:00:00.000Z', host: HOST,
  usersCount: 0, notesCount: 0, followingCount: 0, followersCount: 0,
  isNotResponding: false, isSuspended: false, suspensionState: 'none', isBlocked: false,
  softwareName: null, softwareVersion: null, openRegistrations: null,
  name: null, description: null, maintainerName: null, maintainerEmail: null,
  isSilenced: false, isMediaSilenced: false, iconUrl: null, faviconUrl: null, themeColor: null,
  infoUpdatedAt: null, latestRequestReceivedAt: null, moderationNote: '',
};

test.describe('admin: the source IPs of a federated server', () => {
  test.skip(isTsBackend, '配送元の IP は Elythia だけにある');

  test('an administrator sees the source IPs on the server page', coversRoutes('/instance-info/:host'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    await page.route('**/api/federation/show-instance', (route) => route.fulfill({ json: INSTANCE }));
    const listed = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/admin/federation/inbound-ips', { timeout: 15_000 });
    await gotoRoute(page, baseURL!, `/instance-info/${HOST}`);
    const resp = await listed;
    expect(resp.ok(), 'admin/federation/inbound-ips が失敗した').toBe(true);
    expect(JSON.parse(resp.request().postData() ?? '{}')).toMatchObject({ host: HOST });

    const section = page.getByTestId('inbound-ips');
    await expect(section).toBeVisible();
    // 読めなかったときの表示ではなく、「記録はありません」か IP の行のどちらかが出る
    await expect(section.getByTestId('inbound-ips-failed')).toHaveCount(0);
    await expect(section.getByTestId('inbound-ips-none').or(section.getByTestId('inbound-ip').first())).toBeVisible();
  });
});
