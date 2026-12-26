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

test('events in a row are written once, with the last list', () => {
	for (const name of ['a', 'b', 'c']) addCustomEmoji(emoji(name));
	updateCustomEmojis([emoji('b')]);
	removeCustomEmojis([emoji('a')]);
	expect(saved()).toEqual([]);
	vi.advanceTimersByTime(1000);
	expect(saved()).toEqual([['c', 'b']]);

	addCustomEmoji(emoji('d'));
	vi.advanceTimersByTime(1000);
	expect(saved()).toEqual([['c', 'b'], ['d', 'c', 'b']]);
});

test('a pending list is written when the page is hidden', () => {
	const visibility = vi.spyOn(window.document, 'visibilityState', 'get').mockReturnValue('hidden');
	window.document.dispatchEvent(new Event('visibilitychange'));
	expect(saved()).toEqual([]);
	addCustomEmoji(emoji('a'));
	window.document.dispatchEvent(new Event('visibilitychange'));
	expect(saved()).toEqual([['a']]);
	visibility.mockRestore();
	vi.advanceTimersByTime(5000);
	expect(saved()).toHaveLength(1);
});

test('a fetched list is written at once and replaces the pending write', async () => {
	addCustomEmoji(emoji('old'));
	api.misskeyApi.mockResolvedValue({ emojis: [emoji('new')] });
	await fetchCustomEmojis(true);
	expect(saved()).toEqual([['new']]);
	vi.advanceTimersByTime(5000);
	expect(saved()).toHaveLength(1);
});
