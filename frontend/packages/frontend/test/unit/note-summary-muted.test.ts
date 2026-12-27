/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { describe, expect, test } from 'vitest';
import { getNoteSummary } from '@/utility/get-note-summary.js';

// ソフトワードミュートに当たるノートの本文は、通知の要約に出さない (#4612)
describe('getNoteSummary with isMuted', () => {
	const note = (id: string, extra = {}) => ({ id, text: `text-${id}`, cw: null, files: [], user: { name: `name-${id}`, username: id }, ...extra }) as never;
	const isMuted = (n: { id: string }) => n.id === 'muted';

	test('replaces the text of a muted note with the name of its author', () => {
		const summary = getNoteSummary(note('muted'), { isMuted });
		expect(summary).toContain('name-muted');
		expect(summary).not.toContain('text-muted');
	});

	test.each(['reply', 'renote'])('replaces only the muted %s', (key) => {
		const summary = getNoteSummary(note('outer', { [`${key}Id`]: 'muted', [key]: note('muted') }), { isMuted });
		expect(summary).toContain('text-outer');
		expect(summary).toContain('name-muted');
		expect(summary).not.toContain('text-muted');
	});
});
