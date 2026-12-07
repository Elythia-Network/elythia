/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { describe, expect, test } from 'vitest';
import { isStaleToken, STALE_TOKEN_DAYS } from '@/utility/token-staleness.js';

describe('isStaleToken', () => {
	const now = Date.parse('2026-12-08T00:00:00.000Z');
	const daysAgo = (d: number) => new Date(now - d * 24 * 60 * 60 * 1000).toISOString();

	test('marks a token unused for the threshold or more', () => {
		expect(STALE_TOKEN_DAYS).toBe(90);
		expect(isStaleToken(daysAgo(90), daysAgo(400), now)).toBe(true);
		expect(isStaleToken(daysAgo(200), daysAgo(400), now)).toBe(true);
	});

	test('does not mark a token used recently', () => {
		expect(isStaleToken(daysAgo(89), daysAgo(400), now)).toBe(false);
		expect(isStaleToken(daysAgo(0), daysAgo(400), now)).toBe(false);
	});

	test('falls back to createdAt without lastUsedAt', () => {
		expect(isStaleToken(undefined, daysAgo(120), now)).toBe(true);
		expect(isStaleToken(null, daysAgo(10), now)).toBe(false);
	});

	test('does not mark a token without any date', () => {
		expect(isStaleToken(undefined, undefined, now)).toBe(false);
		expect(isStaleToken('not a date', undefined, now)).toBe(false);
	});
});
