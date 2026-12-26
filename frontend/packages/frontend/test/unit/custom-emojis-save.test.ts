/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 絵文字のイベントが続けて届いても、一覧の全体を 1 件ごとに書き直さない (#4586)。

import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import type * as Elythia from 'elythia-js';

const idb = vi.hoisted(() => ({ get: vi.fn(async () => []), set: vi.fn() }));
vi.mock('@/utility/idb-proxy.js', () => idb);
const api = vi.hoisted(() => ({ misskeyApi: vi.fn(), misskeyApiGet: vi.fn() }));
vi.mock('@/utility/misskey-api.js', () => api);

import { addCustomEmoji, customEmojis, fetchCustomEmojis, removeCustomEmojis, updateCustomEmojis } from '@/custom-emojis.js';

const emoji = (name: string): Elythia.entities.EmojiSimple => ({ name, url: `/${name}.png`, category: null, aliases: [] });
const saved = () => idb.set.mock.calls.filter(([key]) => key === 'emojis').map(([, value]) => (value as { name: string }[]).map(x => x.name));

beforeEach(() => {
	vi.useFakeTimers();
	customEmojis.value = [];
	idb.set.mockClear();
});
afterEach(() => {
	vi.runAllTimers();
	vi.useRealTimers();
	vi.restoreAllMocks();
});

test('events in a row are written at once and then once more, with the last list', () => {
	for (const name of ['a', 'b', 'c']) addCustomEmoji(emoji(name));
	updateCustomEmojis([emoji('b')]);
	removeCustomEmojis([emoji('a')]);
	// 最初の 1 件は待たずに書く。待つ間にページを読み込み直すと、追加した絵文字が消えるため
	expect(saved()).toEqual([['a']]);
	vi.advanceTimersByTime(1000);
	expect(saved()).toEqual([['a'], ['c', 'b']]);
	vi.advanceTimersByTime(5000);
	expect(saved()).toHaveLength(2);

	addCustomEmoji(emoji('d'));
	expect(saved()).toEqual([['a'], ['c', 'b'], ['d', 'c', 'b']]);
});

test('events that keep coming are written once per interval', () => {
	for (let i = 0; i < 30; i++) {
		addCustomEmoji(emoji(`e${i}`));
		vi.advanceTimersByTime(100);
	}
	expect(saved()).toHaveLength(4);
	expect(saved().at(-1)).toHaveLength(30);
});

test('a pending list is written when the page is hidden', () => {
	const visibility = vi.spyOn(window.document, 'visibilityState', 'get').mockReturnValue('hidden');
	addCustomEmoji(emoji('a'));
	window.document.dispatchEvent(new Event('visibilitychange'));
	expect(saved()).toEqual([['a']]);
	addCustomEmoji(emoji('b'));
	window.document.dispatchEvent(new Event('visibilitychange'));
	expect(saved()).toEqual([['a'], ['b', 'a']]);
	visibility.mockRestore();
	vi.advanceTimersByTime(5000);
	expect(saved()).toHaveLength(2);
});

test('a fetched list is written at once and replaces the pending write', async () => {
	addCustomEmoji(emoji('old'));
	addCustomEmoji(emoji('old2'));
	api.misskeyApi.mockResolvedValue({ emojis: [emoji('new')] });
	await fetchCustomEmojis(true);
	expect(saved()).toEqual([['old'], ['new']]);
	vi.advanceTimersByTime(5000);
	expect(saved()).toHaveLength(2);
});
