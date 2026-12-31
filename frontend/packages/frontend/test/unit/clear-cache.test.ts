/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { cleanup, render, waitFor } from '@testing-library/vue';
import { defineComponent, h } from 'vue';

const m = vi.hoisted(() => ({ api: vi.fn(), reload: vi.fn() }));
vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi: m.api, misskeyApiGet: m.api }));
vi.mock('@/utility/unison-reload.js', () => ({ unisonReload: m.reload }));
vi.mock('@/i.js', () => ({ $i: null, iAmModerator: false, iAmAdmin: false }));

import { clearCache } from '@/utility/clear-cache.js';
import { popups } from '@/os.js';
import { miLocalStorage } from '@/local-storage.js';
import MkDialog from '@/components/MkDialog.vue';
import MkWaitingDialog from '@/components/MkWaitingDialog.vue';

// ui/_common_/common.vue と同じ形で popups を描く。待機の表示が閉じ切ると inert が外れる
const Popups = defineComponent({
	render: () => popups.value.map(p => h(p.component, { key: p.id, ...p.props, ...Object.fromEntries(
		Object.entries(p.events).map(([k, v]) => [`on${k[0].toUpperCase()}${k.slice(1)}`, v]),
	) })),
});

beforeEach(() => {
	m.api.mockReset();
	m.reload.mockReset();
	popups.value = [];
	render(Popups, { global: { stubs: { transition: false, MkLoading: true, MkEllipsis: true, Mfm: true }, directives: { hotkey: {} } } });
});
afterEach(() => {
	cleanup();
	window.document.body.removeAttribute('inert');
});

function answer(broken: string | null) {
	m.api.mockImplementation(async (endpoint: string) => {
		// 実際の通信と同じく、待機の表示が描かれてから返す
		await new Promise(r => window.setTimeout(r, 20));
		if (endpoint === broken) throw { code: 'INTERNAL_ERROR', id: 'x', message: 'x' };
		return endpoint === 'emojis' ? { emojis: [] } : {};
	});
}

test.each(['meta', 'emojis'])('releases the page and shows an error when %s fails', async (endpoint) => {
	vi.spyOn(console, 'error').mockImplementation(() => {});
	miLocalStorage.setItem('instance', '{"name":"kept"}');
	answer(endpoint);
	const cleared = clearCache();
	expect(window.document.body.hasAttribute('inert')).toBe(true);

	await waitFor(() => expect(popups.value.map(p => p.component === MkDialog)).toEqual([true]));
	expect(popups.value[0].props.type).toBe('error');
	// 次の読み込みで使うサーバーの情報は、失敗しても無くさない
	expect(miLocalStorage.getItem('instance')).not.toBeNull();
	expect(window.document.body.hasAttribute('inert')).toBe(false);

	// 閉じた後も読み込み直さない
	popups.value[0].events.done({ canceled: false, result: true });
	await cleared;
	expect(m.reload).not.toHaveBeenCalled();
});

test.each([null, 'clear-browser-cache'])('reloads the page when the data was fetched again (failed: %s)', async (endpoint) => {
	answer(endpoint);
	await clearCache();
	expect(m.reload).toHaveBeenCalledTimes(1);
	// 読み込み直すまで待機の表示を残す
	expect(popups.value.map(p => p.component === MkWaitingDialog)).toEqual([true]);
});
