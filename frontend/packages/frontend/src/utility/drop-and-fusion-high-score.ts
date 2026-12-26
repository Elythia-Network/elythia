/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { misskeyApi } from '@/utility/misskey-api.js';

/**
 * `known` is false when the read failed for any reason other than "no score
 * yet". A higher score may already be stored then.
 */
export type HighScore = { value: number | null; known: boolean };

/** Reads the high score of a game mode. */
export async function loadHighScore(gameMode: string): Promise<HighScore> {
	try {
		// レジストリの値の形は書いた側しか知らないので、ここで表明する (#3439)
		const value = await misskeyApi('i/registry/get', {
			scope: ['dropAndFusionGame'],
			key: 'highScore:' + gameMode,
		}) as number;
		return { value, known: true };
	} catch (err) {
		return { value: null, known: (err as { code?: string } | null)?.code === 'NO_SUCH_KEY' };
	}
}

/**
 * Stores the score of a finished game when it is the best one, and returns the
 * high score after that.
 *
 * 始めに読めなかったときは読み直してから比べる。それでも読めなければ、記録済みの
 * 得点の方が高いかもしれないので書かない。
 */
export async function saveHighScore(gameMode: string, score: number, current: HighScore): Promise<HighScore> {
	const known = current.known ? current : await loadHighScore(gameMode);
	if (!known.known || score <= (known.value ?? 0)) return known;
	misskeyApi('i/registry/set', {
		scope: ['dropAndFusionGame'],
		key: 'highScore:' + gameMode,
		value: score,
	});
	return { value: score, known: true };
}
