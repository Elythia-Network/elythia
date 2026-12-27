/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 表示中のノートが、編集を受けて本文・CW・添付・編集日時を描き直すことを固定する (#4321)。
// 自分の編集は応答の値をそのまま使い、stream で届いた編集は 1 回だけ取り直す。

import { afterAll, afterEach, beforeAll, describe, expect, test, vi } from 'vitest';
import { cleanup, render } from '@testing-library/vue';
import { defineComponent, h, nextTick, onUnmounted, provide, ref } from 'vue';

const mocks = vi.hoisted(() => ({ api: vi.fn(), policies: {} as Record<string, unknown>, mutedWords: [] as string[][] }));
vi.mock('@/utility/misskey-api.js', () => ({
	misskeyApi: (...args: unknown[]) => mocks.api(...args),
	pendingApiRequestsCount: { value: 0 },
}));
vi.mock('@/i.js', async (importOriginal) => ({
	...await importOriginal<typeof import('@/i.js')>(),
	$i: { id: 'me', get policies() { return mocks.policies; }, get mutedWords() { return mocks.mutedWords; }, hardMutedWords: [] },
}));
vi.mock('@/store.js', () => ({ store: { s: { realtimeMode: true } } }));
vi.mock('@/stream.js', async () => {
	const { EventEmitter: EE } = await import('eventemitter3');
	const stream = new EE() as InstanceType<typeof EE> & Record<string, unknown>;
	stream.send = () => {};
	return { useStream: () => stream };
});

let mod: typeof import('@/composables/use-note-capture.js');
let useNote: typeof import('@/composables/use-note.js').useNote;
let noteEdit: typeof import('@/utility/note-edit.js');
let stream: { emit: (ev: string, payload: unknown) => void };
let ITEM_STATE: typeof import('@/utility/far-items.js').ITEM_STATE;
let ITEM_DISPOSE: typeof import('@/utility/far-items.js').ITEM_DISPOSE;
beforeAll(async () => {
	vi.useFakeTimers();
	mod = await import('@/composables/use-note-capture.js');
	({ useNote } = await import('@/composables/use-note.js'));
	noteEdit = await import('@/utility/note-edit.js');
	stream = (await import('@/stream.js')).useStream() as never;
	({ ITEM_STATE, ITEM_DISPOSE } = await import('@/utility/far-items.js'));
});
afterAll(() => {
	vi.useRealTimers();
});
afterEach(() => {
	cleanup();
	mocks.api.mockReset();
	mocks.policies = {};
	mocks.mutedWords = [];
});

const file = { id: 'f1' };

function makeNote(over: Record<string, unknown> = {}) {
	return {
		id: 'n1',
		userId: 'me',
		user: { id: 'me', host: null },
		createdAt: new Date().toISOString(),
		text: 'before',
		cw: null,
		files: [],
		fileIds: [],
		renoteId: null,
		replyId: null,
		poll: null,
		reactions: {},
		reactionCount: 0,
		reactionEmojis: {},
		myReaction: null,
		...over,
	} as never;
}

function edited(over: Record<string, unknown> = {}) {
	return makeNote({ text: 'after', cw: 'cw', files: [file], fileIds: ['f1'], updatedAt: '2026-12-03T00:00:01.000Z', ...over });
}

function renderCapture(note = makeNote()) {
	const Note = defineComponent({
		setup() {
			const { $note } = mod.useNoteCapture({ note, parentNote: null });
			return () => h('span', { 'data-testid': 'view' }, `${$note.text}|${$note.cw ?? ''}|${($note.files ?? []).map((f: { id: string }) => f.id).join(',')}|${$note.updatedAt ?? ''}`);
		},
	});
	const result = render(Note);
	const view = () => result.container.querySelector('[data-testid="view"]')?.textContent;
	return { view, unmount: result.unmount };
}

function emitStreamEdit(updatedAt: string) {
	stream.emit('noteUpdated', { id: 'n1', type: 'edited', body: { updatedAt } });
}

async function flush() {
	// ポーリングの間隔のタイマーが回り続けるので、全部は回さず、取り直しの Promise だけを進める
	await vi.advanceTimersByTimeAsync(1);
	await nextTick();
}

describe('useNoteCapture and edits', () => {
	test('shows a local edit from the response without reading the note again', async () => {
		const { view } = renderCapture();
		mod.emitNoteEdited(edited());
		await nextTick();
		expect(view()).toBe('after|cw|f1|2026-12-03T00:00:01.000Z');
		expect(mocks.api).not.toHaveBeenCalled();
	});

	test('reads the note once for a stream edit, however many copies are shown', async () => {
		mocks.api.mockResolvedValue(edited());
		const a = renderCapture();
		const b = renderCapture();
		emitStreamEdit('2026-12-03T00:00:01.000Z');
		await flush();
		expect(mocks.api).toHaveBeenCalledTimes(1);
		expect(mocks.api).toHaveBeenCalledWith('notes/show', { noteId: 'n1' });
		expect(a.view()).toBe('after|cw|f1|2026-12-03T00:00:01.000Z');
		expect(b.view()).toBe('after|cw|f1|2026-12-03T00:00:01.000Z');
	});

	test('does not read the note again for the stream echo of its own edit', async () => {
		renderCapture();
		mod.emitNoteEdited(edited());
		emitStreamEdit('2026-12-03T00:00:01.000Z');
		await flush();
		expect(mocks.api).not.toHaveBeenCalled();
	});

	test('keeps a newer edit when an older read arrives late', async () => {
		const { view } = renderCapture(makeNote({ updatedAt: '2026-12-03T00:00:05.000Z', text: 'newest' }));
		mocks.api.mockResolvedValue(edited({ updatedAt: '2026-12-03T00:00:06.000Z', text: 'stale' }));
		emitStreamEdit('2026-12-03T00:00:06.000Z');
		// 取り直している間に、もっと新しい編集を自分で反映した
		mod.emitNoteEdited(edited({ updatedAt: '2026-12-03T00:00:07.000Z', text: 'mine' }));
		await flush();
		expect(view()).toBe('mine|cw|f1|2026-12-03T00:00:07.000Z');
	});

	test('ignores a stream edit that is not newer than the shown one', async () => {
		const { view } = renderCapture(makeNote({ updatedAt: '2026-12-03T00:00:05.000Z' }));
		emitStreamEdit('2026-12-03T00:00:05.000Z');
		emitStreamEdit('2026-12-03T00:00:04.000Z');
		await flush();
		expect(mocks.api).not.toHaveBeenCalled();
		expect(view()).toBe('before|||2026-12-03T00:00:05.000Z');
	});

	test('gives each shown copy its own file list', async () => {
		const notes: ReturnType<typeof mod.useNoteCapture>['$note'][] = [];
		const Note = defineComponent({
			setup() {
				notes.push(mod.useNoteCapture({ note: makeNote(), parentNote: null }).$note);
				return () => h('span');
			},
		});
		render(Note);
		render(Note);
		mod.emitNoteEdited(edited());
		await nextTick();
		expect(notes[0].files).toEqual([file]);
		// 削除して編集などが添付の配列をその場で書き換えても、ほかの写しに及ばない
		expect(notes[0].files).not.toBe(notes[1].files);
	});

	test('keeps the edited content after the item is shown again', async () => {
		const shown = ref(true);
		const state = new Map<string, unknown>();
		const note = makeNote();
		const Note = defineComponent({
			setup() {
				const { $note } = mod.useNoteCapture({ note, parentNote: null });
				return () => h('span', { 'data-testid': 'view' }, `${$note.text}`);
			},
		});
		const Item = defineComponent({
			setup() {
				provide(ITEM_STATE, state);
				const disposers: (() => void)[] = [];
				provide(ITEM_DISPOSE, (d) => disposers.push(d));
				onUnmounted(() => disposers.forEach(d => d()));
				return () => (shown.value ? h(Note) : h('div'));
			},
		});
		const { container } = render(Item);
		shown.value = false;
		await nextTick();
		// 外している間に別の項目から編集した
		mod.emitNoteEdited(edited());
		shown.value = true;
		await nextTick();
		expect(container.querySelector('[data-testid="view"]')?.textContent).toBe('after');
	});
});

describe('useNote and edits', () => {
	test('derives the parsed text and the collapse from the edited text', async () => {
		const Note = defineComponent({
			setup() {
				const { parsed, isLong } = useNote({ note: makeNote() } as never);
				// 解析した本文の先頭の行と、畳むか
				const firstText = () => {
					const node = parsed.value?.[0];
					return node?.type === 'text' ? node.props.text.split('\n')[0] : '';
				};
				return () => h('span', { 'data-testid': 'view' }, `${firstText()}|${isLong.value}`);
			},
		});
		const { container } = render(Note);
		const view = () => container.querySelector('[data-testid="view"]')?.textContent;
		expect(view()).toBe('before|false');
		// 10 行あると長いノートとして畳む
		mod.emitNoteEdited(edited({ cw: null, text: Array.from({ length: 10 }, (_, i) => `line${i}`).join('\n') }));
		await nextTick();
		expect(view()).toBe('line0|true');
	});

	// 直後が英数字の `:name:` は、ローカルの投稿なら登録済みの一覧、リモートの投稿なら一緒に
	// 届いた絵文字の情報で決める (#4604)
	test('reads an emoji followed by a letter with the emoji of the author\'s server', async () => {
		const { customEmojis } = await import('@/custom-emojis.js');
		customEmojis.value = [{ name: 'here', aliases: [], category: null, url: 'x' }];
		const text = ':here:a :there:a';
		const names = (note: never) => {
			let result!: ReturnType<typeof useNote>;
			render(defineComponent({
				setup() {
					result = useNote({ note } as never);
					return () => h('span');
				},
			}));
			return result.parsed.value?.flatMap(node => node.type === 'emojiCode' ? [node.props.name] : []);
		};
		try {
			expect(names(makeNote({ text, user: { id: 'me', host: null } }))).toEqual(['here']);
			expect(names(makeNote({ text, user: { id: 'other', host: 'remote.example' }, emojis: { there: 'x' } }))).toEqual(['there']);
		} finally {
			customEmojis.value = [];
		}
	});
});

describe('useNote copies an edit to the note the menu reads', () => {
	test('updates the content, and collapses a note that became long', async () => {
		let result!: ReturnType<typeof useNote>;
		const Note = defineComponent({
			setup() {
				result = useNote({ note: makeNote() } as never);
				return () => h('span');
			},
		});
		render(Note);
		result.translation.value = { sourceLang: 'en', text: 'old translation' } as never;
		expect(result.collapsed.value).toBe(false);
		mod.emitNoteEdited(edited({ cw: null, text: Array.from({ length: 10 }, (_, i) => `line${i}`).join('\n') }));
		await nextTick();
		// メニュー (削除して編集・コピー・翻訳) はこの appearNote を読む
		expect(result.appearNote.text).toMatch(/^line0/);
		expect(result.appearNote.files).toEqual([file]);
		expect((result.appearNote as { updatedAt?: string }).updatedAt).toBe('2026-12-03T00:00:01.000Z');
		expect(result.translation.value).toBeNull();
		expect(result.collapsed.value).toBe(true);
	});

	test('mutes a note whose edit adds a muted word', async () => {
		mocks.mutedWords = [['pwsecret']];
		let result!: ReturnType<typeof useNote>;
		const Note = defineComponent({
			setup() {
				// 自分のノートはワードミュートの対象にならないので、他人のノートで確かめる
				result = useNote({ note: makeNote({ userId: 'other' }) } as never);
				return () => h('span');
			},
		});
		render(Note);
		expect(result.muted.value).toBeFalsy();
		mod.emitNoteEdited(edited({ userId: 'other', text: 'now with pwsecret' }));
		await nextTick();
		expect(result.muted.value).toBeTruthy();
	});

	test('keeps what the user opened when an edit does not change it', async () => {
		mocks.mutedWords = [['pwsecret']];
		const long = Array.from({ length: 10 }, (_, i) => `line${i} pwsecret`).join('\n');
		let result!: ReturnType<typeof useNote>;
		const Note = defineComponent({
			setup() {
				result = useNote({ note: makeNote({ userId: 'other', text: long }) } as never);
				return () => h('span');
			},
		});
		render(Note);
		expect(result.muted.value).toBeTruthy();
		expect(result.collapsed.value).toBe(true);
		// 利用者がミュートを外し、長文を開いた
		result.muted.value = false;
		result.collapsed.value = false;
		// 誤字を直しただけで、まだ長く、ミュートの語も含む
		mod.emitNoteEdited(edited({ userId: 'other', cw: null, text: `${long}!` }));
		await nextTick();
		expect(result.appearNote.text).toBe(`${long}!`);
		expect(result.muted.value).toBeFalsy();
		expect(result.collapsed.value).toBe(false);
	});

	test('shows the words a muted note now matches', async () => {
		mocks.mutedWords = [['pwfirst'], ['pwsecond']];
		let result!: ReturnType<typeof useNote>;
		const Note = defineComponent({
			setup() {
				result = useNote({ note: makeNote({ userId: 'other', text: 'has pwfirst' }) } as never);
				return () => h('span');
			},
		});
		render(Note);
		expect(JSON.stringify(result.muted.value)).toContain('pwfirst');
		mod.emitNoteEdited(edited({ userId: 'other', text: 'has pwsecond' }));
		await nextTick();
		expect(JSON.stringify(result.muted.value)).toContain('pwsecond');
	});

	test('takes the kept edit when the item is shown again', async () => {
		const state = new Map<string, unknown>();
		const shown = ref(true);
		let result!: ReturnType<typeof useNote>;
		const note = makeNote();
		const Note = defineComponent({
			setup() {
				result = useNote({ note } as never);
				return () => h('span');
			},
		});
		const Item = defineComponent({
			setup() {
				provide(ITEM_STATE, state);
				const disposers: (() => void)[] = [];
				provide(ITEM_DISPOSE, (d) => disposers.push(d));
				onUnmounted(() => disposers.forEach(d => d()));
				return () => (shown.value ? h(Note) : h('div'));
			},
		});
		render(Item);
		shown.value = false;
		await nextTick();
		mod.emitNoteEdited(edited());
		shown.value = true;
		await nextTick();
		// 一覧のデータ (編集前) から組み立て直しても、預けた編集の内容を写す
		expect(result.appearNote.text).toBe('after');
	});
});

describe('canEditNote', () => {
	test('allows the own note while the role grants it', () => {
		mocks.policies = { canEditNote: true };
		expect(noteEdit.canEditNote(makeNote())).toBe(true);
	});

	test('refuses without the policy, or when the server does not send it', () => {
		mocks.policies = { canEditNote: false };
		expect(noteEdit.canEditNote(makeNote())).toBe(false);
		mocks.policies = {};
		expect(noteEdit.canEditNote(makeNote())).toBe(false);
	});

	test('refuses another user\'s note and a pure renote', () => {
		mocks.policies = { canEditNote: true };
		expect(noteEdit.canEditNote(makeNote({ userId: 'other' }))).toBe(false);
		expect(noteEdit.canEditNote(makeNote({ renoteId: 'r1', text: null }))).toBe(false);
		// 引用は編集できる
		expect(noteEdit.canEditNote(makeNote({ renoteId: 'r1' }))).toBe(true);
	});
});

describe('submitNoteEdit', () => {
	test('sends the whole new content and shows the response', async () => {
		mocks.api.mockResolvedValue({ updatedNote: edited() });
		const { view } = renderCapture();
		await noteEdit.submitNoteEdit({ noteId: 'n1', text: 'after', cw: 'cw', fileIds: ['f1'] });
		await nextTick();
		expect(mocks.api).toHaveBeenCalledWith('notes/update', { noteId: 'n1', text: 'after', cw: 'cw', fileIds: ['f1'] });
		expect(view()).toBe('after|cw|f1|2026-12-03T00:00:01.000Z');
	});
});
