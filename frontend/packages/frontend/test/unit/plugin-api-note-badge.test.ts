/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// サーバープラグインのノートのヘッダーのバッジと、投稿フォームの指定の要約の
// 公開面 (#4405)。

import { readFileSync, existsSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { afterEach, describe, expect, test, vi } from 'vitest';
import { cleanup, render } from '@testing-library/vue';
import { defineComponent, h, nextTick } from 'vue';
import MkPluginNoteBadges from '@/components/MkPluginNoteBadges.vue';
import {
	_resetNoteHeaderBadgesForTest,
	_resetNoteOptionsForTest,
	launchServerPlugins,
	noteHeaderBadges,
	noteOptionFooter,
	noteOptions,
	noteOptionSummary,
	toBadgeNote,
} from '@/plugin-api.js';
import type { BadgeNote, PluginHost } from '@/plugin-api.js';

vi.mock('@/i.js', async importOriginal => {
	const actual = await importOriginal<typeof import('@/i.js')>();
	return { ...actual, $i: { id: 'test-user', token: 'session-token', policies: {} } };
});
// 投稿フォームの指定は、サーバーが受け付けるプラグインのものだけが出る (#4202)。
vi.mock('@/instance.js', async importOriginal => {
	const actual = await importOriginal<typeof import('@/instance.js')>();
	return { ...actual, instance: { ...actual.instance, noteDeliveryPlugins: ['targets'] } };
});
vi.mock('@/utility/misskey-api.js', async importOriginal => {
	const actual = await importOriginal<typeof import('@/utility/misskey-api.js')>();
	return { ...actual, misskeyApi: vi.fn(async () => []) };
});

afterEach(() => {
	cleanup();
	_resetNoteHeaderBadgesForTest();
	_resetNoteOptionsForTest();
});

async function hostOf(name: string): Promise<PluginHost> {
	let host!: PluginHost;
	await launchServerPlugins([{ name, setup(value) { host = value; } }]);
	return host;
}

const badgeComponent = (label: string) => defineComponent({
	props: { note: { type: Object, required: true } },
	setup(props) {
		return () => h('i', { 'data-testid': `badge-${label}` }, `${label}:${(props.note as BadgeNote).id}:${String((props.note as BadgeNote).userHost)}`);
	},
});

const note = {
	id: 'note1',
	userId: 'user1',
	user: { host: null },
	visibility: 'followers',
	localOnly: false,
} as const;

describe('note header badges', () => {
	test('registers one badge per plugin, ordered by plugin name', async () => {
		(await hostOf('zeta')).note.registerHeaderBadge({ component: badgeComponent('z') });
		const alpha = await hostOf('alpha');
		alpha.note.registerHeaderBadge({ component: badgeComponent('a') });
		expect(noteHeaderBadges().map(b => b.plugin)).toEqual(['alpha', 'zeta']);
		expect(() => alpha.note.registerHeaderBadge({ component: badgeComponent('a') })).toThrow(/already registered/);
	});

	test('rejects a badge without a component', async () => {
		const host = await hostOf('targets');
		expect(() => host.note.registerHeaderBadge({ component: null as unknown as object })).toThrow(/component/);
		expect(noteHeaderBadges()).toEqual([]);
	});

	test('toBadgeNote passes only the promised fields', () => {
		const got = toBadgeNote({ ...note, user: { host: 'remote.example' }, localOnly: undefined, text: 'secret' } as Parameters<typeof toBadgeNote>[0]);
		expect(got).toEqual({ id: 'note1', userId: 'user1', userHost: 'remote.example', visibility: 'followers', localOnly: false });
	});

	test('renders nothing without a registration', () => {
		const view = render(MkPluginNoteBadges, { props: { note: note as never } });
		expect(view.container.querySelector('[data-plugin-note-badge]')).toBeNull();
	});

	test('renders each badge with the note, also when registered after mounting', async () => {
		const view = render(MkPluginNoteBadges, { props: { note: note as never } });
		(await hostOf('targets')).note.registerHeaderBadge({ component: badgeComponent('t') });
		await nextTick();
		expect(view.getByTestId('badge-t').textContent).toBe('t:note1:null');
		expect(view.container.querySelector('[data-plugin-note-badge="targets"]')).not.toBeNull();
	});
});

describe('note option summary', () => {
	async function registered(summary?: (value: unknown) => string | null, footer?: (value: unknown) => string | null) {
		(await hostOf('targets')).postForm.registerNoteOption({ icon: 'ti ti-truck', label: () => 'Targets', component: {}, summary, footer });
		return noteOptions()[0];
	}

	test('shows the plugin summary only while a value is set', async () => {
		const option = await registered(v => `set ${JSON.stringify(v)}`);
		expect(noteOptionSummary(option, { a: 1 })).toBe('set {"a":1}');
		expect(noteOptionSummary(option, undefined)).toBeNull();
	});

	test('shows nothing without a summary, for an empty one, or when it throws', async () => {
		expect(noteOptionSummary(await registered(), { a: 1 })).toBeNull();
		_resetNoteOptionsForTest();
		expect(noteOptionSummary(await registered(() => ''), { a: 1 })).toBeNull();
		_resetNoteOptionsForTest();
		expect(noteOptionSummary(await registered(() => { throw new Error('broken'); }), { a: 1 })).toBeNull();
	});
});

describe('note option dialog footer', () => {
	async function registered(summary?: (value: unknown) => string | null, footer?: (value: unknown) => string | null) {
		(await hostOf('targets')).postForm.registerNoteOption({ icon: 'ti ti-truck', label: () => 'Targets', component: {}, summary, footer });
		return noteOptions()[0];
	}

	test('uses the footer, also for an unset value', async () => {
		const option = await registered(() => 'summary', v => v == null ? 'everywhere' : 'limited');
		expect(noteOptionFooter(option, null)).toBe('everywhere');
		expect(noteOptionFooter(option, { a: 1 })).toBe('limited');
	});

	test('falls back to the summary only while a value is set', async () => {
		const option = await registered(() => 'summary');
		expect(noteOptionFooter(option, { a: 1 })).toBe('summary');
		expect(noteOptionFooter(option, null)).toBeNull();
	});

	test('shows nothing for an empty footer or when it throws', async () => {
		expect(noteOptionFooter(await registered(undefined, () => ''), null)).toBeNull();
		_resetNoteOptionsForTest();
		expect(noteOptionFooter(await registered(undefined, () => { throw new Error('broken'); }), null)).toBeNull();
	});
});

describe('note components draw the badges next to the local-only icon', () => {
	let root = process.cwd();
	while (!existsSync(resolve(root, 'locales/ja-JP.yml'))) {
		const parent = dirname(root);
		if (parent === root) throw new Error('frontend root not found');
		root = parent;
	}
	const read = (path: string) => readFileSync(resolve(root, 'packages/frontend/src/components', path), 'utf-8');

	// ノートのヘッダー (MkNoteHeader)、リノートのヘッダー (MkNote)、詳細のリノートの
	// ヘッダーと本体 (MkNoteDetailed) の 4 か所。
	test.each([
		['MkNote.vue', ['<MkPluginNoteBadges :note="note"/>']],
		['MkNoteHeader.vue', ['<MkPluginNoteBadges :note="note"/>']],
		['MkNoteDetailed.vue', ['<MkPluginNoteBadges :note="note"/>', '<MkPluginNoteBadges :note="appearNote"/>']],
	])('%s', (file, tags) => {
		const source = read(file);
		for (const tag of tags) {
			const at = source.indexOf(tag);
			expect(at, tag).toBeGreaterThan(0);
			// 直前の行がローカル限定のアイコンであること。
			const before = source.slice(0, at).trimEnd().split('\n').at(-1) ?? '';
			expect(before).toContain('ti-rocket-off');
		}
	});
});
