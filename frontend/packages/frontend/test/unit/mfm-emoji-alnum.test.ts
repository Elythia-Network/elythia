/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { afterEach, describe, expect, test } from 'vitest';
import { defineComponent, h, nextTick } from 'vue';
import { cleanup, render } from '@testing-library/vue';
import { createMfmRenderer } from '@@/js/mfm-renderer.js';
import * as mfm from '@/utility/mfm.js';
import { customEmojis, hasCustomEmoji } from '@/custom-emojis.js';
import { getNoteSummaryEmojis } from '@/utility/get-note-summary-emojis.js';

// 直後が英数字の `:name:` は、その名前の絵文字があるときだけ絵文字にする (#4604)。
const emoji = (name: string) => ({ name, aliases: [], category: null, url: `https://example.com/${name}.webp` });

describe('emojiLookup', () => {
	const local = (name: string) => name === 'here';

	test('asks this server about the text of a local user', () => {
		for (const host of [null, undefined]) {
			const has = mfm.emojiLookup(host, { there: 'x' }, local);
			expect(has?.('here')).toBe(true);
			expect(has?.('there')).toBe(false);
		}
	});

	test('uses only the emoji that came with the text of a remote user', () => {
		const has = mfm.emojiLookup('remote.example', { there: 'x' }, local);
		expect(has?.('there')).toBe(true);
		expect(has?.('here')).toBe(false);
		expect(has?.('constructor')).toBe(false);
	});

	test('knows nothing about a remote text without emoji', () => {
		expect(mfm.emojiLookup('remote.example', undefined, local)).toBeUndefined();
	});
});

describe('parse', () => {
	test('passes hasEmoji to the parser', () => {
		const hasEmoji = (name: string) => name === 'blob';
		const read = [{ type: 'emojiCode', props: { name: 'blob' } }, { type: 'text', props: { text: 'a :memo:2' } }];
		expect(mfm.parse(':blob:a :memo:2', { hasEmoji })).toEqual(read);
		expect(mfm.parseSimple(':blob:a :memo:2', { hasEmoji })).toEqual(read);
		expect(mfm.parse(':blob:a')).toEqual([{ type: 'text', props: { text: ':blob:a' } }]);
	});
});

describe('MFM renderer', () => {
	const stub = defineComponent({ render: () => h('span') });
	const Mfm = createMfmRenderer({
		components: () => ({
			Url: stub, Link: stub, Mention: stub, A: stub, Time: stub, Emoji: stub,
			CustomEmoji: defineComponent({ props: ['name'], render() { return h('i', `[${this.name}]`); } }),
		}),
		hasCustomEmoji,
	});
	const show = (props: Record<string, unknown>) => render(defineComponent({
		render: () => h(Mfm as never, props),
	})).container;

	afterEach(() => {
		cleanup();
		customEmojis.value = [];
	});

	test('reads a registered emoji of a local text, plain or not', () => {
		customEmojis.value = [emoji('blob')];
		for (const plain of [true, false]) {
			expect(show({ text: ':blob:a :memo:2 12:34:56', plain }).textContent).toBe('[blob]a :memo:2 12:34:56');
		}
	});

	test('reads the emoji that came with a remote text or its author', () => {
		customEmojis.value = [emoji('blob')];
		const remote = { host: 'remote.example' };
		expect(show({ text: ':there:a :blob:a', author: remote, emojiUrls: { there: 'x' } }).textContent).toBe('[there]a :blob:a');
		expect(show({ text: ':there:a', author: { ...remote, emojis: { there: 'x' } } }).textContent).toBe('[there]a');
		expect(show({ text: ':blob:a', author: remote }).textContent).toBe(':blob:a');
	});

	test('follows an emoji registered after the text was drawn', async () => {
		const container = show({ text: ':late:a' });
		expect(container.textContent).toBe(':late:a');
		customEmojis.value = [emoji('late')];
		await nextTick();
		expect(container.textContent).toBe('[late]a');
	});
});

describe('texts parsed before they are drawn', () => {
	// 描画に渡す前に解析した構文木は、描画の側では読み直されない。ここで渡し忘れると、
	// 同じ本文が置き場所によって絵文字になったりならなかったりする。
	const root = join(__dirname, '../../..');
	const sources = (dir: string): string[] => readdirSync(join(root, dir), { withFileTypes: true }).flatMap(entry => {
		const path = `${dir}/${entry.name}`;
		return entry.isDirectory() ? sources(path) : /\.(vue|ts)$/.test(entry.name) ? [path] : [];
	});
	const files = [...sources('frontend/src'), ...sources('frontend-embed/src')]
		.map(path => ({ path, source: readFileSync(join(root, path), 'utf8') }));

	test('every text is parsed with the lookup', () => {
		const calls = files.flatMap(({ path, source }) =>
			(source.match(/mfm\.parse(Simple)?\([^\n]*\n?[^\n]*/g) ?? []).map(call => ({ path, call })));
		expect(calls.length).toBeGreaterThanOrEqual(11);
		expect(calls.filter(({ call }) => !call.includes('hasEmoji: '))).toEqual([]);
	});

	test.each([
		'frontend/src/composables/use-note.ts',
		'frontend-embed/src/components/EmNote.vue',
		'frontend-embed/src/components/EmNoteDetailed.vue',
	])('%s reads a note with the emoji of the note', (path) => {
		const { source } = files.find(file => file.path === path)!;
		expect(source).toMatch(/hasEmoji: mfm\.emojiLookup\(.*\.user\.host, .*\.emojis, hasCustomEmoji\)/);
	});

	// ノートの文 (本文・CW・要約) を、ノートの絵文字の情報なしで描かない
	test('every note text is drawn with the emoji of the note', () => {
		const drawn = files.flatMap(({ path, source }) =>
			(source.match(/<(?:Em)?Mfm\b(?:"[^"]*"|[^>"])*>/g) ?? [])
				.filter(tag => /:author="[^"]*(?:note|renote\??)\.user"/i.test(tag))
				.map(tag => ({ path, tag })));
		expect(drawn.length).toBeGreaterThanOrEqual(28);
		expect(drawn.filter(({ tag }) => {
			// 要約には、要約したノートと同じノートの絵文字を渡す
			const summarized = /:text="(?:getN|n)oteSummary\(([^),]+)/.exec(tag)?.[1];
			// ミュートしたノートを名前だけにする noteSummary では、絵文字も同じ判定で選ぶ
			const muted = tag.includes(':text="noteSummary(') ? ', isMutedNote' : '';
			return summarized == null
				? !/:emojiUrls="[^"]+\.emojis"/.test(tag)
				: !tag.includes(`:emojiUrls="getNoteSummaryEmojis(${summarized}${muted})"`);
		})).toEqual([]);
	});

	test.each(['frontend/src/components/global/MkMfm.ts', 'frontend-embed/src/components/EmMfm.ts'])('%s passes the lookup to the renderer', (path) => {
		expect(readFileSync(join(root, path), 'utf8')).toMatch(/^\thasCustomEmoji,$/m);
	});
});

describe('getNoteSummaryEmojis', () => {
	afterEach(() => {
		customEmojis.value = [];
	});

	// このサーバーのノートには emojis が無いので、登録済みの一覧から足す
	test('has the emoji of a local note between remote notes', async () => {
		customEmojis.value = [emoji('blob'), emoji('dog'), emoji('cat'), emoji('hidden')];
		await nextTick();
		expect(getNoteSummaryEmojis({
			emojis: {},
			reply: { text: '12:blob:dog: :none:', cw: null, renote: { emojis: { deep: '3' } } },
			renote: { text: ':hidden:', cw: ':cat:' },
		} as never)).toEqual({ blob: emoji('blob').url, dog: emoji('dog').url, cat: emoji('cat').url, deep: '3' });
	});

	test('has the emoji of the replied and renoted notes, and prefers the note itself', () => {
		expect(getNoteSummaryEmojis({
			emojis: { own: '1', same: '1' },
			reply: { emojis: { replied: '2', same: '2' }, renote: { emojis: { deep: '3' } } },
			renote: { emojis: { renoted: '4', same: '4' } },
		} as never)).toEqual({ own: '1', same: '1', replied: '2', deep: '3', renoted: '4' });
	});

	// 要約はミュートしたノートを「(名前) が何かを言いました」に替えるので、名前の絵文字を渡す
	test('has only the emoji of the author name for a muted note', async () => {
		customEmojis.value = [emoji('blob'), emoji('text')];
		await nextTick();
		const muted = (n: unknown) => (n as { muted?: boolean }).muted === true;
		expect(getNoteSummaryEmojis({
			muted: true, emojis: { text: '1' }, user: { name: ':n:', host: 'remote.example', emojis: { n: '2' } }, renote: { emojis: { q: '3' } },
		} as never, muted)).toEqual({ n: '2' });
		expect(getNoteSummaryEmojis({
			emojis: { own: '1' }, renote: { muted: true, text: ':text:', user: { name: ':blob:', host: null } },
		} as never, muted)).toEqual({ own: '1', blob: emoji('blob').url });
	});

	test('has nothing for a note of this server', () => {
		expect(getNoteSummaryEmojis({ reply: { emojis: { a: '1' } } } as never)).toBeUndefined();
		expect(getNoteSummaryEmojis(null)).toBeUndefined();
	});
});
