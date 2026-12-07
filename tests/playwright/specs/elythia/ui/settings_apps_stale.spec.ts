/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// /settings/apps で、90 日以上使われていないトークンを目立たせる (#3065、Elythia 独自)。
// 一覧の応答を差し替えて、古いものにだけ印が付くことを見る。

import { readFileSync } from 'node:fs';
import { expect, test } from '@playwright/test';
import { isTsBackend } from '../../../fixtures/backend';
import { type RootFixture, uiSigninAsRoot } from '../../../fixtures/ui_auth';
import { coversRoutes } from '../../../fixtures/ui_route';

test.describe('UI: /settings/apps marks unused tokens', () => {
  test.skip(isTsBackend, '使われていないトークンの印は Elythia だけにある');

  test('only a token unused for 90 days or more is marked', coversRoutes('/settings/apps'), async ({ page, baseURL }) => {
    const root = JSON.parse(readFileSync('.auth/root.json', 'utf-8')) as RootFixture;
    const day = 24 * 60 * 60 * 1000;
    const iso = (msAgo: number) => new Date(Date.now() - msAgo).toISOString();
    await page.route('**/api/i/apps', (route) => route.fulfill({
      json: [
        { id: 'pwstale1', name: 'pw-recent', permission: ['read:account'], iconUrl: null, description: null, createdAt: iso(400 * day), lastUsedAt: iso(day) },
        { id: 'pwstale2', name: 'pw-stale', permission: ['read:account'], iconUrl: null, description: null, createdAt: iso(400 * day), lastUsedAt: iso(120 * day) },
      ],
    }));
    await uiSigninAsRoot(page, baseURL, root);
    await page.goto(`${baseURL}/settings/apps`, { waitUntil: 'domcontentloaded' });
    await expect(page.getByText('pw-recent').first()).toBeVisible({ timeout: 20_000 });
    await expect(page.getByTestId('app-token-stale')).toHaveCount(1);
    await expect(page.getByTestId('app-token-stale')).toContainText('No use recorded for 90 days or more');
    await expect(page.getByText('Up to Elythia 2.3.0', { exact: false })).toBeVisible();
  });
});
