/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { beforeEach, describe, expect, test, vi } from 'vitest';

const api = vi.hoisted(() => vi.fn());
vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi: api }));

import { fetchUsersByIds } from '@/utility/fetch-users-by-ids.js';

// users/show は 100 件を超える userIds をエラーにする (#4612)
describe('fetchUsersByIds', () => {
	beforeEach(() => {
		api.mockReset();
	});

	test('splits the request at 100 ids and keeps the order', async () => {
		const ids = Array.from({ length: 201 }, (_, i) => `u${i}`);
		// 後の要求が先に返っても、並びは変わらない
		api.mockImplementation(async (_endpoint: string, params: { userIds: string[] }) => {
			await new Promise(resolve => setTimeout(resolve, params.userIds.length === 1 ? 0 : 5));
			return params.userIds.map(id => ({ id }));
		});
		expect((await fetchUsersByIds(ids)).map(u => u.id)).toEqual(ids);
		expect(api.mock.calls.map(([endpoint, params]) => [endpoint, params.userIds.length])).toEqual([
			['users/show', 100], ['users/show', 100], ['users/show', 1],
		]);
	});

	test('sends nothing without ids', async () => {
		expect(await fetchUsersByIds([])).toEqual([]);
		expect(api).not.toHaveBeenCalled();
	});

	// 宛先の数に上限は無いので、投稿フォームは分けて取得する
	test('the post form reads the recipients through it', () => {
		const source = readFileSync(join(__dirname, '../../src/components/MkPostForm.vue'), 'utf8');
		expect(source.match(/fetchUsersByIds\(/g)).toHaveLength(4);
		expect(source).not.toMatch(/'users\/show', \{\s*userIds/);
	});
});
