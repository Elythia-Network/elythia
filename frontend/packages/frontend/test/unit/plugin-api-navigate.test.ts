/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, describe, expect, test, vi } from 'vitest';
import { _setSensitiveMediaImporterForTest, launchServerPlugins } from '@/plugin-api.js';
import type { PluginHost } from '@/plugin-api.js';

const router = vi.hoisted(() => ({ pushByPath: vi.fn() }));

vi.mock('@/router.js', () => ({ mainRouter: router }));

async function hostOf(name: string): Promise<PluginHost> {
	// 起動のときに読む判定は、このテストに関係しない。本物は設定やダイアログまで読む
	_setSensitiveMediaImporterForTest(async () => ({ shouldHideSensitiveMediaByDefault: () => true, canRevealSensitiveMedia: async () => false }));
	let host!: PluginHost;
	await launchServerPlugins([{ name, setup(value) { host = value; } }]);
	return host;
}

afterEach(() => {
	_setSensitiveMediaImporterForTest(null);
	router.pushByPath.mockReset();
});

describe('plugin host navigate', () => {
	test.each([
		['/call', '/plugin/example/call'],
		['/', '/plugin/example'],
		['/rooms/abc', '/plugin/example/rooms/abc'],
	])('moves %s to %s inside the plugin namespace', async (path, expected) => {
		const host = await hostOf('example');

		await host.navigate(path);

		expect(router.pushByPath).toHaveBeenCalledTimes(1);
		expect(router.pushByPath).toHaveBeenCalledWith(expected);
	});

	test.each([
		'call',
		'',
		'//elsewhere.example/x',
		'/../other',
		'/a/../../admin',
		'/./call',
		'/a//b',
		'/a\\b',
		'/%2e%2e/admin',
		'/call?i=token',
		'/call#x',
		'/call x',
	])('rejects a path outside the plugin namespace: %j', async path => {
		const host = await hostOf('example');

		await expect(host.navigate(path)).rejects.toThrow('Plugin navigate must stay inside /plugin/example');
		expect(router.pushByPath).not.toHaveBeenCalled();
	});

	test.each([123, null, undefined, ['/call']])('rejects a path that is not a string: %j', async path => {
		const host = await hostOf('example');

		await expect(host.navigate(path as unknown as string)).rejects.toThrow('Plugin navigate must stay inside /plugin/example');
		expect(router.pushByPath).not.toHaveBeenCalled();
	});
});
