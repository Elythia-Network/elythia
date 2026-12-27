/*
 * SPDX-FileCopyrightText: syuilo and misskey-project
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// MFM の解析器を読む唯一の入口。frontend と frontend-embed は `@/utility/mfm.js` を、
// frontend-shared の描画 (mfm-renderer.ts) はこのモジュールを通す (eslint の
// no-restricted-imports とテストで強制している)。中身は Elythia の解析器
// @elythia-network/mfm (#3515)。hasEmoji (#4604) を渡さなければ、構文木は mfm-js 0.26.0 と同じ。
// 本家 2026.10.1 で MFM の描画が frontend-shared へ移ったので、入口もここへ移した。

import * as mfmParser from '@elythia-network/mfm';

export type {
	EmojiOptions,
	MfmBlock,
	MfmBold,
	MfmCenter,
	MfmCodeBlock,
	MfmEmojiCode,
	MfmFn,
	MfmHashtag,
	MfmInline,
	MfmInlineCode,
	MfmItalic,
	MfmLink,
	MfmMathBlock,
	MfmMathInline,
	MfmMention,
	MfmNode,
	MfmPlain,
	MfmQuote,
	MfmSearch,
	MfmSimpleNode,
	MfmSmall,
	MfmStrike,
	MfmText,
	MfmUnicodeEmoji,
	MfmUrl,
	NodeType,
} from '@elythia-network/mfm';

/**
 * Parses MFM like mfm-js's `parse`. With `opts.hasEmoji`, an existing custom
 * emoji directly followed by a letter or digit is read as an emoji.
 */
export function parse(input: string, opts?: Partial<{ nestLimit: number }> & mfmParser.EmojiOptions): mfmParser.MfmNode[] {
	// 知っている引数だけを渡す。nestLimit の 500 より大きい値は 500 として扱われる
	// (入れ子を再帰で読むため)。画面のコードは既定の 20 しか使わない。
	return mfmParser.parse(input, { nestLimit: opts?.nestLimit, hasEmoji: opts?.hasEmoji });
}

/**
 * Parses the simple MFM syntax like mfm-js's `parseSimple`. `opts` is that
 * of `parse`.
 */
export function parseSimple(input: string, opts?: mfmParser.EmojiOptions): mfmParser.MfmSimpleNode[] {
	return mfmParser.parseSimple(input, { hasEmoji: opts?.hasEmoji });
}

/**
 * Returns the `hasEmoji` option for a text by a user of `host` (null or
 * undefined: this server) that came with `emojiUrls`. `hasLocalEmoji` tells
 * whether this server has the emoji. undefined when nothing tells which emoji
 * a remote text may use.
 */
export function emojiLookup(
	host: string | null | undefined,
	emojiUrls: Record<string, string> | null | undefined,
	hasLocalEmoji: ((name: string) => boolean) | undefined,
): ((name: string) => boolean) | undefined {
	if (host == null) return hasLocalEmoji;
	if (emojiUrls == null) return undefined;
	return name => Object.hasOwn(emojiUrls, name);
}

/**
 * Collects the nodes for which `predicate` returns true, like mfm-js's
 * `extract`.
 */
export function extract(nodes: mfmParser.MfmNode[], predicate: (node: mfmParser.MfmNode) => boolean): mfmParser.MfmNode[] {
	return mfmParser.extract(nodes, predicate);
}
