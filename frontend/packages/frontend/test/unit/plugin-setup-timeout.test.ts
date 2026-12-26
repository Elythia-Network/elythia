/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { _setSensitiveMediaImporterForTest, launchServerPlugins, PLUGIN_SETUP_TIMEOUT } from '@/plugin-api.js';

let errors: ReturnType<typeof vi.spyOn>;

beforeEach(() => {
	vi.useFakeTimers();
	errors = vi.spyOn(console, 'error').mockImplementation(() => {});
	_setSensitiveMediaImporterForTest(async () => ({ shouldHideSensitiveMediaByDefault: () => true, canRevealSensitiveMedia: async () => true }));
});
afterEach(() => {
	_setSensitiveMediaImporterForTest(null);
	vi.useRealTimers();
	vi.restoreAllMocks();
});

test('a setup that never settles does not stop the boot or the next plugin', async () => {
	const next = vi.fn();
	let done = false;
	const launched = launchServerPlugins([
		{ name: 'stuck', setup: () => new Promise<void>(() => {}) },
		// 期限は全体で 1 つなので、返らないものが増えても待ち時間は延びない
		{ name: 'stuck too', setup: () => new Promise<void>(() => {}) },
		{ name: 'next', setup: next },
	]).then(() => { done = true; });

	await vi.advanceTimersByTimeAsync(PLUGIN_SETUP_TIMEOUT - 1);
	expect(next).not.toHaveBeenCalled();
	await vi.advanceTimersByTimeAsync(2);
	expect(done).toBe(true);
	await launched;
	expect(next).toHaveBeenCalledOnce();
	expect(errors.mock.calls.flat().join(' ')).toContain('[plugin:stuck] setup did not finish');
});

test('a setup that fails after the limit is still logged', async () => {
	const launched = launchServerPlugins([{
		name: 'late',
		setup: () => new Promise<void>((_, reject) => { window.setTimeout(() => reject(new Error('boom')), PLUGIN_SETUP_TIMEOUT * 2); }),
	}]);
	await vi.advanceTimersByTimeAsync(PLUGIN_SETUP_TIMEOUT);
	await launched;
	await vi.advanceTimersByTimeAsync(PLUGIN_SETUP_TIMEOUT);
	expect(errors).toHaveBeenLastCalledWith('[plugin:late] setup failed', expect.objectContaining({ message: 'boom' }));
});

test('a setup that finishes in time leaves no timer and logs nothing', async () => {
	await launchServerPlugins([{ name: 'quick', setup: async () => {} }, { name: 'sync', setup: () => {} }]);
	expect(vi.getTimerCount()).toBe(0);
	expect(errors).not.toHaveBeenCalled();
});
