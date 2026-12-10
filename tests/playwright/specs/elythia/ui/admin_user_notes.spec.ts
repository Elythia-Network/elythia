/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 管理画面の利用者のページの「投稿」タブ (#3424) を画面で通す。利用者が root をブロックして
// 公開の投稿をする。root は利用者のページでタブを開き、押すまで一覧を取らないこと、押すと
// ブロックされていても公開の投稿が出て、フォロワー限定の投稿が出ないことを見る。

import { randomUUID } from 'node:crypto';
import { expect, test } from '@playwright/test';
import { expectApiOk, rootFixture, signinAdmin } from '../../../fixtures/admin_table';
import { randomUsername, signupUser } from '../../../fixtures/auth';
import { isTsBackend } from '../../../fixtures/backend';
import { coversRoutes, gotoRoute } from '../../../fixtures/ui_route';

test.describe('admin: the notes tab of a user', () => {
  test.skip(isTsBackend, 'この調査の口は Elythia だけにある');
  test.setTimeout(90_000);

  test('lists the public notes of a user who blocks the moderator', coversRoutes('/admin/user/:userId'), async ({ page, baseURL, request }) => {
    const root = rootFixture();
    const user = await signupUser(request, randomUsername('pwadmnotes'));
    await expectApiOk(request, 'blocking/create', { i: user.token, userId: root.id });
    const publicText = `pw-admin-notes-public-${randomUUID().slice(0, 8)}`;
    const followersText = `pw-admin-notes-followers-${randomUUID().slice(0, 8)}`;
    await expectApiOk(request, 'notes/create', { i: user.token, text: publicText, visibility: 'public' });
    await expectApiOk(request, 'notes/create', { i: user.token, text: followersText, visibility: 'followers' });

    await signinAdmin(page, baseURL!, root);
    let fetched = 0;
    page.on('request', (r) => {
      if (new URL(r.url()).pathname === '/api/admin/show-user-notes') fetched++;
    });
    await gotoRoute(page, baseURL!, `/admin/user/${user.id}`);
    await page.getByTestId('admin-user-tab-notes').click();
    const run = page.getByTestId('admin-user-notes-run');
    await expect(run).toBeVisible();
    expect(fetched, 'タブを開いただけで一覧を取っている (ログに残ってしまう)').toBe(0);

    const listed = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/admin/show-user-notes', { timeout: 15_000 });
    await run.click();
    expect((await listed).ok(), 'admin/show-user-notes が失敗した').toBe(true);
    const list = page.getByTestId('admin-user-notes-list');
    await expect(list.getByText(publicText)).toBeVisible();
    await expect(list.getByText(followersText)).toHaveCount(0);
  });
});
