/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import * as Elythia from 'elythia-js';
import { $i } from '@/i.js';
import * as os from '@/os.js';
import { misskeyApi } from '@/utility/misskey-api.js';
import { emitNoteEdited } from '@/composables/use-note-capture.js';

/**
 * Whether the signed-in user may edit the note (#4321): their own note that
 * is not a pure renote, while their role grants `canEditNote`.
 */
export function canEditNote(note: Elythia.Note): boolean {
	if ($i == null || note.userId !== $i.id) return false;
	// 古い版のサーバーはこのポリシーを返さない (notes/update も無い) ので、true のときだけ出す
	if (($i.policies as Record<string, unknown>).canEditNote !== true) return false;
	return !Elythia.note.isPureRenote(note);
}

/**
 * Opens the post form to edit the note. It reads the note again first, so
 * the form starts from the latest content even when the shown copy is old.
 */
export async function openNoteEditor(noteId: string): Promise<void> {
	let latest: Elythia.Note;
	try {
		latest = await misskeyApi('notes/show', { noteId });
	} catch (err) {
		// misskeyApi は Error ではなく、応答の error (message と id を持つ) で reject する
		const e = err as { message?: string; id?: string };
		os.alert({ type: 'error', text: [e.message, e.id].filter(x => x != null).join('\n') });
		return;
	}
	await os.post({ editNote: latest });
}

/**
 * Sends the edit and shows the new content in every copy of the note on
 * this tab.
 */
export async function submitNoteEdit(params: {
	noteId: string;
	text: string | null;
	cw: string | null;
	fileIds: string[];
}): Promise<Elythia.Note> {
	const res = await misskeyApi('notes/update', {
		noteId: params.noteId,
		text: params.text,
		cw: params.cw,
		fileIds: params.fileIds,
	});
	emitNoteEdited(res.updatedNote);
	return res.updatedNote;
}
