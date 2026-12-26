/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { beforeEach, describe, expect, test, vi } from 'vitest';
import { loadHighScore, saveHighScore } from '@/utility/drop-and-fusion-high-score.js';

const { misskeyApi } = vi.hoisted(() => ({ misskeyApi: vi.fn() }));
vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi }));

beforeEach(() => { misskeyApi.mockReset(); });

test('returns the stored score', async () => {
	misskeyApi.mockResolvedValue(1200);
	expect(await loadHighScore('normal')).toEqual({ value: 1200, known: true });
	expect(misskeyApi).toHaveBeenCalledWith('i/registry/get', { scope: ['dropAndFusionGame'], key: 'highScore:normal' });
});

test('no score yet is a known state, so the first score can be saved', async () => {
	misskeyApi.mockRejectedValue({ code: 'NO_SUCH_KEY' });
	expect(await loadHighScore('normal')).toEqual({ value: null, known: true });
});

test.each([[{ code: 'INTERNAL_ERROR' }], [new TypeError('Failed to fetch')], [undefined]])('a failed read (%o) is not "no score yet"', async (err) => {
	misskeyApi.mockRejectedValue(err);
	expect(await loadHighScore('normal')).toEqual({ value: null, known: false });
});

/** Answers the read with `read`, and accepts every write. */
function answer(read: () => Promise<number>) {
	misskeyApi.mockImplementation((endpoint: string) => endpoint === 'i/registry/get' ? read() : Promise.resolve());
}
const calls = () => misskeyApi.mock.calls.map(([endpoint, params]) => endpoint === 'i/registry/set' ? params.value : endpoint);

describe('saveHighScore', () => {
	const unread = { value: null, known: false };

	test('writes only a better score', async () => {
		answer(async () => { throw new Error('unexpected read'); });
		expect(await saveHighScore('normal', 100, { value: 100, known: true })).toEqual({ value: 100, known: true });
		expect(calls()).toEqual([]);
		expect(await saveHighScore('normal', 101, { value: 100, known: true })).toEqual({ value: 101, known: true });
		expect(await saveHighScore('normal', 5, { value: null, known: true })).toEqual({ value: 5, known: true });
		expect(calls()).toEqual([101, 5]);
		expect(misskeyApi).toHaveBeenLastCalledWith('i/registry/set', { scope: ['dropAndFusionGame'], key: 'highScore:normal', value: 5 });
	});

	test('reads again when the first read had failed, and does not overwrite a higher score', async () => {
		answer(async () => 500);
		expect(await saveHighScore('normal', 100, unread)).toEqual({ value: 500, known: true });
		expect(calls()).toEqual(['i/registry/get']);
		expect(await saveHighScore('normal', 600, unread)).toEqual({ value: 600, known: true });
		expect(calls()).toEqual(['i/registry/get', 'i/registry/get', 600]);
	});

	test('writes nothing while the stored score stays unknown', async () => {
		answer(async () => { throw { code: 'INTERNAL_ERROR' }; });
		expect(await saveHighScore('normal', 100, unread)).toEqual(unread);
		expect(calls()).toEqual(['i/registry/get']);
	});
});
