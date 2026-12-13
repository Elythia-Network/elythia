/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 管理画面の「連合のエラー」(#4420)。admin/federation/errors を読み、絞り込んで新しい順に出す。
//
// 実際の応答で画面が開くことを見てから、応答を差し替えて、行の表示・開いたときの中身・
// 絞り込みの条件・query で開いたときの条件・「もっと見る」・エラーの出し方を見る。
// モデレーターでない利用者に出ないことは、ルートの表 (route_table_permission_users) が見る。

import { expect, type Page, type Route, test } from '@playwright/test';
import { pickSelect, rootFixture, signinAdmin } from '../../../fixtures/admin_table';
import { isTsBackend } from '../../../fixtures/backend';
import { coversRoutes, gotoRoute } from '../../../fixtures/ui_route';

type Req = Record<string, unknown>;

const seen = new Date(Date.now() - 60_000).toISOString();

function row(n: number, over: Record<string, unknown> = {}) {
  return {
    id: `pwfederr${String(n).padStart(4, '0')}`, createdAt: seen, lastSeenAt: seen, count: 3,
    direction: 'outbound', host: 'remote.example', actorUri: null, localUserId: null,
    activityType: 'Create', activityId: `https://local.example/notes/${n}`, reason: 'unauthorized',
    httpStatus: 401, message: 'ap deliver: client error 401', verified: true, ...over,
  };
}

// 要求の本文を記録し、`reply` の結果を返す。
async function routeErrors(page: Page, bodies: Req[], reply: (body: Req) => Parameters<Route['fulfill']>[0]): Promise<void> {
  await page.route('**/api/admin/federation/errors', async (route) => {
    const body = JSON.parse(route.request().postData() ?? '{}') as Req;
    delete body.i;
    bodies.push(body);
    await route.fulfill(reply(body));
  });
}

test.describe('admin: federation errors', () => {
  test.skip(isTsBackend, '連合のエラーの画面は Elythia だけにある');

  test('an administrator opens the list', coversRoutes('/admin/federation-errors'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const res = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/admin/federation/errors', { timeout: 15_000 });
    await gotoRoute(page, baseURL!, '/admin/federation-errors');
    expect((await res).ok(), 'admin/federation/errors が失敗した').toBe(true);
    await expect(page.getByTestId('federation-errors-filters')).toBeVisible();
    await expect(page.getByTestId('federation-errors-error')).toHaveCount(0);
  });

  test('rows show the reason, the direction, the remote and the count, and open to the details', coversRoutes('/admin/federation-errors'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const bodies: Req[] = [];
    await routeErrors(page, bodies, () => ({ json: { retentionDays: 7, items: [
      row(2),
      row(1, { direction: 'inbound', host: 'claimed.example', actorUri: 'https://claimed.example/users/alice', reason: 'key_fetch_failed', httpStatus: null, count: 12, verified: false, message: 'fetch key: timeout' }),
    ] } }));
    await gotoRoute(page, baseURL!, '/admin/federation-errors');
    const rows = page.getByTestId('federation-errors-row');
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0)).toContainText('Our signature was rejected (401)');
    await expect(rows.nth(0)).toContainText('Outbound');
    await expect(rows.nth(0)).toContainText('remote.example');
    await expect(rows.nth(0)).toContainText('×3');
    await expect(rows.nth(0).getByTestId('federation-errors-unverified')).toHaveCount(0);
    await expect(rows.nth(1)).toContainText('Could not fetch the remote public key');
    await expect(rows.nth(1)).toContainText('https://claimed.example/users/alice');
    await expect(rows.nth(1)).toContainText('×12');
    // 署名を確かめていない行は、相手が申告どおりとは限らないことを示す
    await expect(rows.nth(1).getByTestId('federation-errors-unverified')).toBeVisible();
    await expect(page.getByText('Records older than 7 days are deleted.', { exact: false })).toBeVisible();

    await rows.nth(0).getByTestId('folder-header').click();
    await expect(rows.nth(0)).toContainText('https://local.example/notes/2');
    await expect(rows.nth(0)).toContainText('Create');
    await expect(rows.nth(0).getByTestId('federation-errors-status')).toHaveText('401');
    await expect(rows.nth(0).getByTestId('federation-errors-message')).toHaveText('ap deliver: client error 401');
    expect(bodies).toEqual([{ limit: 30 }]);
  });

  test('the filters are sent, and clearing them lists everything again', coversRoutes('/admin/federation-errors'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const bodies: Req[] = [];
    await routeErrors(page, bodies, (body) => ({ json: { retentionDays: 7, items: body.host ? [row(1, { reason: 'server_error', httpStatus: 503 })] : [] } }));
    await gotoRoute(page, baseURL!, '/admin/federation-errors');
    await expect(page.getByTestId('federation-errors-empty')).toBeVisible();

    await page.getByTestId('federation-errors-host').locator('input').fill('remote.example');
    await page.getByTestId('federation-errors-actor').locator('input').fill('@alice@remote.example');
    await pickSelect(page, page.getByTestId('federation-errors-direction'), 'Outbound');
    await pickSelect(page, page.getByTestId('federation-errors-reason'), 'Remote server error (5xx)');
    await page.getByTestId('federation-errors-apply').click();
    await expect(page.getByTestId('federation-errors-row')).toHaveCount(1);
    await expect(page.getByTestId('federation-errors-row')).toContainText('Remote server error (5xx)');
    expect(bodies.at(-1)).toEqual({ host: 'remote.example', actor: '@alice@remote.example', direction: 'outbound', reason: 'server_error', limit: 30 });

    await page.getByTestId('federation-errors-clear').click();
    await expect(page.getByTestId('federation-errors-empty')).toBeVisible();
    expect(bodies.at(-1)).toEqual({ limit: 30 });
    await expect(page.getByTestId('federation-errors-host').locator('input')).toHaveValue('');
  });

  test('the query opens the list already filtered', coversRoutes('/admin/federation-errors'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const bodies: Req[] = [];
    await routeErrors(page, bodies, () => ({ json: { retentionDays: 7, items: [row(1)] } }));
    await gotoRoute(page, baseURL!, '/admin/federation-errors?host=remote.example&direction=key_fetch&reason=no_such_reason');
    await expect(page.getByTestId('federation-errors-row')).toHaveCount(1);
    // 知らない理由は捨てる (送ると宣言の検査で 400 になる)
    expect(bodies[0]).toEqual({ host: 'remote.example', direction: 'key_fetch', limit: 30 });
    await expect(page.getByTestId('federation-errors-host').locator('input')).toHaveValue('remote.example');
  });

  test('a local user from the query is shown by name, and rows show the local user', coversRoutes('/admin/federation-errors'), async ({ page, baseURL }) => {
    const root = rootFixture();
    await signinAdmin(page, baseURL!, root);
    const bodies: Req[] = [];
    await routeErrors(page, bodies, () => ({ json: { retentionDays: 7, items: [row(2, { localUserId: root.id }), row(1, { localUserId: 'pwgoneuser' })] } }));
    await gotoRoute(page, baseURL!, `/admin/federation-errors?userId=${root.id}`);
    await expect(page.getByTestId('federation-errors-user')).toContainText(`@${root.username}`);
    const rows = page.getByTestId('federation-errors-row');
    await rows.nth(0).getByTestId('folder-header').click();
    await expect(rows.nth(0)).toContainText(`@${root.username}`);
    // 引けない利用者 (退会など) は、そうと分かる文言で出す
    await rows.nth(1).getByTestId('folder-header').click();
    await expect(rows.nth(1)).toContainText('(user not found)');
    expect(bodies[0]).toEqual({ userId: root.id, limit: 30 });

    await page.getByTestId('federation-errors-user-clear').click();
    await expect(page.getByTestId('federation-errors-user-select')).toBeVisible();
    await page.getByTestId('federation-errors-apply').click();
    await expect.poll(() => bodies.at(-1)).toEqual({ limit: 30 });
  });

  test('more rows are loaded with the same filters', coversRoutes('/admin/federation-errors'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const bodies: Req[] = [];
    // 1 ページ目はちょうど 30 件 (続きがあるかもしれない)、2 ページ目は 1 件で終わり。
    await routeErrors(page, bodies, (body) => ({ json: { retentionDays: 7, items: body.untilId ? [row(0)] : Array.from({ length: 30 }, (_, i) => row(31 - i)) } }));
    await gotoRoute(page, baseURL!, '/admin/federation-errors?host=remote.example');
    await expect(page.getByTestId('federation-errors-row')).toHaveCount(30);
    // 入力欄を書き換えても、続きは読み込んだときの条件で引く
    await page.getByTestId('federation-errors-host').locator('input').fill('other.example');
    await page.getByTestId('federation-errors-load-more').click();
    await expect(page.getByTestId('federation-errors-row')).toHaveCount(31);
    await expect(page.getByTestId('federation-errors-load-more')).toHaveCount(0);
    expect(bodies).toEqual([
      { host: 'remote.example', limit: 30 },
      { host: 'remote.example', limit: 30, untilId: 'pwfederr0002' },
    ]);
  });

  test('a slower earlier response does not replace the later one', coversRoutes('/admin/federation-errors'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const bodies: Req[] = [];
    await page.route('**/api/admin/federation/errors', async (route) => {
      const body = JSON.parse(route.request().postData() ?? '{}') as Req;
      bodies.push(body);
      // 先に出した slow.example の要求だけ、後の要求より遅れて返す
      if (body.host === 'slow.example') await new Promise((r) => setTimeout(r, 2_000));
      await route.fulfill({ json: { retentionDays: 7, items: body.host ? [row(1, { host: String(body.host) })] : [] } });
    });
    await gotoRoute(page, baseURL!, '/admin/federation-errors');
    await expect(page.getByTestId('federation-errors-empty')).toBeVisible();
    const hostInput = page.getByTestId('federation-errors-host').locator('input');
    const slowResponse = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/admin/federation/errors' && (r.request().postDataJSON() as Req | null)?.host === 'slow.example', { timeout: 15_000 });
    await hostInput.fill('slow.example');
    await hostInput.press('Enter');
    await expect.poll(() => bodies.length).toBe(2);
    await hostInput.fill('fast.example');
    await hostInput.press('Enter');
    await expect(page.getByTestId('federation-errors-row')).toContainText('fast.example');
    await expect.poll(() => bodies.length).toBe(3);
    // 遅れた応答が届いた後も、後の条件の一覧のまま
    await slowResponse;
    await expect(page.getByTestId('federation-errors-row')).toHaveCount(1);
    await expect(page.getByTestId('federation-errors-row')).toContainText('fast.example');
  });

  test('after a failed filter, more rows are loaded with the filters of the list shown', coversRoutes('/admin/federation-errors'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const bodies: Req[] = [];
    await routeErrors(page, bodies, (body) => {
      if (body.host) return { status: 500, json: { error: { message: 'pw failure', code: 'INTERNAL_ERROR', id: '5d37dbcb-891e-41ca-a3d6-e690c97775ac' } } };
      return { json: { retentionDays: 7, items: body.untilId ? [row(0)] : Array.from({ length: 30 }, (_, i) => row(31 - i)) } };
    });
    await gotoRoute(page, baseURL!, '/admin/federation-errors');
    await expect(page.getByTestId('federation-errors-row')).toHaveCount(30);
    await page.getByTestId('federation-errors-host').locator('input').fill('foo.example');
    await page.getByTestId('federation-errors-apply').click();
    await expect(page.getByTestId('federation-errors-error')).toBeVisible();
    await page.getByTestId('federation-errors-load-more').click();
    await expect(page.getByTestId('federation-errors-row')).toHaveCount(31);
    // 続きは、出ている一覧の条件 (条件なし) で引く
    expect(bodies.at(-1)).toEqual({ limit: 30, untilId: 'pwfederr0002' });
  });

  test('an unknown actor and a failure are shown as messages, keeping the list', coversRoutes('/admin/federation-errors'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const bodies: Req[] = [];
    await routeErrors(page, bodies, (body) => {
      if (body.actor) return { status: 400, json: { error: { message: 'No such actor.', code: 'NO_SUCH_ACTOR', id: '00000000-0000-0000-0000-000000000000' } } };
      if (body.host) return { status: 500, json: { error: { message: 'pw failure', code: 'INTERNAL_ERROR', id: '5d37dbcb-891e-41ca-a3d6-e690c97775ac' } } };
      return { json: { retentionDays: 7, items: [row(1)] } };
    });
    await gotoRoute(page, baseURL!, '/admin/federation-errors');
    await expect(page.getByTestId('federation-errors-row')).toHaveCount(1);

    await page.getByTestId('federation-errors-actor').locator('input').fill('@nobody@remote.example');
    await page.getByTestId('federation-errors-apply').click();
    await expect(page.getByTestId('federation-errors-error')).toContainText('This server does not know that user.');
    await expect(page.getByTestId('federation-errors-row')).toHaveCount(1);

    await page.getByTestId('federation-errors-actor').locator('input').fill('');
    await page.getByTestId('federation-errors-host').locator('input').fill('remote.example');
    await page.getByTestId('federation-errors-apply').click();
    await expect(page.getByTestId('federation-errors-error')).toContainText('Could not load. pw failure');
    await expect(page.getByTestId('federation-errors-row')).toHaveCount(1);
  });
});
