/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 「削除して編集」で開いた投稿フォームは、投稿せずに閉じようとすると確かめる
// ことを確かめる (#4471)。元のノートの削除はフォームを開くのと同時に送られ、何も変えずに
// 閉じると下書きにも残らない。普通の投稿フォームは、今までどおり確かめずに閉じる。

import { expect, test } from '@playwright/test';
import { randomUsername, signupUser } from '../../../fixtures/auth';
import { createNote } from '../../../fixtures/notes';
import { uiSigninAs } from '../../../fixtures/ui_auth';
import { clickByTestId } from '../../../fixtures/ui_click';
import {
  clickMenuItem,
  clickOnlyTestId,
  mousedownOnlyTestId,
  openPostForm,
  postTextValue,
  setPostText,
  waitForPostForm,
} from '../../../fixtures/ui_post_form';
import { coversRoutes, gotoRoute } from '../../../fixtures/ui_route';

const DISCARD = 'The original note has been deleted.';

// 確認のダイアログのボタンは clickOnlyTestId で押す。直前に閉じたダイアログ (削除の確認
// や、やめた確認) が DOM に残っている間は同じ testid が 2 つあり、clickByTestId は先頭の
// 古いほうを押してしまう。

test.describe('UI: delete and edit', () => {
  test.setTimeout(90_000);

  test('Closing the form opened by delete and edit asks first', coversRoutes('/notes/:noteId/:initialTab?'), async ({ page, baseURL, request }) => {
    const user = await signupUser(request, randomUsername('pwdeledit'));
    const text = `pw-deledit-${Date.now()}`;
    const note = await createNote(request, user.token, { text });
    await uiSigninAs(page, request, baseURL!, user);

    await gotoRoute(page, baseURL!, `/notes/${note.id}`);
    await expect(page.getByText(text, { exact: true })).toBeVisible({ timeout: 20_000 });
    await mousedownOnlyTestId(page, 'note-menu');
    await clickMenuItem(page, 'Delete and edit');
    await clickOnlyTestId(page, 'modal-dialog-ok');
    await waitForPostForm(page);
    expect(await postTextValue(page)).toBe(text);

    // 閉じるボタンでも Esc でも確かめ、やめればフォームと内容が残る
    await clickByTestId(page, 'post-form-cancel');
    await expect(page.getByText(DISCARD)).toBeVisible();
    await clickOnlyTestId(page, 'modal-dialog-cancel');
    await expect(page.getByText(DISCARD)).toHaveCount(0);
    await page.getByTestId('post-form-text').press('Escape');
    await expect(page.getByText(DISCARD)).toBeVisible();
    await clickOnlyTestId(page, 'modal-dialog-cancel');
    expect(await postTextValue(page)).toBe(text);

    // 承知すれば閉じる
    await clickByTestId(page, 'post-form-cancel');
    await clickOnlyTestId(page, 'modal-dialog-ok');
    await expect(page.getByTestId('post-form-text')).toHaveCount(0);
  });

  test('Closing an ordinary post form does not ask', coversRoutes('/'), async ({ page, baseURL, request }) => {
    const user = await signupUser(request, randomUsername('pwdeleditn'));
    await uiSigninAs(page, request, baseURL!, user);

    await openPostForm(page);
    await setPostText(page, `pw-deledit-plain-${Date.now()}`);
    await clickByTestId(page, 'post-form-cancel');
    await expect(page.getByTestId('post-form-text')).toHaveCount(0);
    await expect(page.getByTestId('modal-dialog-ok')).toHaveCount(0);
  });
});
