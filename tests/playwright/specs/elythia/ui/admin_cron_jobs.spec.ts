/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 管理画面の「ジョブキュー」の「定期処理」(#3050)。queue を回すプロセスが登録した cron の
// 一覧と、最後の実行を出す。
//
// このスタックは spec の準備で Redis を FLUSHDB するので、cron の一覧 (と mkq の cron の登録) が
// 消えて空のことが多い。実際の応答では、行の数が一覧と合うこと (空なら空の文言) だけを見て、
// 止まったものと失敗したものを含む応答に差し替えて、上に並ぶことと文言を見る。

import { expect, test } from '@playwright/test';
import { rootFixture, signinAdmin } from '../../../fixtures/admin_table';
import { isTsBackend } from '../../../fixtures/backend';
import { coversRoutes, gotoRoute } from '../../../fixtures/ui_route';

const isCronJobs = (r: { url(): string }) => new URL(r.url()).pathname === '/api/admin/queue/cron-jobs';

test.describe('admin: periodic jobs', () => {
  test.skip(isTsBackend, '定期処理の記録は Elythia だけにある');

  test('the job queue page lists the recorded cron jobs', coversRoutes('/admin/job-queue'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const loaded = page.waitForResponse(isCronJobs, { timeout: 15_000 });
    await gotoRoute(page, baseURL!, '/admin/job-queue');
    const resp = await loaded;
    expect(resp.ok(), 'admin/queue/cron-jobs が失敗した').toBe(true);
    const body = await resp.json() as { timeZone: string; jobs: { taskType: string }[] };
    expect(typeof body.timeZone).toBe('string');
    expect(Array.isArray(body.jobs), 'catchall の {} ではなく本物の endpoint').toBe(true);
    await expect(page.getByTestId('cron-jobs-row')).toHaveCount(body.jobs.length);
    if (body.jobs.length === 0) {
      await expect(page.getByTestId('cron-jobs')).toContainText('No periodic jobs are recorded');
    }
  });

  test('stopped and failed jobs come first', coversRoutes('/admin/job-queue'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    await page.route('**/api/admin/queue/cron-jobs', (route) => route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        timeZone: 'Asia/Tokyo',
        jobs: [
          {
            taskType: 'chart:tick', plugin: null, cron: '55 * * * *', registeredAt: '2026-12-06T00:00:00.000Z', nextRunAt: '2026-12-06T01:55:00.000Z', stale: false, failed: false,
            last: { startedAt: '2026-12-06T00:55:00.000Z', finishedAt: '2026-12-06T00:55:01.000Z', durationMs: 1000, result: 'success', error: null, processed: null, lastSuccessAt: '2026-12-06T00:55:01.000Z', lastActiveAt: null },
          },
          {
            taskType: 'maintenance:clean', plugin: null, cron: '0 0 * * *', registeredAt: '2026-12-01T00:00:00.000Z', nextRunAt: '2026-12-07T00:00:00.000Z', stale: true, failed: false,
            last: { startedAt: '2026-12-03T00:00:00.000Z', finishedAt: '2026-12-03T00:00:02.000Z', durationMs: 2000, result: 'success', error: null, processed: 4, lastSuccessAt: '2026-12-03T00:00:02.000Z', lastActiveAt: '2026-12-03T00:00:02.000Z' },
          },
          {
            taskType: 'plugin:demo:tick', plugin: 'demo', cron: '*/10 * * * *', registeredAt: '2026-12-06T00:00:00.000Z', nextRunAt: '2026-12-06T01:10:00.000Z', stale: false, failed: true,
            last: { startedAt: '2026-12-06T01:00:00.000Z', finishedAt: '2026-12-06T01:00:00.100Z', durationMs: 100, result: 'failure', error: 'boom', processed: null, lastSuccessAt: null, lastActiveAt: null },
          },
        ],
      }),
    }));
    await gotoRoute(page, baseURL!, '/admin/job-queue');

    const rows = page.getByTestId('cron-jobs-row');
    await expect(rows).toHaveCount(3);
    await expect(rows.nth(0)).toContainText('maintenance:clean');
    await expect(rows.nth(0)).toContainText('Has not started for two scheduled runs');
    await expect(rows.nth(1)).toContainText('plugin:demo:tick');
    await expect(rows.nth(1)).toContainText('Plugin: demo');
    await expect(rows.nth(1)).toContainText('boom');
    await expect(rows.nth(2)).toContainText('chart:tick');
    await expect(page.getByTestId('cron-jobs')).toContainText('2 with problems');
    await expect(page.getByTestId('cron-jobs')).toContainText('Asia/Tokyo');
  });
});
