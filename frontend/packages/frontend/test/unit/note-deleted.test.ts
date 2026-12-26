/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, expect, test, vi } from 'vitest';
import { cleanup, render } from '@testing-library/vue';
import { nextTick } from 'vue';
import type * as Misskey from 'elythia-js';
import { globalEvents } from '@/events.js';
import { directives } from '@/directives/index.js';
import { components } from '@/components/index.js';
import MkNote from '@/components/MkNote.vue';

vi.mock('@/stream.js', () => ({ useStream: () => ({ on: () => {}, off: () => {}, send: () => {}, useChannel: () => ({ on: () => {}, dispose: () => {} }) }) }));

afterEach(cleanup);

const user = { id: 'someone', username: 'someone', host: null, name: 'someone', emojis: {}, avatarDecorations: [] };
const base = { createdAt: new Date().toISOString(), userId: 'someone', user, visibility: 'public', reactions: {}, reactionEmojis: {}, reactionCount: 0, renoteCount: 0, repliesCount: 0, files: [], fileIds: [] };

function mountNote(note: object) {
	return render(MkNote, { props: { note: note as Misskey.entities.Note }, global: { directives, components, stubs: { MkAvatar: true, MkInstanceTicker: true } } });
}

test('disappears when it is deleted', async () => {
	const view = mountNote({ ...base, id: 'note1', text: 'hello deleted note' });
	expect(view.container.textContent).toContain('hello deleted note');
	globalEvents.emit('noteDeleted', 'other');
	await nextTick();
	expect(view.container.textContent).toContain('hello deleted note');
	globalEvents.emit('noteDeleted', 'note1');
	await nextTick();
	// ミュートの表示へも落ちない
	expect(view.container.textContent!.trim()).toBe('');
});

// 一覧の項目の id は包んだリノートのものなので、元のノートの id では一覧から消えない
test('a renote disappears when the original note is deleted', async () => {
	const view = mountNote({ ...base, id: 'renote1', text: null, renoteId: 'original1', renote: { ...base, id: 'original1', text: 'the original note' } });
	expect(view.container.textContent).toContain('the original note');
	globalEvents.emit('noteDeleted', 'original1');
	await nextTick();
	expect(view.container.textContent!.trim()).toBe('');
});
