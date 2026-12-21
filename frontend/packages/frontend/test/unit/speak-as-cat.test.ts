/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { describe, test, expect, afterEach } from 'vitest';
import { defineComponent, h } from 'vue';
import { render, cleanup } from '@testing-library/vue';
import { createMfmRenderer } from '@@/js/mfm-renderer.js';
import { speaksAsCat } from '@@/js/speak-as-cat.js';

// 猫 (isCat) の投稿を「にゃ」化するのは、speakAsCat が false でないときだけ (#4499)。
// サーバーは false のときしか送らず、古いサーバーは送らないので、無いときは本家と同じ。
describe('speaksAsCat', () => {
	test('a cat speaks as a cat unless it turned that off', () => {
		expect(speaksAsCat({ isCat: true })).toBe(true);
		expect(speaksAsCat({ isCat: true, speakAsCat: true })).toBe(true);
		expect(speaksAsCat({ isCat: true, speakAsCat: false })).toBe(false);
	});

	test('a non-cat never speaks as a cat', () => {
		expect(speaksAsCat({ isCat: false })).toBe(false);
		expect(speaksAsCat({ isCat: false, speakAsCat: true })).toBe(false);
		expect(speaksAsCat(null)).toBe(false);
		expect(speaksAsCat(undefined)).toBe(false);
	});
});

describe('MFM nyaize with speakAsCat', () => {
	const stub = defineComponent({ render: () => h('span') });
	const Mfm = createMfmRenderer({
		components: () => ({
			Url: stub, Link: stub, Mention: stub, A: stub, Time: stub, Emoji: stub,
			CustomEmoji: stub, Code: stub, CodeInline: stub, Search: stub, Sparkle: stub,
		}),
		getOptions: () => ({ advancedMfm: true, animatedMfm: true }),
	});
	const text = (author: Record<string, unknown>) => render(defineComponent({
		render: () => h(Mfm as never, { text: 'なでなで', plain: true, nyaize: 'respect', author }),
	})).container.textContent;
	afterEach(() => cleanup());

	test('respects the author', () => {
		expect(text({ isCat: true })).toBe('にゃでにゃで');
		expect(text({ isCat: true, speakAsCat: false })).toBe('なでなで');
		expect(text({ isCat: false })).toBe('なでなで');
	});
});
