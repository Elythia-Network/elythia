/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { apiUrl } from '@@/js/config.js';
import type * as Misskey from 'misskey-js';
import { i18n } from '@/i18n.js';

/**
 * Uploads the picture of a finished game to the drive. Rejects with a message
 * to show when it could not be stored.
 */
export async function uploadGameImage(blob: Blob, token: string, folderId: string | null): Promise<Misskey.entities.DriveFile> {
	const formData = new FormData();
	// 認証に使う i は、ファイルより前に送る (サーバーはファイルより後ろの i を読まない)。
	formData.append('i', token);
	formData.append('file', blob);
	formData.append('name', `bubble-game-${Date.now()}.png`);
	formData.append('isSensitive', 'false');
	if (folderId) formData.append('folderId', folderId);

	let status = 0;
	try {
		const res = await window.fetch(apiUrl + '/drive/files/create', { method: 'POST', body: formData });
		status = res.status;
		if (res.ok) return await res.json();
	} catch {
		// 通信の失敗。下でまとめて伝える。
	}
	throw status === 503 ? i18n.ts._elythiaUpload.busy : i18n.ts.somethingHappened;
}

/** Loads an image, and rejects when it cannot be fetched. */
export function loadImage(url: string): Promise<HTMLImageElement> {
	return new Promise((resolve, reject) => {
		const img = new Image();
		img.addEventListener('load', () => resolve(img));
		img.addEventListener('error', () => reject(new Error(`failed to load ${url}`)));
		img.src = url;
	});
}
