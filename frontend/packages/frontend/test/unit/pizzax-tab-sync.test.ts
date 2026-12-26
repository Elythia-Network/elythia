/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, expect, test, vi } from 'vitest';

const { store } = vi.hoisted(() => ({ store: new Map<string, unknown>() }));

vi.mock('@/i.js', () => ({ $i: { id: 'me', token: 'token' } }));
vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi: vi.fn(async () => ({})) }));
// store.ts が Pizzax を使うので、循環を切る
vi.mock('@/store.js', () => ({ store: { ready: Promise.resolve() } }));
vi.mock('@/stream.js', () => ({ useStream: () => ({ useChannel: () => ({ on: () => {} }) }) }));
vi.mock('@/utility/idb-proxy.js', () => ({
	get: async (key: string) => store.get(key),
	set: async (key: string, value: unknown) => { store.set(key, value); },
	del: async (key: string) => { store.delete(key); },
}));

class FakeChannel extends EventTarget {
	static last: FakeChannel;
	constructor() {
		super();
		FakeChannel.last = this;
	}
	postMessage() {}
	receive(data: object) { this.dispatchEvent(new MessageEvent('message', { data })); }
}

afterEach(() => vi.unstubAllGlobals());

// 別のタブで変えた値は、同じアカウントのタブにだけ届く
test('a deviceAccount value reaches the tabs of the same account only', async () => {
	vi.stubGlobal('BroadcastChannel', FakeChannel);
	const { Pizzax } = await import('@/lib/pizzax.js');
	const pizzax = new Pizzax('test', {
		draft: { where: 'deviceAccount', default: 'initial' as string },
		width: { where: 'device', default: 1 as number },
		perTab: { where: 'deviceAccount', default: 'initial' as string, syncTabs: false },
	});
	await pizzax.ready;

	FakeChannel.last.receive({ where: 'deviceAccount', key: 'draft', value: 'theirs', userId: 'other' });
	expect(pizzax.s.draft).toBe('initial');
	FakeChannel.last.receive({ where: 'deviceAccount', key: 'draft', value: 'mine', userId: 'me' });
	expect(pizzax.s.draft).toBe('mine');
	expect(pizzax.r.draft.value).toBe('mine');
	FakeChannel.last.receive({ where: 'device', key: 'width', value: 2 });
	expect(pizzax.s.width).toBe(2);
	FakeChannel.last.receive({ where: 'deviceAccount', key: 'perTab', value: 'mine', userId: 'me' });
	expect(pizzax.s.perTab).toBe('initial');
	expect(pizzax.r.perTab.value).toBe('initial');
});

// ほかのタブの切り替えで、読んでいるタイムラインが作り直されないように
test('the selected timeline stays per tab', async () => {
	const { store: baseStore } = await vi.importActual<typeof import('@/store.js')>('@/store.js');
	expect(baseStore.def.tl.syncTabs).toBe(false);
});
