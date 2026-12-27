/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import type * as Elythia from 'elythia-js';
import { customEmojisMap, hasCustomEmoji } from '@/custom-emojis.js';

type Note = Elythia.entities.Note | null | undefined;

/**
 * Returns the custom emoji of the texts that `getNoteSummary` joins: the note,
 * the note it replies to and the note it renotes. undefined when the note has
 * no emoji information (a note of this server).
 */
export function getNoteSummaryEmojis(note: Note): Record<string, string> | undefined {
	return note?.emojis == null ? undefined : collect(note);
}

// 要約は返信先と引用先の文もつなぐ。その絵文字は外側のノートの emojis には無いので、
// 合わせないと文字のまま出る (#4604)。同じ名前なら、要約の投稿者のノートの方を使う。
function collect(note: Note): Record<string, string> {
	if (note == null) return {};
	return { ...collect(note.renote), ...collect(note.reply), ...(note.emojis ?? localEmojis(note.cw ?? note.text)) };
}

// このサーバーのノートには emojis が付かないので、文にある名前を登録済みの一覧から引く。
function localEmojis(text: string | null | undefined): Record<string, string> {
	const urls: Record<string, string> = {};
	// 閉じの `:` は次の名前の開始にもなりうるので、消費しない
	for (const [, name] of text?.matchAll(/:([\w+-]+)(?=:)/g) ?? []) {
		if (hasCustomEmoji(name)) urls[name] = customEmojisMap.get(name)!.url;
	}
	return urls;
}
