/*
 * SPDX-FileCopyrightText: syuilo and misskey-project
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

/**
 * The placement values of one avatar decoration, as stored by i/update and
 * returned by the packer. `scale` (#2975) and `opacity` (#4262) are Elythia
 * additions; every value may be missing.
 */
export type AvatarDecorationPlacement = {
	angle?: number;
	flipH?: boolean;
	offsetX?: number;
	offsetY?: number;
	scale?: number;
	opacity?: number;
};

/**
 * Builds the inline style of one decoration's anchor in MkAvatar and EmAvatar.
 *
 * 変換の基準はアイコンの枠 (#4262、cheripia と同じ描き方)。画像はアイコンの
 * 2 倍の大きさで枠の中央に置くので、保存値の単位 (画像の大きさ = 1) のまま
 * 使えるのは angle と scale だけで、offset は 200% を掛けてアイコンの枠の
 * 割合に直す。縦長・横長の画像では、縦の基準が画像の高さからアイコンの高さに
 * 変わる。既定の値 (0 / false / 1) では、その項目を付けない。
 */
export function avatarDecorationStyle(decoration: AvatarDecorationPlacement): {
	rotate: string | undefined;
	scale: string | undefined;
	translate: string | undefined;
	opacity: number | undefined;
} {
	const angle = decoration.angle ?? 0;
	// **無ければ 1** — upstream と同じ大きさになる。backend が受け付ける範囲は
	// 0.1〜1.5 (#4262)。
	const size = typeof decoration.scale === 'number' && decoration.scale > 0 ? decoration.scale : 1;
	const scaleX = decoration.flipH ? -size : size;
	const offsetX = decoration.offsetX ?? 0;
	const offsetY = decoration.offsetY ?? 0;
	const opacity = typeof decoration.opacity === 'number' ? decoration.opacity : 1;
	return {
		rotate: angle === 0 ? undefined : `${angle * 360}deg`,
		scale: scaleX === 1 && size === 1 ? undefined : `${scaleX} ${size}`,
		translate: offsetX === 0 && offsetY === 0 ? undefined : `${offsetX * 200}% ${offsetY * 200}%`,
		opacity: opacity === 1 ? undefined : opacity,
	};
}
