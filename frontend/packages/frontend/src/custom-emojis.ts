/*
 * SPDX-FileCopyrightText: syuilo and misskey-project
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { shallowRef, computed, markRaw, watch } from 'vue';
import * as Misskey from 'misskey-js';
import { misskeyApi, misskeyApiGet } from '@/utility/misskey-api.js';
import { get, set } from '@/utility/idb-proxy.js';

const storageCache = await get('emojis');
export const customEmojis = shallowRef<Misskey.entities.EmojiSimple[]>(Array.isArray(storageCache) ? storageCache : []);
export const customEmojiCategories = computed<[ ...string[], null ]>(() => {
	const categories = new Set<string>();
	for (const emoji of customEmojis.value) {
		if (emoji.category && emoji.category !== 'null') {
			categories.add(emoji.category);
		}
	}
	return markRaw([...Array.from(categories), null]);
});

export const customEmojisMap = new Map<string, Misskey.entities.EmojiSimple>();
watch(customEmojis, emojis => {
	customEmojisMap.clear();
	for (const emoji of emojis) {
		customEmojisMap.set(emoji.name, emoji);
	}
}, { immediate: true });

const customEmojiNames = computed(() => new Set(customEmojis.value.map(emoji => emoji.name)));

/**
 * Reports whether this server has the custom emoji.
 */
export function hasCustomEmoji(name: string): boolean {
	// Elythia (#4604): customEmojisMap は変更を追えないので、描画から呼ぶとあとから
	// 届いた一覧が反映されない。computed を通し、呼んだ描画だけを描き直させる。
	return customEmojiNames.value.has(name);
}

// Elythia (#4586): 絵文字のイベントは 1 件ずつ届く。そのたびに一覧の全体を IndexedDB へ書くと、
// まとめて追加したときに同じ書き込みが件数ぶん走る。最初の 1 件はすぐ書き、続いたぶんは
// 少し待って最後の一覧だけを書く。最初から待つと、その間にページを読み込み直したときに
// 書かれず、次に一覧を取り直す 1 時間後まで、追加した絵文字が出ない。
const SAVE_DELAY = 1000;
let saveTimer: number | null = null;
let unsaved = false;

function saveNow() {
	unsaved = false;
	set('emojis', customEmojis.value);
}

function saveSoon() {
	if (saveTimer != null) {
		unsaved = true;
		return;
	}
	saveNow();
	saveTimer = window.setTimeout(() => {
		saveTimer = null;
		if (unsaved) saveSoon();
	}, SAVE_DELAY);
}

// 閉じるとタイマーは動かないので、隠れるときに書いておく
window.document.addEventListener('visibilitychange', () => {
	if (window.document.visibilityState === 'hidden' && unsaved) saveNow();
});

export function addCustomEmoji(emoji: Misskey.entities.EmojiSimple) {
	customEmojis.value = [emoji, ...customEmojis.value];
	saveSoon();
}

export function updateCustomEmojis(emojis: Misskey.entities.EmojiSimple[]) {
	const emojisByName = new Map<string, Misskey.entities.EmojiSimple>();
	for (const emoji of emojis) {
		if (!emojisByName.has(emoji.name)) {
			emojisByName.set(emoji.name, emoji);
		}
	}
	customEmojis.value = customEmojis.value.map(item => emojisByName.get(item.name) ?? item);
	saveSoon();
}

export function removeCustomEmojis(emojis: Misskey.entities.EmojiSimple[]) {
	const emojiNames = new Set(emojis.map(emoji => emoji.name));
	customEmojis.value = customEmojis.value.filter(item => !emojiNames.has(item.name));
	saveSoon();
}

type EmojisResponse = { emojis: Misskey.entities.EmojiSimple[] };

declare global {
	interface Window {
		/** The /api/emojis request started by public/loader/boot.js. Resolves to null when it was not sent or failed. */
		__elythia_emojis_prefetch__?: Promise<EmojisResponse | null>;
	}
}

/**
 * Takes the /api/emojis request that boot.js started, at most once.
 */
function takePrefetchedEmojis(): Promise<EmojisResponse | null> | undefined {
	const prefetch = window.__elythia_emojis_prefetch__;
	// 1 回だけ使う。残すと、1 時間後の取り直しに起動時の古い応答を渡してしまう
	delete window.__elythia_emojis_prefetch__;
	return prefetch;
}

export async function fetchCustomEmojis(force = false, prefetched?: Promise<EmojisResponse | null>) {
	const now = Date.now();

	let res;
	if (force) {
		res = await misskeyApi('emojis', {});
	} else {
		const lastFetchedAt = await get('lastEmojisFetchedAt');
		if (lastFetchedAt && (now - lastFetchedAt) < 1000 * 60 * 60) return;
		// boot.js が先に始めた要求があれば使う (#3993)。失敗 (null) なら今までどおり要求する
		res = (prefetched ? await prefetched : null) ?? await misskeyApiGet('emojis', {});
	}

	customEmojis.value = res.emojis;
	saveNow();
	set('lastEmojisFetchedAt', now);
}

/**
 * Refreshes the custom emoji list while the client boots.
 * Waits for the request only when there is no cached list.
 * Uses the request that boot.js started early, if any.
 */
export async function refreshCustomEmojisOnBoot(): Promise<void> {
	// Elythia: 手元 (IndexedDB) に一覧があるときは、/api/emojis の応答を待たずに画面を出す (#3613)。
	// 取得は裏で続け、返ってきたら customEmojis を差し替える。描いてある絵文字 (MkCustomEmoji) と
	// リアクションのチップは customEmojis を読んでいるので、差し替えに追従する。
	// 一覧が空 (初回や消去の後) のときだけ、絵文字が名前のまま出ないよう待つ。
	const pending = fetchCustomEmojis(false, takePrefetchedEmojis()).catch(() => { /* empty */ });
	if (customEmojis.value.length === 0) await pending;
}

let cachedTags: string[] | null = null;
export function getCustomEmojiTags() {
	if (cachedTags) return cachedTags;

	const tags = new Set<string>();
	for (const emoji of customEmojis.value) {
		for (const tag of emoji.aliases) {
			tags.add(tag);
		}
	}
	const res = Array.from(tags);
	cachedTags = res;
	return res;
}
