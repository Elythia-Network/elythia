/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { describe, expect, test } from 'vitest';
import { deleteAndEditHasContent } from '@/utility/delete-and-edit.js';
import type { DeleteAndEditFormState } from '@/utility/delete-and-edit.js';

const empty: DeleteAndEditFormState = {
	posted: false,
	text: '',
	useCw: false,
	cw: null,
	fileCount: 0,
	hasPoll: false,
	uploadingCount: 0,
};

describe('deleteAndEditHasContent', () => {
	test('an empty form has nothing to lose', () => {
		expect(deleteAndEditHasContent(empty)).toBe(false);
		expect(deleteAndEditHasContent({ ...empty, text: '  \n' })).toBe(false);
	});

	test.each<[string, Partial<DeleteAndEditFormState>]>([
		['text', { text: 'hello' }],
		['cw', { useCw: true, cw: 'spoiler' }],
		['files', { fileCount: 1 }],
		['poll', { hasPoll: true }],
		['an upload in progress', { uploadingCount: 1 }],
	])('%s is content', (_, part) => {
		expect(deleteAndEditHasContent({ ...empty, ...part })).toBe(true);
	});

	test('a cw that is turned off is not content', () => {
		expect(deleteAndEditHasContent({ ...empty, useCw: false, cw: 'spoiler' })).toBe(false);
		expect(deleteAndEditHasContent({ ...empty, useCw: true, cw: '' })).toBe(false);
		// CW をオンにしただけ (cw は null のまま) と、空白だけの CW
		expect(deleteAndEditHasContent({ ...empty, useCw: true, cw: null })).toBe(false);
		expect(deleteAndEditHasContent({ ...empty, useCw: true, cw: '  ' })).toBe(false);
	});

	test('nothing is lost once posted', () => {
		expect(deleteAndEditHasContent({ ...empty, posted: true, text: 'hello', fileCount: 1 })).toBe(false);
	});
});
