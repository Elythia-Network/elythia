/*
 * SPDX-FileCopyrightText: syuilo and misskey-project
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { inject, onUnmounted, reactive } from 'vue';
import * as Misskey from 'misskey-js';
import { EventEmitter } from 'eventemitter3';
import { createVisibilityAwareInterval } from '@@/js/interval.js';
import type { Reactive } from 'vue';
import type { NoteUpdatedEvent } from 'misskey-js/streaming.types.js';
import type * as Elythia from 'elythia-js';
import { useStream } from '@/stream.js';
import { $i } from '@/i.js';
import { store } from '@/store.js';
import { misskeyApi } from '@/utility/misskey-api.js';
import { prefer } from '@/preferences.js';
import { globalEvents } from '@/events.js';
import { ITEM_DISPOSE, ITEM_STATE } from '@/utility/far-items.js';

export const noteEvents = new EventEmitter<{
	[ev: `reacted:${string}`]: (ctx: { userId: Misskey.entities.User['id']; reaction: string; emoji?: { name: string; url: string; } | null; }) => void;
	[ev: `unreacted:${string}`]: (ctx: { userId: Misskey.entities.User['id']; reaction: string; emoji?: { name: string; url: string; } | null; }) => void;
	[ev: `pollVoted:${string}`]: (ctx: { userId: Misskey.entities.User['id']; choice: number; }) => void;
	// Elythia: ノートの編集 (#4321)。note を持つときはその値を使い、無いときは取り直す
	[ev: `edited:${string}`]: (ctx: { updatedAt: string; note?: Elythia.Note; }) => void;
}>();

/**
 * Tells every displayed copy of a note that it was edited in this tab, so they
 * show the new content without waiting for the stream.
 */
export function emitNoteEdited(note: Elythia.Note): void {
	if (note.updatedAt == null) return;
	noteEvents.emit(`edited:${note.id}`, { updatedAt: note.updatedAt, note });
}

// 同じノートを複数の部品が表示していても、編集を受けたときの取り直しは 1 回にまとめる
const editedNoteFetches = new Map<string, Promise<Elythia.Note | null>>();

function fetchEditedNote(noteId: string, updatedAt: string): Promise<Elythia.Note | null> {
	const key = `${noteId}:${updatedAt}`;
	const pending = editedNoteFetches.get(key);
	if (pending != null) return pending;
	const fetching = misskeyApi('notes/show', { noteId })
		.then((n) => n as Elythia.Note, () => null)
		.finally(() => editedNoteFetches.delete(key));
	editedNoteFetches.set(key, fetching);
	return fetching;
}

const fetchEvent = new EventEmitter<{
	[id: string]: Pick<Misskey.entities.Note, 'reactions' | 'reactionEmojis'>;
}>();

const pollingQueue = new Map<string, {
	referenceCount: number;
	lastAddedAt: number;
}>();

function pollingEnqueue(note: Pick<Misskey.entities.Note, 'id' | 'createdAt'>) {
	if (pollingQueue.has(note.id)) {
		const data = pollingQueue.get(note.id)!;
		pollingQueue.set(note.id, {
			...data,
			referenceCount: data.referenceCount + 1,
			lastAddedAt: Date.now(),
		});
	} else {
		pollingQueue.set(note.id, {
			referenceCount: 1,
			lastAddedAt: Date.now(),
		});
	}
}

function pollingDequeue(note: Pick<Misskey.entities.Note, 'id' | 'createdAt'>) {
	const data = pollingQueue.get(note.id);
	if (data == null) return;

	if (data.referenceCount === 1) {
		pollingQueue.delete(note.id);
	} else {
		pollingQueue.set(note.id, {
			...data,
			referenceCount: data.referenceCount - 1,
		});
	}
}

const CAPTURE_MAX = 30;
const MIN_POLLING_INTERVAL = 1000 * 10;
const POLLING_INTERVAL =
	prefer.s.pollingInterval === 1 ? MIN_POLLING_INTERVAL * 1.5 * 1.5 :
	prefer.s.pollingInterval === 2 ? MIN_POLLING_INTERVAL * 1.5 :
	prefer.s.pollingInterval === 3 ? MIN_POLLING_INTERVAL :
	MIN_POLLING_INTERVAL;

// documentが非表示の間はポーリングを停止する
createVisibilityAwareInterval(() => {
	const ids = [...pollingQueue.entries()]
		.filter(([k, v]) => Date.now() - v.lastAddedAt < 1000 * 60 * 5) // 追加されてから一定時間経過したものは省く
		.map(([k, v]) => k)
		.sort((a, b) => (a > b ? -1 : 1)) // 新しいものを優先するためにIDで降順ソート
		.slice(0, CAPTURE_MAX);

	if (ids.length === 0) return;

	// まとめてリクエストするのではなく、個別にHTTPリクエスト投げてCDNにキャッシュさせた方がサーバーの負荷低減には良いかもしれない？
	misskeyApi('notes/show-partial-bulk', {
		noteIds: ids,
	}).then((items) => {
		for (const item of items) {
			fetchEvent.emit(item.id, {
				reactions: item.reactions,
				reactionEmojis: item.reactionEmojis,
			});
		}
	});
}, POLLING_INTERVAL);

function pollingSubscribe(props: {
	note: Pick<Misskey.entities.Note, 'id' | 'createdAt'>;
	$note: ReactiveNoteData;
}) {
	const { note, $note } = props;

	function onFetched(data: Pick<Misskey.entities.Note, 'reactions' | 'reactionEmojis'>): void {
		applyFetched($note, data);
	}

	pollingEnqueue(note);
	fetchEvent.on(note.id, onFetched);

	onUnmounted(() => {
		pollingDequeue(note);
		fetchEvent.off(note.id, onFetched);
	});
}

function applyFetched($note: ReactiveNoteData, data: Pick<Misskey.entities.Note, 'reactions' | 'reactionEmojis'>): void {
	$note.reactions = data.reactions;
	$note.reactionCount = Object.values(data.reactions).reduce((a, b) => a + b, 0);
	$note.reactionEmojis = data.reactionEmojis;
}

// Elythia: 画面から遠くて外していたノートを戻したときに、外していた間に届かなかった
// リアクションを 1 回だけ取り直す (#3941)。ポーリングの仕組みに載せて、ほかのノートと
// まとめて取る
function refreshOnce(props: {
	note: Pick<Misskey.entities.Note, 'id' | 'createdAt'>;
	$note: ReactiveNoteData;
}) {
	const { note, $note } = props;
	let queued = true;

	function onFetched(data: Pick<Misskey.entities.Note, 'reactions' | 'reactionEmojis'>): void {
		applyFetched($note, data);
		done();
	}

	function done() {
		if (!queued) return;
		queued = false;
		pollingDequeue(note);
		fetchEvent.off(note.id, onFetched);
	}

	pollingEnqueue(note);
	fetchEvent.on(note.id, onFetched);
	onUnmounted(done);
}

function realtimeSubscribe(props: {
	note: Pick<Misskey.entities.Note, 'id' | 'createdAt'>;
}): void {
	const note = props.note;
	const connection = useStream();

	function onStreamNoteUpdated(noteData: NoteUpdatedEvent | Elythia.NoteEditedEvent): void {
		const { type, id, body } = noteData;

		if (id !== note.id) return;

		switch (type) {
			case 'reacted': {
				noteEvents.emit(`reacted:${id}`, {
					userId: body.userId,
					reaction: body.reaction,
					emoji: body.emoji,
				});
				break;
			}

			case 'unreacted': {
				noteEvents.emit(`unreacted:${id}`, {
					userId: body.userId,
					reaction: body.reaction,
				});
				break;
			}

			case 'pollVoted': {
				noteEvents.emit(`pollVoted:${id}`, {
					userId: body.userId,
					choice: body.choice,
				});
				break;
			}

			case 'deleted': {
				globalEvents.emit('noteDeleted', id);
				break;
			}

			case 'edited': {
				noteEvents.emit(`edited:${id}`, { updatedAt: body.updatedAt });
				break;
			}
		}
	}

	function capture(withHandler = false): void {
		connection.send('sr', { id: note.id });
		if (withHandler) connection.on('noteUpdated', onStreamNoteUpdated);
	}

	function decapture(withHandler = false): void {
		connection.send('un', { id: note.id });
		if (withHandler) connection.off('noteUpdated', onStreamNoteUpdated);
	}

	function onStreamConnected() {
		capture(false);
	}

	capture(true);
	connection.on('_connected_', onStreamConnected);

	onUnmounted(() => {
		decapture(true);
		connection.off('_connected_', onStreamConnected);
	});
}

export type ReactiveNoteData = {
	reactions: Misskey.entities.Note['reactions'];
	reactionCount: Misskey.entities.Note['reactionCount'];
	reactionEmojis: Misskey.entities.Note['reactionEmojis'];
	myReaction: Misskey.entities.Note['myReaction'];
	pollChoices: NonNullable<Misskey.entities.Note['poll']>['choices'];
	// Elythia: 編集で変わる値 (#4321)。表示はここから読み、編集を受けたら書き換える
	text: Misskey.entities.Note['text'];
	cw: Misskey.entities.Note['cw'];
	files: Misskey.entities.Note['files'];
	updatedAt: string | null;
};

const noReaction = Symbol();

export function useNoteCapture(props: {
	note: Misskey.entities.Note;
	parentNote: Misskey.entities.Note | null;
	mock?: boolean;
}): {
	$note: Reactive<ReactiveNoteData>;
	subscribe: () => void;
} {
	const { note, parentNote, mock } = props;

	// Elythia: 一覧が画面から遠い項目を外すときは、写しを項目の側に預けておき、戻したときに
	// そこから続ける (#3941)。部品の中にだけ持つと、届いていたリアクションが消えて数が戻る
	const itemState = inject(ITEM_STATE, null);
	const stateKey = `noteCapture:${parentNote?.id ?? ''}:${note.id}`;
	const kept = itemState?.get(stateKey) as Reactive<ReactiveNoteData> | undefined;

	const $note = kept ?? reactive<ReactiveNoteData>({
		reactions: Object.entries(note.reactions).reduce((acc, [name, count]) => {
			// Normalize reactions
			const normalizedName = name.replace(/^:(\w+):$/, ':$1@.:');
			if (acc[normalizedName] == null) {
				acc[normalizedName] = count;
			} else {
				acc[normalizedName] += count;
			}
			return acc;
		}, {} as Misskey.entities.Note['reactions']),
		reactionCount: note.reactionCount,
		reactionEmojis: note.reactionEmojis,
		myReaction: note.myReaction,
		pollChoices: note.poll?.choices ?? [],
		text: note.text,
		cw: note.cw,
		files: note.files,
		updatedAt: (note as Elythia.Note).updatedAt ?? null,
	});
	if (kept == null) itemState?.set(stateKey, $note);

	// 写しを預けるときは、ほかの項目からの反映 (同じノートのリノートからリアクションしたなど) を
	// 外している間も受けるよう、項目の寿命で購読する。再利用するときは最初の購読が生きている
	const itemDispose = inject(ITEM_DISPOSE, null);
	if (kept == null) {
		noteEvents.on(`reacted:${note.id}`, onReacted);
		noteEvents.on(`unreacted:${note.id}`, onUnreacted);
		noteEvents.on(`pollVoted:${note.id}`, onPollVoted);
		noteEvents.on(`edited:${note.id}`, onEdited);
		const offNoteEvents = () => {
			noteEvents.off(`reacted:${note.id}`, onReacted);
			noteEvents.off(`unreacted:${note.id}`, onUnreacted);
			noteEvents.off(`pollVoted:${note.id}`, onPollVoted);
			noteEvents.off(`edited:${note.id}`, onEdited);
		};
		if (itemState != null && itemDispose != null) {
			itemDispose(offNoteEvents);
		} else {
			onUnmounted(offNoteEvents);
		}
	}

	// 操作がダブっていないかどうかを簡易的に記録するためのMap
	const reactionUserMap = new Map<Misskey.entities.User['id'], string | typeof noReaction>();
	let latestPollVotedKey: string | null = null;

	function onReacted(ctx: { userId: Misskey.entities.User['id']; reaction: string; emoji?: { name: string; url: string; } | null; }): void {
		let normalizedName = ctx.reaction.replace(/^:(\w+):$/, ':$1@.:');
		normalizedName = normalizedName.match('\u200d') ? normalizedName : normalizedName.replace(/\ufe0f/g, '');
		if (reactionUserMap.has(ctx.userId) && reactionUserMap.get(ctx.userId) === normalizedName) return;
		reactionUserMap.set(ctx.userId, normalizedName);

		if (ctx.emoji && !(ctx.emoji.name in $note.reactionEmojis)) {
			$note.reactionEmojis[ctx.emoji.name] = ctx.emoji.url;
		}

		const currentCount = $note.reactions[normalizedName] || 0;

		$note.reactions[normalizedName] = currentCount + 1;
		$note.reactionCount += 1;

		if ($i && (ctx.userId === $i.id)) {
			$note.myReaction = normalizedName;
		}
	}

	function onUnreacted(ctx: { userId: Misskey.entities.User['id']; reaction: string; emoji?: { name: string; url: string; } | null; }): void {
		let normalizedName = ctx.reaction.replace(/^:(\w+):$/, ':$1@.:');
		normalizedName = normalizedName.match('\u200d') ? normalizedName : normalizedName.replace(/\ufe0f/g, '');

		// 確実に一度リアクションされて取り消されている場合のみ処理をとめる（APIで初回読み込み→Streamでアップデート等の場合、reactionUserMapに情報がないため）
		if (reactionUserMap.has(ctx.userId) && reactionUserMap.get(ctx.userId) === noReaction) return;
		reactionUserMap.set(ctx.userId, noReaction);

		const currentCount = $note.reactions[normalizedName] || 0;

		$note.reactions[normalizedName] = Math.max(0, currentCount - 1);
		$note.reactionCount = Math.max(0, $note.reactionCount - 1);
		if ($note.reactions[normalizedName] === 0) delete $note.reactions[normalizedName];

		if ($i && (ctx.userId === $i.id)) {
			$note.myReaction = null;
		}
	}

	function onPollVoted(ctx: { userId: Misskey.entities.User['id']; choice: number; }): void {
		const newPollVotedKey = `${ctx.userId}:${ctx.choice}`;
		if (newPollVotedKey === latestPollVotedKey) return;
		latestPollVotedKey = newPollVotedKey;

		const choices = [...$note.pollChoices];
		choices[ctx.choice] = {
			...choices[ctx.choice],
			votes: choices[ctx.choice].votes + 1,
			...($i && (ctx.userId === $i.id) ? {
				isVoted: true,
			} : {}),
		};

		$note.pollChoices = choices;
	}

	// 編集日時は createdAt と同じ ISO 8601 の書式 (UTC、ミリ秒まで) なので、文字列のまま比べられる
	function isNewerEdit(updatedAt: string): boolean {
		return $note.updatedAt == null || updatedAt > $note.updatedAt;
	}

	function applyEdited(edited: Elythia.Note): void {
		if (edited.updatedAt == null || !isNewerEdit(edited.updatedAt)) return;
		$note.text = edited.text;
		$note.cw = edited.cw;
		// 表示中の写しどうしで配列を共有しない (削除して編集などがその場で書き換える)
		$note.files = edited.files != null ? [...edited.files] : edited.files;
		$note.updatedAt = edited.updatedAt;
	}

	function onEdited(ctx: { updatedAt: string; note?: Elythia.Note; }): void {
		// 自分の編集は、応答で反映した後に stream からも届く。表示中の値より新しくなければ取り直さない
		if (!isNewerEdit(ctx.updatedAt)) return;
		if (ctx.note != null) {
			applyEdited(ctx.note);
			return;
		}
		fetchEditedNote(note.id, ctx.updatedAt).then((edited) => {
			if (edited != null) applyEdited(edited);
		});
	}

	function subscribe() {
		if (mock) {
			// モックモードでは購読しない
			return;
		}

		if ($i && store.s.realtimeMode) {
			realtimeSubscribe({
				note,
			});
			// 外していた間はストリームを購読していないので、戻したときに取り直す。ポーリングの
			// 側は購読そのものが取り直しになる
			if (kept != null) refreshOnce({ note, $note });
		} else {
			pollingSubscribe({
				note,
				$note,
			});
		}
	}

	// 投稿からある程度経過している(=タイムラインを遡って表示した)ノートは、イベントが発生する可能性が低いためそもそも購読しない
	// ただし「リノートされたばかりの過去のノート」(= parentNoteが存在し、かつparentNoteの投稿日時が最近)はイベント発生が考えられるため購読する
	// TODO: デバイスとサーバーの時計がズレていると不具合の元になるため、ズレを検知して警告を表示するなどのケアが必要かもしれない
	if (parentNote == null) {
		if ((Date.now() - new Date(note.createdAt).getTime()) > 1000 * 60 * 5) { // 5min
			// リノートで表示されているノートでもないし、投稿からある程度経過しているので自動で購読しない
			return {
				$note,
				subscribe: () => {
					subscribe();
				},
			};
		}
	} else {
		if ((Date.now() - new Date(parentNote.createdAt).getTime()) > 1000 * 60 * 5) { // 5min
			// リノートで表示されているノートだが、リノートされてからある程度経過しているので自動で購読しない
			return {
				$note,
				subscribe: () => {
					subscribe();
				},
			};
		}
	}

	subscribe();

	return {
		$note,
		subscribe: () => {
			// すでに購読しているので何もしない
		},
	};
}
