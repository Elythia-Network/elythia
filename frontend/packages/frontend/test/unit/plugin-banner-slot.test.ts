/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { defineComponent, h, nextTick } from 'vue';
import { parse } from 'vue/compiler-sfc';
import { NodeTypes } from '@vue/compiler-core';
import type { ElementNode, TemplateChildNode } from '@vue/compiler-core';
import { cleanup, render } from '@testing-library/vue';
import XPluginBanner from '@/ui/_common_/plugin-banner.vue';
import { _resetSlotsForTest, launchServerPlugins } from '@/plugin-api.js';

// ログインしているかを、帯を描く直前に切り替える。最初からログインした状態にすると、
// ほかのモジュールが読み込みのときに設定や API を読みに行く
const me = vi.hoisted(() => ({ value: null as unknown }));
vi.mock('@/i.js', async (importOriginal) => ({
	...await importOriginal<typeof import('@/i.js')>(),
	get $i() {
		return me.value;
	},
}));

async function registerBanner(): Promise<{ mounted: number }> {
	const count = { mounted: 0 };
	const Banner = defineComponent({
		mounted() {
			count.mounted++;
		},
		render: () => h('div', { 'data-testid': 'banner' }),
	});
	await launchServerPlugins([{
		name: 'matrix',
		setup(host) {
			host.slot('app:banner', { component: Banner });
		},
	}]);
	return count;
}

describe('the app:banner slot (#4493)', () => {
	afterEach(() => {
		cleanup();
		_resetSlotsForTest();
		me.value = null;
	});

	it('renders what plugins registered while signed in', async () => {
		const count = await registerBanner();
		me.value = { id: 'u1' };
		const { getByTestId } = render(XPluginBanner);
		await nextTick();
		expect(getByTestId('banner')).toBeTruthy();
		expect(count.mounted).toBe(1);
	});

	it('renders nothing while signed out', async () => {
		const count = await registerBanner();
		const { queryByTestId } = render(XPluginBanner);
		await nextTick();
		expect(queryByTestId('banner')).toBeNull();
		expect(count.mounted).toBe(0);
	});
});

// UI の枠を丸ごと描画すると、設定や API を読みに行く部品が多すぎるので、テンプレートを
// 構文で読んで、帯を置いた場所を確かめる
const ROUTER_VIEWS = new Set(['RouterView', 'StackingRouterView']);

// router-view と RouterView のどちらの書き方も同じ部品として扱う
function pascal(tag: string): string {
	return tag.replace(/(^|-)([a-z])/g, (_, _d: string, c: string) => c.toUpperCase());
}

// 条件で出たり出なかったりしないか (帯そのものか、それを包む要素に v-if / v-else-if /
// v-else / v-show / v-for がある。v-for は 0 回か何回も描かれる)
const CONDITIONAL_DIRECTIVES = new Set(['if', 'else-if', 'else', 'show', 'for']);
function isConditional(el: ElementNode): boolean {
	return el.props.some(p => p.type === NodeTypes.DIRECTIVE && CONDITIONAL_DIRECTIVES.has(p.name));
}

/**
 * Returns, for each XPluginBanner in the template, where it is: 'page' when a
 * router view encloses it, 'conditional' when it or an ancestor is conditional or
 * repeated (v-if / v-else-if / v-else / v-show / v-for),
 * 'frame' otherwise.
 */
function bannerPlacements(file: string): string[] {
	const { descriptor } = parse(readFileSync(join(__dirname, '../../src/ui', file), 'utf8'));
	const ast = descriptor.template?.ast;
	if (ast == null) throw new Error(`${file} has no template`);
	const out: string[] = [];
	const walk = (nodes: TemplateChildNode[], insidePage: boolean, conditional: boolean): void => {
		for (const node of nodes) {
			if (node.type !== NodeTypes.ELEMENT) continue;
			const el = node as ElementNode;
			const tag = pascal(el.tag);
			const cond = conditional || isConditional(el);
			if (tag === 'XPluginBanner') out.push(insidePage ? 'page' : cond ? 'conditional' : 'frame');
			walk(el.children, insidePage || ROUTER_VIEWS.has(tag), cond);
		}
	};
	walk(ast.children, false, false);
	return out;
}

describe('the signed-in UIs place the banner outside the page, unconditionally (#4493)', () => {
	// ページの外 (UI の枠) に置けば、ページを移っても帯は作り直されない。条件を付けると、
	// 端末の種類などで帯が出ない画面ができる (ログインしているかは帯の中で見る)
	for (const file of ['universal.vue', 'deck.vue', 'zen.vue']) {
		it(file, () => {
			expect(bannerPlacements(file)).toStrictEqual(['frame']);
		});
	}
});
