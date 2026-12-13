/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 利用者の管理画面とサーバーの情報の画面の「連合のエラー」の入り口 (#4421)。
// admin/federation/errors/summary で直近の回数を数え、失敗があるときだけ、その相手に
// 絞った「連合のエラー」(/admin/federation-errors) への入り口を出す。
//
// このスタックには連合の相手がいないので、リモートの利用者は users/show の応答の host を
// 書き換えて作り、サーバーの情報は federation/show-instance を差し替える。件数は差し替えて、
// 出る・出ないと、開いた先の絞り込みを見る。差し替えない実際の件数の API が応えることも見る。

import { expect, type Page, test } from '@playwright/test';
import { rootFixture, signinAdmin } from '../../../fixtures/admin_table';
import { randomUsername, signupUser } from '../../../fixtures/auth';
import { isTsBackend } from '../../../fixtures/backend';
import { uiSigninAs } from '../../../fixtures/ui_auth';
import { coversRoutes, gotoRoute } from '../../../fixtures/ui_route';

type Req = Record<string, unknown>;

const HOST = 'remote.example';

/** A minimal federation instance row for federation/show-instance. */
const INSTANCE = {
  id: 'pwfederrentry01', firstRetrievedAt: '2026-12-01T00:00:00.000Z', host: HOST,
  usersCount: 0, notesCount: 0, followingCount: 0, followersCount: 0,
  isNotResponding: false, isSuspended: false, suspensionState: 'none', isBlocked: false,
  softwareName: null, softwareVersion: null, openRegistrations: null,
  name: null, description: null, maintainerName: null, maintainerEmail: null,
  isSilenced: false, isMediaSilenced: false, iconUrl: null, faviconUrl: null, themeColor: null,
  infoUpdatedAt: null, latestRequestReceivedAt: null, moderationNote: '',
};

// 件数の要求の本文を記録し、`reply` を返す。
async function routeSummary(page: Page, bodies: Req[], reply: { status?: number; json: unknown }): Promise<void> {
  await page.route('**/api/admin/federation/errors/summary', async (route) => {
    const body = JSON.parse(route.request().postData() ?? '{}') as Req;
    delete body.i;
    bodies.push(body);
    await route.fulfill(reply);
  });
}

// 開いた先の一覧の要求の本文を記録する (中身は空)。
async function routeList(page: Page, bodies: Req[]): Promise<void> {
  await page.route('**/api/admin/federation/errors', async (route) => {
    const body = JSON.parse(route.request().postData() ?? '{}') as Req;
    delete body.i;
    bodies.push(body);
    await route.fulfill({ json: { retentionDays: 7, items: [] } });
  });
}

test.describe('admin: the entry to the federation errors of a remote or a user', () => {
  test.skip(isTsBackend, '連合のエラーの画面は Elythia だけにある');

  test('a local user with failures has the entry, which opens the list for that user', coversRoutes('/admin/user/:userId', '/admin/federation-errors'), async ({ page, baseURL, request }) => {
    const user = await signupUser(request, randomUsername('pwfederr'));
    await signinAdmin(page, baseURL!, rootFixture());
    const sums: Req[] = [];
    const lists: Req[] = [];
    await routeSummary(page, sums, { json: { retentionDays: 7, rows: 2, failures: 1234 } });
    await routeList(page, lists);
    await gotoRoute(page, baseURL!, `/admin/user/${user.id}`);
    const link = page.getByTestId('federation-errors-link');
    await expect(link).toBeVisible();
    await expect(link.getByTestId('federation-errors-link-count')).toHaveText('×1,234 in the last 7 days');
    await expect(link).toContainText('Federation errors involving this user');
    expect(sums).toEqual([{ userId: user.id }]);

    await link.click();
    await expect.poll(() => lists.length).toBe(1);
    expect(lists[0]).toEqual({ userId: user.id, limit: 30 });
    expect(new URL(page.url()).pathname).toBe('/admin/federation-errors');
  });

  test('a remote user is filtered as @user@host', coversRoutes('/admin/user/:userId', '/admin/federation-errors'), async ({ page, baseURL, request }) => {
    const user = await signupUser(request, randomUsername('pwfederr'));
    await signinAdmin(page, baseURL!, rootFixture());
    // 実際の応答の host を書き換えて、リモートの利用者として描かせる
    await page.route('**/api/users/show', async (route) => {
      const resp = await route.fetch();
      const json = await resp.json() as Record<string, unknown>;
      await route.fulfill({ response: resp, json: { ...json, host: HOST } });
    });
    const sums: Req[] = [];
    const lists: Req[] = [];
    await routeSummary(page, sums, { json: { retentionDays: 7, rows: 1, failures: 3 } });
    await routeList(page, lists);
    await gotoRoute(page, baseURL!, `/admin/user/${user.id}`);
    // 相手で数える入り口と、送信も含めてホストで数える入り口の 2 つを並べる
    const link = page.locator('[data-testid="federation-errors-link"][data-scope="actor"]');
    await expect(link).toBeVisible();
    await expect(link).toContainText('Federation errors with this remote user');
    const hostLink = page.locator('[data-testid="federation-errors-link"][data-scope="host"]');
    await expect(hostLink).toContainText(`Federation errors with ${HOST}`);
    expect(sums).toHaveLength(2);
    expect(sums).toContainEqual({ actor: `@${user.username}@${HOST}` });
    expect(sums).toContainEqual({ host: HOST });

    await link.click();
    await expect.poll(() => lists.length).toBe(1);
    // query の値は 2 回デコードされるが、@user@host は元に戻る
    expect(lists[0]).toEqual({ actor: `@${user.username}@${HOST}`, limit: 30 });
  });

  test('no failures, no entry; a failure to count still shows it', coversRoutes('/admin/user/:userId'), async ({ page, baseURL, request }) => {
    const user = await signupUser(request, randomUsername('pwfederr'));
    await signinAdmin(page, baseURL!, rootFixture());
    let reply: { status?: number; json: unknown } = { json: { retentionDays: 7, rows: 0, failures: 0 } };
    await page.route('**/api/admin/federation/errors/summary', (route) => route.fulfill(reply));
    const counted = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/admin/federation/errors/summary', { timeout: 15_000 });
    await gotoRoute(page, baseURL!, `/admin/user/${user.id}`);
    await counted;
    // 数え終えた印を待ってから、入り口が無いことを見る (応答の直後は、まだ描かれていないことがある)
    await expect(page.getByTestId('federation-errors-link-none')).toBeAttached();
    await expect(page.getByTestId('federation-errors-link')).toHaveCount(0);

    // 数えられないときは、失敗が無いとは言えないので入り口を出す
    reply = { status: 500, json: { error: { message: 'pw failure', code: 'INTERNAL_ERROR', id: '5d37dbcb-891e-41ca-a3d6-e690c97775ac' } } };
    const failed = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/admin/federation/errors/summary', { timeout: 15_000 });
    await page.reload();
    await failed;
    await expect(page.getByTestId('federation-errors-link-unavailable')).toBeVisible();
  });

  test('the server page has the entry for that host', coversRoutes('/instance-info/:host', '/admin/federation-errors'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    await page.route('**/api/federation/show-instance', (route) => route.fulfill({ json: INSTANCE }));
    const sums: Req[] = [];
    const lists: Req[] = [];
    await routeSummary(page, sums, { json: { retentionDays: 7, rows: 4, failures: 9 } });
    await routeList(page, lists);
    await gotoRoute(page, baseURL!, `/instance-info/${HOST}`);
    const link = page.getByTestId('federation-errors-link');
    await expect(link).toBeVisible();
    await expect(link.getByTestId('federation-errors-link-count')).toHaveText('×9 in the last 7 days');
    await expect(link).toContainText(`Federation errors with ${HOST}`);
    expect(sums).toEqual([{ host: HOST }]);
    await link.click();
    await expect.poll(() => lists.length).toBe(1);
    expect(lists[0]).toEqual({ host: HOST, limit: 30 });
  });

  test('the real count answers', coversRoutes('/admin/user/:userId'), async ({ page, baseURL, request }) => {
    const user = await signupUser(request, randomUsername('pwfederr'));
    await signinAdmin(page, baseURL!, rootFixture());
    const counted = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/admin/federation/errors/summary', { timeout: 15_000 });
    await gotoRoute(page, baseURL!, `/admin/user/${user.id}`);
    const resp = await counted;
    expect(resp.ok(), 'admin/federation/errors/summary が失敗した').toBe(true);
    expect(await resp.json()).toMatchObject({ retentionDays: 7, rows: 0, failures: 0 });
  });

  // サーバーの情報の画面は誰でも開ける。モデレーターでなければ、件数を問い合わせない
  test('a user without a role is not asked for the count on the server page', coversRoutes('/instance-info/:host'), async ({ page, baseURL, request }) => {
    const user = await signupUser(request, randomUsername('pwfederr'));
    await uiSigninAs(page, request, baseURL!, user);
    // 呼ばれたら数える (応答は件数ありにして、呼ばれたら入り口が出るようにする)
    let asked = 0;
    await page.route('**/api/admin/federation/errors/summary', async (route) => {
      asked++;
      await route.fulfill({ json: { retentionDays: 7, rows: 1, failures: 1 } });
    });
    await page.route('**/api/federation/show-instance', (route) => route.fulfill({ json: INSTANCE }));
    const shown = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/federation/show-instance', { timeout: 15_000 });
    await gotoRoute(page, baseURL!, `/instance-info/${HOST}`);
    await shown;
    await expect(page.getByText(HOST).first()).toBeVisible();
    await page.waitForLoadState('networkidle');
    expect(asked).toBe(0);
    await expect(page.getByTestId('federation-errors-link')).toHaveCount(0);
  });
});
