/*
 * SPDX-FileCopyrightText: syuilo and misskey-project
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { unisonReload } from '@/utility/unison-reload.js';
import { misskeyApiGet } from '@/utility/misskey-api.js';
import * as os from '@/os.js';
import { miLocalStorage } from '@/local-storage.js';
import { fetchCustomEmojis } from '@/custom-emojis.js';
import { fetchInstance } from '@/instance.js';
import { clearAppliedThemeCache } from '@/theme.js';
import { i18n } from '@/i18n.js';

export async function clearCache() {
	const closeWaiting = os.waiting();
	// Elythia (#4668): instance は先に消さず、下の fetchInstance の成功で上書きする。先に消すと、
	// 取り直しに失敗した後、サーバーが meta を読めない間の再読み込みで、サーバーの情報が空になる
	miLocalStorage.removeItem('instanceCachedAt');
	miLocalStorage.removeItem('emojis');
	miLocalStorage.removeItem('lastEmojisFetchedAt');
	clearAppliedThemeCache();
	await misskeyApiGet('clear-browser-cache', {}).catch(() => {
		// ignore
	});
	try {
		await fetchInstance(true);
		await fetchCustomEmojis(true);
	} catch (err) {
		// Elythia (#4668): 待機の表示を閉じないと、ページ全体が操作できないまま残る。
		// 絵文字の古い一覧は端末に残っていて、読み込み直しても消えないので、再読み込みはしない
		console.error(err);
		closeWaiting();
		await os.alert({
			type: 'error',
			title: i18n.ts.clearCache,
			text: i18n.ts.somethingHappened,
		});
		return;
	}
	unisonReload();
}
