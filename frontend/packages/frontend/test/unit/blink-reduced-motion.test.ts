/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 未読の点滅 (_blinkingIndicator) が、「アニメーション」の設定と prefers-reduced-motion に従うことを固定する (#3594)。
// 設定に従わせるのは本家 2026.12.0 の形 (--MI-indicator-blink-iterations) で、prefers-reduced-motion は Elythia だけが見る。
// 点滅は CSS だけで動いているので、style.scss を実際にコンパイルした結果を見る。

import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, test } from 'vitest';
import * as sass from 'sass-embedded';

const srcDir = join(__dirname, '../../src/');
const BLINK_CLASS = '._blinkingIndicator';
const ITERATIONS_VAR = '--MI-indicator-blink-iterations';

function compileStyle(): string {
	return sass.compile(`${srcDir}style.scss`).css;
}

// `selector { body }` を、@media の中かどうかと一緒に抜き出す。
function blinkRules(css: string): { selector: string; body: string; media: string | null }[] {
	const rules: { selector: string; body: string; media: string | null }[] = [];
	const mediaRe = /@media([^{]+)\{((?:[^{}]*\{[^}]*\})*)\s*\}/g;
	for (const m of css.matchAll(mediaRe)) {
		for (const r of m[2].matchAll(/([^{}]+)\{([^}]*)\}/g)) {
			if (r[1].includes(BLINK_CLASS)) rules.push({ selector: r[1].trim(), body: r[2], media: m[1].trim() });
		}
	}
	const withoutMedia = css.replace(mediaRe, '');
	for (const r of withoutMedia.matchAll(/([^{}]+)\{([^}]*)\}/g)) {
		if (r[1].includes(BLINK_CLASS)) rules.push({ selector: r[1].trim(), body: r[2], media: null });
	}
	return rules;
}

describe('未読の点滅 (_blinkingIndicator)', () => {
	const rules = blinkRules(compileStyle());

	test('点滅の回数を、起動時に設定から決める変数で決める (本家の挙動)', () => {
		const base = rules.find(r => r.selector === BLINK_CLASS && r.media == null);
		expect(base?.body).toMatch(new RegExp(`animation:\\s*blink 1s var\\(${ITERATIONS_VAR}\\)`));
	});

	test('prefers-reduced-motion: reduce のときは止める', () => {
		const reduced = rules.find(r => r.selector === BLINK_CLASS && r.media === '(prefers-reduced-motion: reduce)');
		expect(reduced?.body).toMatch(/animation:\s*none/);
	});

	// CSS が見る変数を、起動時に設定から入れていること。名前がずれると黙って効かなくなる。
	test('起動時に設定から同じ名前の変数を入れる', () => {
		const boot = readFileSync(`${srcDir}boot/common.ts`, 'utf8');
		expect(boot).toMatch(new RegExp(`watch\\(prefer\\.r\\.animation,[\\s\\S]{0,200}setProperty\\('${ITERATIONS_VAR}', enabled \\? 'infinite' : '0'\\)[\\s\\S]{0,40}immediate: true`));
	});
});
