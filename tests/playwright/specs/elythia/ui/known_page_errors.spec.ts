/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 全ルートの表の spec が除く page error の判定 (#4635)。
//
// stack の自己署名の証明書による Service Worker の登録の失敗だけを除き、sw.js が別の理由で
// 読めないときは落とす。証明書のエラーが理由の無い文言で出るのはまれで、狙って起こせない
// ので、その組み合わせは判定の関数で確かめる。

import type { EventEmitter } from 'node:events';
import { expect, test } from '@playwright/test';
import { collectPageErrors, isKnownPageError, waitForMountedPage } from '../../../fixtures/route_check';

const REGISTER = 'Failed to register a ServiceWorker for scope (\'https://mkgo.local/\') with script (\'https://mkgo.local/sw.js\'): ';
const CERT = `${REGISTER}An SSL certificate error occurred when fetching the script.`;
const UNKNOWN = `${REGISTER}An unknown error occurred when fetching the script.`;

test.describe('UI: known page errors', () => {
  for (const [name, message, swFailure, known] of [
    ['the certificate error', CERT, undefined, true],
    ['the certificate error in the other wording', UNKNOWN, 'net::ERR_CERT_AUTHORITY_INVALID', true],
    ['another failure of sw.js', UNKNOWN, 'net::ERR_CONNECTION_REFUSED', false],
    ['no failure of sw.js seen', UNKNOWN, undefined, false],
    ['another error after the certificate error', 'x is not defined', 'net::ERR_CERT_AUTHORITY_INVALID', false],
  ] as const) {
    test(`${name} is ${known ? 'known' : 'not known'}`, () => {
      expect(isKnownPageError(message, swFailure)).toBe(known);
    });
  }

  test('sw.js that fails for another reason is reported', async ({ page, context, baseURL }) => {
    await context.route('**/sw.js', (route) => route.abort('failed'));
    // 取得の失敗が context のイベントに出ること自体も見る。出なくなると、証明書のエラーを
    // 見分けられない
    const failed = context.waitForEvent('requestfailed', (r) => new URL(r.url()).pathname === '/sw.js');
    const errors = collectPageErrors(page);
    await page.goto(`${baseURL}/about`);
    await waitForMountedPage(page);
    await expect.poll(() => errors).toEqual([expect.stringMatching(/An unknown error occurred when fetching the script\.$/)]);
    expect((await failed).failure()?.errorText).toBe('net::ERR_FAILED');
  });

  test('sw.js that fails with a certificate error is not reported', async ({ page, context, baseURL }) => {
    // 取得の失敗を見る配線 (context のイベント) まで確かめる
    const errors = collectPageErrors(page);
    const failed = {
      url: () => `${baseURL}/sw.js`,
      failure: () => ({ errorText: 'net::ERR_CERT_AUTHORITY_INVALID' }),
    };
    // emit は型の宣言に無い
    const pageEvents = page as unknown as EventEmitter;
    (context as unknown as EventEmitter).emit('requestfailed', failed);
    pageEvents.emit('pageerror', new Error(UNKNOWN));
    expect(errors).toEqual([]);
    pageEvents.emit('pageerror', new Error('x is not defined'));
    expect(errors).toEqual(['x is not defined']);
  });
});
