/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 一覧が遠い項目を外して戻しても、フォローの状態を引き直さない (#4586)。

import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { cleanup, render } from '@testing-library/vue';
import { defineComponent, h, nextTick, provide, ref } from 'vue';
import type * as Elythia from 'elythia-js';

const mocks = vi.hoisted(() => ({
	api: vi.fn(async (): Promise<unknown> => ({})),
	listeners: new Map<string, Set<(user: unknown) => void>>(),
}));

vi.mock('@/i.js', async (importOriginal) => ({ ...await importOriginal<typeof import('@/i.js')>(), $i: { id: 'me', policies: {} } }));
vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi: mocks.api }));
vi.mock('@/stream.js', () => ({
	useStream: () => ({
		useChannel: () => {
			const own: [string, (user: unknown) => void][] = [];
			return {
				on(event: string, listener: (user: unknown) => void) {
					if (!mocks.listeners.has(event)) mocks.listeners.set(event, new Set());
					mocks.listeners.get(event)!.add(listener);
					own.push([event, listener]);
				},
				dispose() {
					for (const [event, listener] of own) mocks.listeners.get(event)!.delete(listener);
				},
			};
		},
	}),
}));

import MkFollowButton from '@/components/MkFollowButton.vue';
import { ITEM_DISPOSE, ITEM_STATE } from '@/utility/far-items.js';

const user = { id: 'u1', username: 'alice', host: null } as unknown as Elythia.entities.UserDetailed;
const listenerCount = () => [...mocks.listeners.values()].reduce((n, set) => n + set.size, 0);
const flush = async () => { await Promise.resolve(); await nextTick(); await nextTick(); };

function mountItem(kept: boolean) {
	const shown = ref(true);
	const disposers: (() => void)[] = [];
	const result = render(defineComponent({
		setup() {
			if (kept) {
				provide(ITEM_STATE, new Map());
				provide(ITEM_DISPOSE, (dispose) => disposers.push(dispose));
			}
			return () => shown.value ? h(MkFollowButton, { user, full: true }) : h('i');
		},
	}), { global: { stubs: { MkLoading: true } } });
	return {
		...result,
		/** Unmounts the content, and mounts it again. */
		async remount(whileAway?: () => void) {
			shown.value = false;
			await flush();
			whileAway?.();
			shown.value = true;
			await flush();
		},
		disposeItem: () => { for (const dispose of disposers) dispose(); },
		icon: () => result.container.querySelector('button i')?.className,
	};
}

beforeEach(() => {
	mocks.api.mockReset();
	mocks.listeners.clear();
});
afterEach(cleanup);

describe('MkFollowButton in a list that unmounts far items', () => {
	test('asks for the relationship once, and follows changes made while unmounted', async () => {
		mocks.api.mockResolvedValue({ ...user, isFollowing: true, hasPendingFollowRequestFromYou: false, isLocked: false });
		const item = mountItem(true);
		await flush();
		expect(item.icon()).toBe('ti ti-minus');

		await item.remount();
		expect(item.icon()).toBe('ti ti-minus');
		await item.remount(() => {
			for (const listener of mocks.listeners.get('unfollow')!) listener({ ...user, isFollowing: false, hasPendingFollowRequestFromYou: false, isLocked: false });
		});
		expect(item.icon()).toBe('ti ti-plus');
		expect(mocks.api).toHaveBeenCalledTimes(1);
		expect(listenerCount()).toBe(2);

		item.disposeItem();
		expect(listenerCount()).toBe(0);
	});

	test('asks again after a failure', async () => {
		mocks.api.mockRejectedValueOnce(new Error('offline'));
		const item = mountItem(true);
		await flush();
		mocks.api.mockResolvedValue({ ...user, isFollowing: true, hasPendingFollowRequestFromYou: false, isLocked: false });
		await item.remount();
		expect(item.icon()).toBe('ti ti-minus');
		await item.remount();
		expect(mocks.api).toHaveBeenCalledTimes(2);
	});

	test('does not ask again for a user that is gone', async () => {
		mocks.api.mockRejectedValue({ code: 'NO_SUCH_USER' });
		const item = mountItem(true);
		await flush();
		await item.remount();
		expect(mocks.api).toHaveBeenCalledTimes(1);
	});

	test('outside such a list the button stops listening when it goes away', async () => {
		mocks.api.mockResolvedValue({ ...user, isFollowing: true });
		const item = mountItem(false);
		await flush();
		expect(listenerCount()).toBe(2);
		item.unmount();
		expect(listenerCount()).toBe(0);
	});
});
