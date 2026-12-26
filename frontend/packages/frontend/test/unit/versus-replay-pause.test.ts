/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 対戦のリプレイの画面を離れている間は、再生も描画も進めない (#4586)。

import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { cleanup, render } from '@testing-library/vue';
import { defineComponent, h, KeepAlive, nextTick, ref } from 'vue';

const mocks = vi.hoisted(() => ({
	api: vi.fn(),
	advanceTo: vi.fn(() => true),
	/** Loops started and not stopped, per renderer. */
	loops: [] as { count: number }[],
}));

vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi: mocks.api }));
vi.mock('matter-js', () => ({
	Render: {
		create: () => {
			const renderer = { count: 0 };
			mocks.loops.push(renderer);
			return renderer;
		},
		lookAt: () => {},
		run: (r: { count: number }) => { r.count++; },
		stop: (r: { count: number }) => { r.count--; },
	},
}));
vi.mock('misskey-bubble-game', () => ({
	DropAndFusionGame: class {
		static VERSION = 1;
		static deserializeLogs = (logs: unknown) => logs;
		on() {}
		start() {}
		dispose() {}
	},
	parseGameMode: () => ({ base: 'normal', physics: 'default' }),
}));
vi.mock('@/utility/drop-and-fusion-replay.js', () => ({ createReplayCursor: () => ({ advanceTo: mocks.advanceTo }) }));

import XReplay from '@/pages/drop-and-fusion.versus.replay.vue';

const record = {
	id: 'm1', gameMode: 'normal', seed: 's', winnerId: null, startedAt: '2026-12-26T00:00:00.000Z', endedAt: null,
	user1Id: 'a', user2Id: 'b', user1: null, user2: null,
	user1Result: { frame: 100000, gameVersion: 1, score: 1 }, user2Result: { frame: 100000, gameVersion: 1, score: 1 },
	user1Logs: [[1]], user2Logs: [[1]],
};
const running = () => mocks.loops.map(x => x.count);

function mountPage() {
	const shown = ref(true);
	render(defineComponent({
		setup: () => () => h(KeepAlive, null, { default: () => shown.value ? h(XReplay, { matchId: 'm1' }) : h('i') }),
	}), { global: { stubs: { MkTime: true, MkLoading: true, MkResult: true, MkButton: true, MkNumber: true, MkInfo: true } } });
	return shown;
}

beforeEach(() => {
	vi.useFakeTimers();
	mocks.api.mockReset();
	mocks.advanceTo.mockClear();
	mocks.loops.length = 0;
});
afterEach(() => {
	cleanup();
	vi.useRealTimers();
});

test('stops both boards while the page is hidden, and goes on from the same frame', async () => {
	mocks.api.mockResolvedValue(record);
	const shown = mountPage();
	await vi.advanceTimersByTimeAsync(200);
	// 最初に出たときに 2 重に回さない
	expect(running()).toEqual([1, 1]);
	const before = mocks.advanceTo.mock.calls.length;
	expect(before).toBeGreaterThan(0);
	const frame = () => (mocks.advanceTo.mock.lastCall as unknown as [number])[0];
	const last = frame();

	shown.value = false;
	await nextTick();
	await vi.advanceTimersByTimeAsync(1000);
	expect(mocks.advanceTo).toHaveBeenCalledTimes(before);
	expect(running()).toEqual([0, 0]);

	shown.value = true;
	await nextTick();
	await vi.advanceTimersByTimeAsync(20);
	expect(running()).toEqual([1, 1]);
	expect(frame()).toBeGreaterThan(last);
	expect(frame()).toBeLessThan(last + 5);
});

test('does not start when the record arrives after leaving the page', async () => {
	let resolve = (_: unknown) => {};
	mocks.api.mockReturnValue(new Promise(r => { resolve = r; }));
	const shown = mountPage();
	await nextTick();
	shown.value = false;
	await nextTick();
	resolve(record);
	await vi.advanceTimersByTimeAsync(500);
	expect(mocks.advanceTo).not.toHaveBeenCalled();
	expect(running().every(count => count === 0)).toBe(true);

	shown.value = true;
	await nextTick();
	await vi.advanceTimersByTimeAsync(100);
	expect(running()).toEqual([1, 1]);
	expect(mocks.advanceTo).toHaveBeenCalled();
});
