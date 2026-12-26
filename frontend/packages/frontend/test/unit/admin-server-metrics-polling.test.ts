/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 管理画面のダッシュボードを離れている間は、サーバーの計測値を取りに行かない (#4586)。

import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { cleanup, render } from '@testing-library/vue';
import { defineComponent, h, KeepAlive, nextTick, ref } from 'vue';

const api = vi.hoisted(() => vi.fn());
vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi: api }));

import XOverview from '@/pages/admin/overview.mkgo.vue';

const metrics = {
	uptimeMs: 1000,
	go: { goroutines: 1, heapAllocBytes: 1, heapSysBytes: 1, heapObjects: 1, numGC: 1, gcCPUFraction: 0, gomaxprocs: 1, numCPU: 1, version: 'go' },
};

function mountPage() {
	const shown = ref(true);
	render(defineComponent({
		setup: () => () => h(KeepAlive, null, { default: () => shown.value ? h(XOverview) : h('i') }),
	}), { global: { stubs: { MkMiniChart: true }, config: { warnHandler: () => {}, errorHandler: () => {} } } });
	return shown;
}

beforeEach(() => {
	vi.useFakeTimers();
	api.mockReset();
});
afterEach(() => {
	cleanup();
	vi.useRealTimers();
});

test('polls only while the page is shown', async () => {
	api.mockResolvedValue(metrics);
	const shown = mountPage();
	await vi.advanceTimersByTimeAsync(20_000);
	expect(api).toHaveBeenCalledTimes(3);

	shown.value = false;
	await nextTick();
	await vi.advanceTimersByTimeAsync(60_000);
	expect(api).toHaveBeenCalledTimes(3);

	shown.value = true;
	await nextTick();
	await vi.advanceTimersByTimeAsync(10_000);
	expect(api).toHaveBeenCalledTimes(5);
});

test('gives up when the endpoint does not exist, but not on a later failure', async () => {
	api.mockRejectedValue(new Error('no such endpoint'));
	mountPage();
	await vi.advanceTimersByTimeAsync(60_000);
	expect(api).toHaveBeenCalledTimes(1);
	cleanup();

	api.mockReset();
	api.mockResolvedValueOnce(metrics).mockRejectedValueOnce(new Error('offline')).mockResolvedValue(metrics);
	mountPage();
	await vi.advanceTimersByTimeAsync(20_000);
	expect(api).toHaveBeenCalledTimes(3);
});
