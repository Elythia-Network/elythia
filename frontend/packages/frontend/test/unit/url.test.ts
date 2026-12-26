/*
 * SPDX-FileCopyrightText: syuilo and misskey-project
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { describe, expect, test } from 'vitest';
import { maybeMakeRelative, tryParseUrl } from '@@/js/url.js';

describe('tryParseUrl', () => {
	test('parses an absolute URL', () => {
		expect(tryParseUrl('https://example.com/path')?.href).toBe('https://example.com/path');
	});

	test('parses a relative URL against a base URL', () => {
		expect(tryParseUrl('/path', 'https://example.com/base')?.href).toBe('https://example.com/path');
	});

	test('returns null for an invalid URL', () => {
		expect(tryParseUrl('https://[invalid')).toBeNull();
	});
});

describe('maybeMakeRelative', () => {
	const base = 'https://example.com';

	test('makes a URL of the same origin relative', () => {
		expect(maybeMakeRelative('https://example.com/notes/1?a=b#c', base)).toBe('/notes/1?a=b#c');
	});

	test('keeps a URL of another origin', () => {
		expect(maybeMakeRelative('https://remote.example/notes/1', base)).toBe('https://remote.example/notes/1');
	});

	test('keeps a URL whose path starts with two slashes', () => {
		expect(maybeMakeRelative('https://example.com//notes/1', base)).toBe('https://example.com//notes/1');
	});
});
