/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 自分のノートの「...」のメニューの「Edit」で投稿フォームを編集のモードで開き、
// 本文と CW を直して保存すると、notes/update に送り、表示中のノートがそのまま
// 新しい内容と「編集済み」の印に変わることを確かめる (#4321)。
//
// もう 1 件は、ほかの端末 (ここでは API) で編集したときに、開いている画面が
// stream の noteUpdated (type edited) を受けて描き直すことを確かめる。

import { expect, test } from '@playwright/test';
import { callApi } from '../../../fixtures/api';
import { randomUsername, signupUser } from '../../../fixtures/auth';
import { createNote, showNoteRaw } from '../../../fixtures/notes';
import { uiSigninAs } from '../../../fixtures/ui_auth';
import { clickButtonWithIcon, clickByTestId } from '../../../fixtures/ui_click';
import { clickDriveItem, distinctPNG, uploadPNG } from '../../../fixtures/ui_drive';
import {
  clickMenuItem,
  clickOnlyTestId,
  mousedownOnlyTestId,
  postTextValue,
  setFieldValue,
  setPostText,
  submitPostForm,
  waitForPostForm,
} from '../../../fixtures/ui_post_form';
import { coversRoutes, gotoRoute } from '../../../fixtures/ui_route';
import { recordStreamChannels } from '../../../fixtures/ui_timeline';

// 投票の欄 (MkPollEditor.vue) の根の要素。testid が無いので、本家のクラス名で引く
const POLL_EDITOR = '.zmdxowus';

function isNoteSubscription(frame: string, noteId: string): boolean {
  try {
    const msg = JSON.parse(frame) as { type?: string; body?: { id?: string } };
    return msg.type === 'sr' && msg.body?.id === noteId;
  } catch {
    return false;
  }
}

test.describe('UI: note edit', () => {
  test.setTimeout(90_000);

  test('Edit from the menu sends notes/update and redraws the note', coversRoutes('/notes/:noteId/:initialTab?'), async ({ page, baseURL, request }) => {
    const user = await signupUser(request, randomUsername('pwedit'));
    const text = `pw-edit-before-${Date.now()}`;
    const cw = `pw-edit-cw-${Date.now()}`;
    const note = await createNote(request, user.token, { text, cw, visibility: 'home' });
    await uiSigninAs(page, request, baseURL!, user);

    await gotoRoute(page, baseURL!, `/notes/${note.id}`);
    await expect(page.getByText(cw, { exact: true })).toBeVisible({ timeout: 20_000 });
    await expect(page.getByTestId('note-edited')).toHaveCount(0);
    await mousedownOnlyTestId(page, 'note-menu');
    await clickMenuItem(page, 'Edit');

    // 今の本文と CW から始まり、公開範囲は変えられない
    await waitForPostForm(page);
    await expect(page.getByTestId('post-form-editing')).toBeVisible();
    expect(await postTextValue(page)).toBe(text);
    await expect(page.getByTestId('post-form-cw')).toHaveValue(cw);
    await expect(page.getByTestId('post-form-visibility')).toBeDisabled();
    await expect(page.getByTestId('post-form-poll')).toHaveCount(0);

    const newText = `pw-edit-after-${Date.now()}`;
    const newCw = `pw-edit-cw2-${Date.now()}`;
    await setPostText(page, newText);
    await setFieldValue(page, 'post-form-cw', newCw);
    const sent = await submitPostForm(page, 'notes/update');
    expect(sent).toMatchObject({ noteId: note.id, text: newText, cw: newCw, fileIds: [] });

    // 読み込み直さずに、表示中のノートが新しい内容になる
    await expect(page.getByText(newCw, { exact: true })).toBeVisible({ timeout: 15_000 });
    await expect(page.getByText(cw, { exact: true })).toHaveCount(0);
    await expect(page.getByTestId('note-edited')).toBeVisible();

    const shown = await (await showNoteRaw(request, user.token, note.id)).json();
    expect(shown).toMatchObject({ text: newText, cw: newCw, visibility: 'home' });
    expect(typeof shown.updatedAt).toBe('string');
  });

  test('Editing neither reads nor overwrites the post form draft, and adds no hashtags', coversRoutes('/notes/:noteId/:initialTab?'), async ({ page, baseURL, request }) => {
    const user = await signupUser(request, randomUsername('pweditdr'));
    const text = `pw-edit-draft-note-${Date.now()}`;
    const note = await createNote(request, user.token, { text });
    await uiSigninAs(page, request, baseURL!, user);
    await gotoRoute(page, baseURL!, `/notes/${note.id}`);
    await expect(page.getByText(text, { exact: true })).toBeVisible({ timeout: 20_000 });

    // 通常の投稿フォームで、投票付きの書きかけを残し、ハッシュタグを付ける設定にしてから閉じる。
    // 編集のフォームも同じ下書きの鍵 (note:<自分>) を使う。本文などは編集の対象で上書きされるが、
    // 投票は上書きされないので、下書きを読み込むと投票の欄が出る
    const draft = `pw-edit-draft-${Date.now()}`;
    await clickByTestId(page, 'open-post-form');
    await waitForPostForm(page);
    await setPostText(page, draft);
    await clickByTestId(page, 'post-form-poll');
    await expect(page.locator(POLL_EDITOR)).toHaveCount(1);
    await clickButtonWithIcon(page, 'i.ti-hash');
    await page.getByPlaceholder('Hashtags').fill('pwedittag');
    await clickByTestId(page, 'post-form-cancel');
    await expect(page.getByTestId('post-form-text')).toHaveCount(0);

    await mousedownOnlyTestId(page, 'note-menu');
    await clickMenuItem(page, 'Edit');
    await waitForPostForm(page);
    expect(await postTextValue(page)).toBe(text);
    await expect(page.locator(POLL_EDITOR)).toHaveCount(0);
    await expect(page.getByPlaceholder('Hashtags')).toBeHidden();

    const newText = `${text}-edited`;
    await setPostText(page, newText);
    const sent = await submitPostForm(page, 'notes/update');
    expect(sent.text).toBe(newText);
    await expect(page.getByTestId('post-form-text')).toHaveCount(0);

    // 書きかけは編集の前のまま残る
    await clickByTestId(page, 'open-post-form');
    await waitForPostForm(page);
    expect(await postTextValue(page)).toBe(draft);
  });

  test('A poll note can lose its text, and closing with changes asks first', coversRoutes('/notes/:noteId/:initialTab?'), async ({ page, baseURL, request }) => {
    const user = await signupUser(request, randomUsername('pweditpl'));
    const text = `pw-edit-poll-${Date.now()}`;
    const resp = await callApi(request, 'notes/create', { i: user.token, text, poll: { choices: ['pw-a', 'pw-b'] } });
    expect(resp.status(), await resp.text()).toBe(200);
    const noteId = (await resp.json()).createdNote.id as string;
    await uiSigninAs(page, request, baseURL!, user);
    await gotoRoute(page, baseURL!, `/notes/${noteId}`);
    await expect(page.getByText(text, { exact: true })).toBeVisible({ timeout: 20_000 });

    await mousedownOnlyTestId(page, 'note-menu');
    await clickMenuItem(page, 'Edit');
    await waitForPostForm(page);
    await setPostText(page, '');

    // 変えたまま閉じようとすると確かめ、やめればフォームが残る
    await clickByTestId(page, 'post-form-cancel');
    await clickByTestId(page, 'modal-dialog-cancel');
    await expect(page.getByTestId('post-form-text')).toHaveCount(1);

    // 投票が残るので、本文を空にしても保存できる
    const sent = await submitPostForm(page, 'notes/update');
    expect(sent).toMatchObject({ noteId, text: null });
    const shown = await (await showNoteRaw(request, user.token, noteId)).json();
    expect(shown.text).toBeNull();
    expect(shown.poll.choices.map((c: { text: string }) => c.text)).toEqual(['pw-a', 'pw-b']);
  });

  test('A file attached from the drive counts as an unsaved edit and is saved', coversRoutes('/notes/:noteId/:initialTab?'), async ({ page, baseURL, request }) => {
    const user = await signupUser(request, randomUsername('pweditfl'));
    const text = `pw-edit-file-${Date.now()}`;
    const note = await createNote(request, user.token, { text });
    const target = await uploadPNG(request, baseURL!, user.token, `pw-edit-file-${Date.now()}.png`, distinctPNG());
    await uiSigninAs(page, request, baseURL!, user);
    await gotoRoute(page, baseURL!, `/notes/${note.id}`);
    await expect(page.getByText(text, { exact: true })).toBeVisible({ timeout: 20_000 });

    await mousedownOnlyTestId(page, 'note-menu');
    await clickMenuItem(page, 'Edit');
    await waitForPostForm(page);
    await clickOnlyTestId(page, 'post-form-attach-drive');
    await clickDriveItem(page, 'drive-file', target.name);
    await clickOnlyTestId(page, 'modal-window-ok');

    // 本文は変えていなくても、添付を足したので閉じる前に確かめる
    await clickByTestId(page, 'post-form-cancel');
    await clickByTestId(page, 'modal-dialog-cancel');
    await expect(page.getByTestId('post-form-text')).toHaveCount(1);

    const sent = await submitPostForm(page, 'notes/update');
    expect(sent).toMatchObject({ noteId: note.id, text, fileIds: [target.id] });
    const shown = await (await showNoteRaw(request, user.token, note.id)).json();
    expect(shown.fileIds).toEqual([target.id]);
  });

  test('An open note follows an edit made elsewhere', coversRoutes('/notes/:noteId/:initialTab?'), async ({ page, baseURL, request }) => {
    const user = await signupUser(request, randomUsername('pweditst'));
    const text = `pw-edit-stream-before-${Date.now()}`;
    const note = await createNote(request, user.token, { text });
    await uiSigninAs(page, request, baseURL!, user);

    // 画面が stream に購読を送ってから編集する。先に編集すると、取り直しではなく最初の読み込みで新しい本文が出てしまう
    const stream = recordStreamChannels(page);
    await gotoRoute(page, baseURL!, `/notes/${note.id}`);
    await expect(page.getByText(text, { exact: true })).toBeVisible({ timeout: 20_000 });
    await expect.poll(() => stream.sent.some((f) => isNoteSubscription(f, note.id)), {
      message: 'ノートの購読 (sr) を送らない',
      timeout: 20_000,
    }).toBe(true);

    const newText = `pw-edit-stream-after-${Date.now()}`;
    const resp = await callApi(request, 'notes/update', { i: user.token, noteId: note.id, text: newText });
    expect(resp.status(), await resp.text()).toBe(200);

    await expect(page.getByText(newText, { exact: true })).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId('note-edited')).toBeVisible();
  });
});
