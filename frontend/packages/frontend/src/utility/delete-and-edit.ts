/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

/** What the post form holds, for deciding whether closing it loses anything. */
export type DeleteAndEditFormState = {
	posted: boolean;
	text: string;
	useCw: boolean;
	cw: string | null;
	fileCount: number;
	hasPoll: boolean;
	uploadingCount: number;
};

/**
 * Reports whether closing a post form opened by "delete and edit" would lose
 * content (#4471).
 *
 * 削除して編集は、元のノートの削除を送るのと同時にフォームを開く。何も変えずに閉じると下書きにも
 * 残らない (下書きの監視は元の内容を入れた後に始まる) ので、閉じる前に確かめるかを
 * これで決める。投稿した後と、何も書いていないフォームは確かめない。送信中は確かめる
 * (閉じた後で送信が失敗すると、フォームも下書きも無くなる)。
 */
export function deleteAndEditHasContent(s: DeleteAndEditFormState): boolean {
	if (s.posted) return false;
	return s.text.trim() !== ''
		|| (s.useCw && (s.cw ?? '').trim() !== '')
		|| s.fileCount > 0
		|| s.hasPoll
		|| s.uploadingCount > 0;
}
