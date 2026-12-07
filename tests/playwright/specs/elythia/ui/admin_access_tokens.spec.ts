/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 管理画面の「アクセストークン」(#3065)。アプリごとの数と、管理の権限を持つトークンを出す。
//
// 実際の応答で画面が開くことを見てから、応答を差し替えて、表の行・名前の無いまとまり・
// 見つからない利用者・「もっと見る」で続きを引くことを見る。

import { expect, test } from '@playwright/test';
import { rootFixture, signinAdmin } from '../../../fixtures/admin_table';
import { isTsBackend } from '../../../fixtures/backend';
import { coversRoutes, gotoRoute } from '../../../fixtures/ui_route';

test.describe('admin: access tokens', () => {
  test.skip(isTsBackend, 'アクセストークンの棚卸しの画面は Elythia だけにある');

  test('an administrator opens the inventory', coversRoutes('/admin/access-tokens'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const apps = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/admin/access-tokens/apps', { timeout: 15_000 });
    const scoped = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/admin/access-tokens/admin-scoped', { timeout: 15_000 });
    await gotoRoute(page, baseURL!, '/admin/access-tokens');
    expect((await apps).ok(), 'admin/access-tokens/apps が失敗した').toBe(true);
    expect((await scoped).ok(), 'admin/access-tokens/admin-scoped が失敗した').toBe(true);
    await expect(page.getByTestId('access-tokens-apps')).toBeVisible();
    await expect(page.getByTestId('access-tokens-admin-scoped')).toBeVisible();
    await expect(page.getByTestId('access-tokens-error')).toHaveCount(0);
  });

  test('the groups and the admin-scoped tokens are listed, and more are loaded', coversRoutes('/admin/access-tokens'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const used = new Date(Date.now() - 60_000).toISOString();
    await page.route('**/api/admin/access-tokens/apps', (route) => route.fulfill({
      json: { totalGroups: 2, totalTokens: 5, groups: [
        { appId: 'app1', name: 'pw-client', tokens: 4, users: 3, lastUsedAt: used },
        { appId: null, name: null, tokens: 1, users: 1, lastUsedAt: null },
      ] },
    }));
    const untilIds: unknown[] = [];
    const token = (n: number) => ({
      id: `pwtoken${String(n).padStart(4, '0')}`, userId: 'gone', user: null, appId: null, name: `pw-token-${n}`,
      permission: ['read:account', 'write:admin:meta'], adminPermission: ['write:admin:meta'], createdAt: used, lastUsedAt: n % 2 === 0 ? used : null,
    });
    await page.route('**/api/admin/access-tokens/admin-scoped', async (route) => {
      const body = JSON.parse(route.request().postData() ?? '{}') as { untilId?: string };
      untilIds.push(body.untilId ?? null);
      // 1 ページ目はちょうど 30 件 (続きがあるかもしれない)、2 ページ目は 1 件で終わり。
      const json = body.untilId ? [token(99)] : Array.from({ length: 30 }, (_, i) => token(30 - i));
      await route.fulfill({ json });
    });
    await gotoRoute(page, baseURL!, '/admin/access-tokens');
    await expect(page.getByTestId('access-tokens-app-row')).toHaveCount(2);
    await expect(page.getByTestId('access-tokens-app-row').nth(0)).toContainText('pw-client');
    await expect(page.getByTestId('access-tokens-app-row').nth(1)).toContainText('(no name)');
    await expect(page.getByTestId('access-tokens-admin-scoped-row')).toHaveCount(30);
    await expect(page.getByTestId('access-tokens-admin-scoped-row').first()).toContainText('(user not found)');
    await expect(page.getByTestId('access-tokens-admin-scoped-row').first()).toContainText('write:admin:meta');

    await page.getByTestId('access-tokens-load-more').click();
    await expect(page.getByTestId('access-tokens-admin-scoped-row')).toHaveCount(31);
    await expect(page.getByTestId('access-tokens-load-more')).toHaveCount(0);
    expect(untilIds).toEqual([null, 'pwtoken0001']);
  });

  test('a failure to load more or to reload keeps the list', coversRoutes('/admin/access-tokens'), async ({ page, baseURL }) => {
    await signinAdmin(page, baseURL!, rootFixture());
    const used = new Date(Date.now() - 60_000).toISOString();
    await page.route('**/api/admin/access-tokens/apps', (route) => route.fulfill({ json: { totalGroups: 0, totalTokens: 0, groups: [] } }));
    await page.route('**/api/admin/access-tokens/admin-scoped', async (route) => {
      const body = JSON.parse(route.request().postData() ?? '{}') as { untilId?: string };
      if (body.untilId) {
        await route.fulfill({ status: 500, json: { error: { message: 'pw failure', code: 'INTERNAL_ERROR', id: '5d37dbcb-891e-41ca-a3d6-e690c97775ac' } } });
        return;
      }
      await route.fulfill({ json: Array.from({ length: 30 }, (_, i) => ({
        id: `pwfail${String(30 - i).padStart(4, '0')}`, userId: 'gone', user: null, appId: null, name: null,
        permission: ['read:admin:meta'], adminPermission: ['read:admin:meta'], createdAt: used, lastUsedAt: null,
      })) });
    });
    await gotoRoute(page, baseURL!, '/admin/access-tokens');
    await expect(page.getByTestId('access-tokens-admin-scoped-row')).toHaveCount(30);
    await page.getByTestId('access-tokens-load-more').click();
    await expect(page.getByTestId('access-tokens-load-more-error')).toBeVisible();
    await expect(page.getByTestId('access-tokens-admin-scoped-row')).toHaveCount(30);
    await expect(page.getByTestId('access-tokens-apps')).toBeVisible();
    await expect(page.getByTestId('access-tokens-error')).toHaveCount(0);

    // 再読み込みに失敗しても、読み込み済みの表は残して警告を重ねる。
    await page.route('**/api/admin/access-tokens/apps', (route) => route.fulfill({ status: 500, json: { error: { message: 'pw failure', code: 'INTERNAL_ERROR', id: '5d37dbcb-891e-41ca-a3d6-e690c97775ac' } } }));
    await page.getByTestId('access-tokens-reload').click();
    await expect(page.getByTestId('access-tokens-error')).toBeVisible();
    await expect(page.getByTestId('access-tokens-apps')).toBeVisible();
    await expect(page.getByTestId('access-tokens-admin-scoped-row')).toHaveCount(30);
  });
});
