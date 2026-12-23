/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// アンテナの受信元の「Notes from followed users」(home) と「Notes from a specified list of users」(list) を
// 画面で選んで保存できること (#4521)。本家は 2 つを性能のために画面から外しているが、Elythia は
// キーワードの判定を先に行うので戻した。保存した後、対象の人のノートだけが流れることも見る。

import { expect, type Page, test } from '@playwright/test';
import { fillInput, pickSelect } from '../../../fixtures/admin_table';
import { signinWithState } from '../../../fixtures/settings_table';
import { clickButtonContainingText } from '../../../fixtures/ui_click';
import { coversRoutes, gotoRoute } from '../../../fixtures/ui_route';
import { apiOk, follow, freshUser, postNote, runTag } from '../../../fixtures/ui_timeline';

/** The form field whose label is exactly `label`. */
function field(page: Page, label: string) {
  return page.locator(`xpath=//div[div[normalize-space()="${label}"]]`).first();
}

/** The MkSelect whose label is exactly `label` (its own root holds the label and the focusable box). */
function selectField(page: Page, label: string) {
  return page.locator(`xpath=//div[div[normalize-space()="${label}"] and *[@tabindex="0"]]`);
}

/** Fills the name and the keywords of the antenna editor and saves it. Returns the request body. */
async function saveAntenna(page: Page, name: string, keyword: string): Promise<Record<string, unknown>> {
  await fillInput(page.locator('input').first(), name);
  const keywords = field(page, 'Keywords to listen to').locator('textarea');
  await keywords.scrollIntoViewIfNeeded();
  await keywords.fill(keyword);
  const req = page.waitForRequest((r) => r.url().includes('/api/antennas/create'), { timeout: 15_000 });
  const resp = page.waitForResponse((r) => r.url().includes('/api/antennas/create'), { timeout: 15_000 });
  await clickButtonContainingText(page, 'Save');
  const body = (await req).postDataJSON() as Record<string, unknown>;
  expect((await resp).status(), 'antennas/create が 200 を返さない').toBe(200);
  return body;
}

test.describe('UI: antenna sources home and list (#4521)', () => {
  test.setTimeout(90_000);

  test('save an antenna for followed users and receive only their notes', coversRoutes('/my/antennas/create'), async ({ page, request, baseURL }) => {
    const me = await freshUser(request, 'pwanth');
    const followed = await freshUser(request, 'pwanthf');
    const stranger = await freshUser(request, 'pwanths');
    await follow(request, me, followed);
    const tag = runTag('pwanth');

    await signinWithState(page, request, baseURL!, me);
    await gotoRoute(page, baseURL!, '/my/antennas/create');
    await pickSelect(page, selectField(page, 'Antenna source'), 'Notes from followed users');
    const body = await saveAntenna(page, `pw-home-${tag}`, tag);
    expect(body.src).toBe('home');

    const [antenna] = (await apiOk(request, 'antennas/list', { i: me.token })) as { id: string; src: string }[];
    expect(antenna.src).toBe('home');
    const hit = await postNote(request, followed, `followed ${tag}`);
    await postNote(request, stranger, `stranger ${tag}`);
    await expect.poll(async () => ((await apiOk(request, 'antennas/notes', { i: me.token, antennaId: antenna.id })) as { id: string }[]).map((n) => n.id), {
      message: 'フォローしている人のノートだけが流れない',
      timeout: 15_000,
    }).toEqual([hit]);
  });

  test('save an antenna for a user list and receive only its members\' notes', coversRoutes('/my/antennas/create'), async ({ page, request, baseURL }) => {
    const me = await freshUser(request, 'pwantl');
    const member = await freshUser(request, 'pwantlm');
    const stranger = await freshUser(request, 'pwantls');
    const tag = runTag('pwantl');
    const list = await apiOk(request, 'users/lists/create', { i: me.token, name: `pw-list-${tag}` });
    await apiOk(request, 'users/lists/push', { i: me.token, listId: list.id, userId: member.id });

    await signinWithState(page, request, baseURL!, me);
    await gotoRoute(page, baseURL!, '/my/antennas/create');
    await pickSelect(page, selectField(page, 'Antenna source'), 'Notes from a specified list of users');
    // 受信元を list にすると、リストを選ぶ欄が出る
    await pickSelect(page, selectField(page, 'Lists'), `pw-list-${tag}`);
    const body = await saveAntenna(page, `pw-list-${tag}`, tag);
    expect(body.src).toBe('list');
    expect(body.userListId).toBe(list.id);

    const [antenna] = (await apiOk(request, 'antennas/list', { i: me.token })) as { id: string }[];
    const hit = await postNote(request, member, `member ${tag}`);
    await postNote(request, stranger, `stranger ${tag}`);
    await expect.poll(async () => ((await apiOk(request, 'antennas/notes', { i: me.token, antennaId: antenna.id })) as { id: string }[]).map((n) => n.id), {
      message: 'リストの人のノートだけが流れない',
      timeout: 15_000,
    }).toEqual([hit]);
  });

  test('open a list antenna for editing and see its list', coversRoutes('/my/antennas/:antennaId'), async ({ page, request, baseURL }) => {
    const me = await freshUser(request, 'pwante');
    const tag = runTag('pwante');
    const list = await apiOk(request, 'users/lists/create', { i: me.token, name: `pw-list-${tag}` });
    const antenna = await apiOk(request, 'antennas/create', {
      i: me.token,
      name: `pw-edit-${tag}`,
      src: 'list',
      userListId: list.id,
      keywords: [[tag]],
      excludeKeywords: [],
      users: [],
      caseSensitive: false,
      withReplies: false,
      withFile: false,
      localOnly: false,
    });

    await signinWithState(page, request, baseURL!, me);
    await gotoRoute(page, baseURL!, `/my/antennas/${antenna.id}`);
    // 編集で開いたときもリストを読むので、今のリストの名前が欄に出る
    await expect(selectField(page, 'Lists'), 'リストの欄に今のリストが出ない').toContainText(`pw-list-${tag}`, { timeout: 20_000 });
  });
});
