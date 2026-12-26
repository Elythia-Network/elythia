/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 設定の同期とバックアップが、変わっていないものを取り直したり送り直したりしない (#4586)。

import { beforeEach, describe, expect, test, vi } from 'vitest';

const mocks = vi.hoisted(() => ({ api: vi.fn(async (..._args: unknown[]): Promise<unknown> => ({})) }));
vi.mock('@/i.js', async (importOriginal) => ({
	...await importOriginal<typeof import('@/i.js')>(),
	// 作ったばかりのアカウントでは、読み込みのときにバックアップの一覧を引かない
	$i: { id: 'me', createdAt: new Date().toISOString(), policies: {} },
}));
const prefer = vi.hoisted(() => ({ s: {}, r: {}, profile: { id: 'p1', name: 'main', modifiedAt: 1 } }));
vi.mock('@/preferences.js', () => ({ prefer }));
vi.mock('@/os.js', () => ({ select: vi.fn(async () => ({ canceled: false, result: 'main' })) }));
vi.mock('@/utility/unison-reload.js', () => ({ unisonReload: vi.fn() }));
vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi: mocks.api }));

import { PreferencesManager } from '@/preferences/manager.js';
import type { PreferencesProfile, StorageProvider } from '@/preferences/manager.js';
import { cloudBackup, cloudBackupIfChanged, enableAutoBackup, restoreFromCloudBackup } from '@/preferences/utility.js';

/** A device: its storage, and the cloud values it sees. */
function createIo(cloud: Record<string, unknown>) {
	let stored: string | null = null;
	return {
		load: vi.fn(() => stored == null ? null : JSON.parse(stored) as PreferencesProfile),
		save: vi.fn((ctx: { profile: PreferencesProfile }) => { stored = JSON.stringify(ctx.profile); }),
		cloudGet: vi.fn(async () => null),
		cloudSet: vi.fn(async () => {}),
		cloudGetBulk: vi.fn(async (ctx: { needs: { key: string }[] }) => Object.fromEntries(ctx.needs.filter(x => x.key in cloud).map(x => [x.key, cloud[x.key]]))),
	} satisfies Record<keyof StorageProvider, unknown>;
}

async function syncedDevice(cloud: Record<string, unknown>) {
	const io = createIo(cloud);
	const manager = new PreferencesManager(io as unknown as StorageProvider, { id: 'me' });
	await manager.cloudReady;
	manager.getMatchedRecordOf('animation')[2].sync = true;
	manager.save();
	io.save.mockClear();
	io.cloudGetBulk.mockClear();
	return io;
}

describe('PreferencesManager', () => {
	test('opening a page saves the profile only when a cloud value differs', async () => {
		const cloud: Record<string, unknown> = { animation: true };
		const io = await syncedDevice(cloud);
		const local = new PreferencesManager(io as unknown as StorageProvider, { id: 'me' });
		await local.cloudReady;
		cloud.animation = local.s.animation;
		io.save.mockClear();

		const same = new PreferencesManager(io as unknown as StorageProvider, { id: 'me' });
		await same.cloudReady;
		expect(io.cloudGetBulk.mock.lastCall![0].needs.map(x => x.key)).toEqual(['animation']);
		expect(io.save).not.toHaveBeenCalled();

		cloud.animation = !same.s.animation;
		const changed = new PreferencesManager(io as unknown as StorageProvider, { id: 'me' });
		await changed.cloudReady;
		expect(changed.s.animation).toBe(cloud.animation);
		expect(io.save).toHaveBeenCalledTimes(1);
	});

	test('a tab takes the values of another tab from the device, not from the cloud', async () => {
		const cloud: Record<string, unknown> = {};
		const io = await syncedDevice(cloud);
		const a = new PreferencesManager(io as unknown as StorageProvider, { id: 'me' });
		const b = new PreferencesManager(io as unknown as StorageProvider, { id: 'me' });
		await Promise.all([a.cloudReady, b.cloudReady]);
		io.cloudGetBulk.mockClear();
		// クラウドにはまだ前の値がある
		cloud.animation = a.s.animation;

		a.commit('animation', !a.s.animation);
		b.reloadProfile();
		await Promise.resolve();
		expect(b.s.animation).toBe(a.s.animation);
		expect(io.cloudGetBulk).not.toHaveBeenCalled();
	});

	test('a saved profile is always newer than before, even when the clock goes back', async () => {
		const io = await syncedDevice({});
		const manager = new PreferencesManager(io as unknown as StorageProvider, { id: 'me' });
		await manager.cloudReady;
		const ahead = Date.now() + 1_000_000;
		manager.profile.modifiedAt = ahead;
		manager.save();
		expect(manager.profile.modifiedAt).toBe(ahead + 1);
	});

	test('a value changed while the cloud is being read is kept', async () => {
		const cloud: Record<string, unknown> = {};
		const io = await syncedDevice(cloud);
		cloud.animation = 'stale';
		const tab = new PreferencesManager(io as unknown as StorageProvider, { id: 'me' });
		const chosen = !tab.s.animation;
		tab.commit('animation', chosen);
		await tab.cloudReady;
		expect(tab.s.animation).toBe(chosen);
	});
});

describe('cloud backup', () => {
	const sent = () => (mocks.api.mock.calls as unknown as [string, { value: { modifiedAt: number } }][])
		.filter(([endpoint]) => endpoint === 'i/registry/set').map(([, params]) => params.value.modifiedAt);

	beforeEach(() => {
		window.localStorage.removeItem('elythia:latestPreferencesBackup');
		prefer.profile = { id: 'p1', name: 'main', modifiedAt: 10 };
		mocks.api.mockClear();
		mocks.api.mockImplementation(async () => ({}));
	});

	/** Sends when needed, and returns whether it did. */
	async function tick() {
		const before = sent().length;
		await cloudBackupIfChanged();
		return sent().length > before;
	}

	test('is sent again only after a change', async () => {
		expect(await tick()).toBe(true);
		expect(await tick()).toBe(false);
		prefer.profile.modifiedAt++;
		expect(await tick()).toBe(true);
		prefer.profile = { ...prefer.profile, id: 'p2' };
		expect(await tick()).toBe(true);
	});

	test('a tab that holds an older version does not overwrite a newer one', async () => {
		const old = prefer.profile;
		prefer.profile = { ...old, modifiedAt: 20 };
		expect(await tick()).toBe(true);
		prefer.profile = old;
		expect(await tick()).toBe(false);
	});

	test('what another account sent does not count', async () => {
		window.localStorage.setItem('elythia:latestPreferencesBackup', JSON.stringify({ account: 'someone', profile: 'p1', modifiedAt: 99 }));
		expect(await tick()).toBe(true);
	});

	test('a change made while sending is sent next time', async () => {
		mocks.api.mockImplementationOnce(async () => { prefer.profile.modifiedAt++; return {}; });
		await cloudBackup();
		expect(await tick()).toBe(true);
	});

	test('turning the automatic backup on sends the profile, even if it was sent before', async () => {
		expect(await tick()).toBe(true);
		await enableAutoBackup();
		expect(sent()).toHaveLength(2);
	});

	test('a failed backup is sent again', async () => {
		mocks.api.mockRejectedValueOnce(new Error('offline'));
		await expect(cloudBackupIfChanged()).rejects.toThrow('offline');
		expect(await tick()).toBe(true);
	});

	test('an older profile restored to this device is sent', async () => {
		expect(await tick()).toBe(true);
		mocks.api.mockImplementation(async (...args: unknown[]) => args[0] === 'i/registry/keys' ? ['main'] : { id: 'p1', name: 'main', modifiedAt: 5 });
		await restoreFromCloudBackup();
		prefer.profile = JSON.parse(window.localStorage.getItem('preferences')!);
		expect(await tick()).toBe(true);
	});
});
