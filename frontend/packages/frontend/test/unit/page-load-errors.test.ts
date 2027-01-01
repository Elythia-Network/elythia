/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, beforeEach, describe, expect, onTestFinished, test, vi } from 'vitest';
import { cleanup, fireEvent, render, waitFor } from '@testing-library/vue';
import { defineAsyncComponent, defineComponent, h, nextTick, onActivated, onMounted, onUnmounted, ref, watch } from 'vue';
import type { Component } from 'vue';
// @ts-expect-error 本番用のビルドには型が無い
import { createApp as createProdApp, h as prodH, onErrorCaptured as prodOnErrorCaptured, Suspense as ProdSuspense } from 'vue/dist/vue.runtime.esm-browser.prod.js';

const m = vi.hoisted(() => ({
	// 読み込んだモジュールが、テストと関係なくAPIを呼ぶことがある
	api: vi.fn(async (_endpoint: string): Promise<unknown> => []),
	// 作ったばかりのアカウントにして、設定のバックアップの有無を調べる呼び出しを止める
	me: { id: 'me', username: 'me', isAdmin: true, policies: {}, createdAt: new Date().toISOString() },
}));

vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi: m.api, misskeyApiGet: m.api }));
vi.mock('@/i.js', () => ({ $i: m.me, iAmModerator: true, iAmAdmin: true, ensureSignin: () => m.me }));
vi.mock('@/utility/init-chart.js', () => ({ initChart: () => {} }));
vi.mock('@/router.js', async (original) => ({ ...(await original() as object), useRouter: () => ({ push() {}, replace() {} }) }));

import MkError from '@/components/global/MkError.vue';
import MkPageBoundary from '@/components/global/MkPageBoundary.vue';
import NestedRouterView from '@/components/global/NestedRouterView.vue';
import RouterView from '@/components/global/RouterView.vue';
import StackingRouterView from '@/components/global/StackingRouterView.vue';
import { rolesCache } from '@/cache.js';
import { prefer } from '@/preferences.js';
import { isSetupFailure } from '@/utility/setup-failure.js';

// 画面はテストの中で初めて読み込む。混んだ CI では、変換だけで既定の 5 秒を超えうる
vi.setConfig({ testTimeout: 30000 });

const failure = { code: 'INTERNAL_ERROR', id: 'x', message: 'x' };
const page = { template: '<i data-testid="content"/>' };
const slots = { template: '<div><slot/></div>' };
const stubs = {
	MkLoading: { template: '<i data-testid="loading"/>' },
	MkError: { name: 'MkError', emits: ['retry'], template: '<button data-testid="error" @click="$emit(\'retry\')"/>' },
	PageWithHeader: page,
	SearchMarker: { inheritAttrs: false, ...page },
	MkInput: page,
};
const captured: unknown[] = [];

function mount(root: () => ReturnType<typeof h>, extraStubs: Record<string, unknown> = {}) {
	return render(defineComponent({ render: () => h('div', [root()]) }), { global: {
		stubs: { ...stubs, ...extraStubs },
		directives: { panel: {}, tooltip: {}, anim: {}, adaptiveBorder: {} },
		config: { errorHandler: (e: unknown) => { captured.push(e); } },
	} });
}

/** A router that holds one route and can move to another. */
function fakeRouter(component: Component, props: Record<string, string> = {}, child = component) {
	const listeners: ((ev: { resolved: unknown }) => void)[] = [];
	let path = '/first';
	return {
		current: { route: { component, path }, props: new Map(Object.entries(props)), child: { route: { component: child, path }, props: new Map(Object.entries(props)) } },
		useListener(ev: string, f: (ev: { resolved: unknown }) => void) { if (ev === 'change') listeners.push(f); },
		getCurrentFullPath: () => path,
		replaceByPath() {},
		async go(to: string, target: Component, child?: Component) {
			path = to;
			for (const f of listeners) f({ resolved: { route: { component: target, path: to }, props: new Map(), child: child && { route: { component: child, path: to }, props: new Map() } } });
			await nextTick();
		},
	};
}

// 一覧の形の値は空、ほかは null で答える。画面が描かれるかどうかだけを見る
const lists = ['pinnedUsers', 'urlPreviewSensitiveList', 'federationHosts', 'sensitiveWords', 'prohibitedWords', 'prohibitedWordsForNameOfUser', 'hiddenTags', 'preservedUsernames', 'blockedHosts', 'mediaSilencedHosts', 'on'];
const answer = () => new Proxy([] as unknown[], {
	get(target, key) {
		if (key === 'then') return undefined;
		if (key in target) return Reflect.get(target, key);
		if (typeof key !== 'string' || key.startsWith('__')) return undefined;
		if (lists.includes(key)) return [];
		if (key === 'clientOptions') return {};
		return key === 'username' ? 'user' : null;
	},
});

beforeEach(() => {
	m.api.mockReset().mockResolvedValue([]);
	captured.length = 0;
	rolesCache.delete();
});

afterEach(cleanup);

describe('pages that wait for an API before they render', () => {
	test.each<[string, () => Promise<{ default: Component }>, string, Record<string, string>]>([
		['admin/settings', () => import('@/pages/admin/settings.vue'), 'admin/meta', {}],
		['admin/branding', () => import('@/pages/admin/branding.vue'), 'admin/meta', {}],
		['admin/moderation', () => import('@/pages/admin/moderation.vue'), 'admin/meta', {}],
		['admin/security', () => import('@/pages/admin/security.vue'), 'admin/meta', {}],
		['admin/email-settings', () => import('@/pages/admin/email-settings.vue'), 'admin/meta', {}],
		['admin/object-storage', () => import('@/pages/admin/object-storage.vue'), 'admin/meta', {}],
		['admin/external-services', () => import('@/pages/admin/external-services.vue'), 'admin/meta', {}],
		['admin/performance', () => import('@/pages/admin/performance.vue'), 'admin/meta', {}],
		['admin/roles', () => import('@/pages/admin/roles.vue'), 'admin/roles/list', {}],
		['admin/roles.role', () => import('@/pages/admin/roles.role.vue'), 'admin/roles/show', { id: 'r' }],
		['admin/roles.edit', () => import('@/pages/admin/roles.edit.vue'), 'admin/roles/show', { id: 'r' }],
		['admin/signup-applications', () => import('@/pages/admin/signup-applications.vue'), 'admin/signup-application/list', {}],
		['admin-user', () => import('@/pages/admin-user.vue'), 'admin/show-user', { userId: 'u' }],
		['flash/flash-edit', () => import('@/pages/flash/flash-edit.vue'), 'flash/show', { id: 'f' }],
		['settings/profiles', () => import('@/pages/settings/profiles.vue'), 'i/registry/keys', {}],
		['settings/webhook.edit', () => import('@/pages/settings/webhook.edit.vue'), 'i/webhooks/show', { webhookId: 'w' }],
	])('%s shows an error, and its content after a retry', async (_name, load, endpoint, props) => {
		let down = true;
		m.api.mockImplementation(async (e: string) => {
			if (down && e === endpoint) throw failure;
			return answer();
		});
		const router = fakeRouter((await load()).default, props);
		const r = mount(() => h(NestedRouterView, { router: router as never }));
		await r.findByTestId('error');
		expect(r.queryAllByTestId('content')).toHaveLength(0);
		expect(captured).toContain(failure);

		down = false;
		await fireEvent.click(r.getByTestId('error'));
		await waitFor(() => expect(r.queryAllByTestId('content').length).toBeGreaterThan(0));
		expect(r.queryByTestId('error')).toBeNull();
	});
});

describe.each<[string, Component]>([
	['RouterView', RouterView],
	['NestedRouterView', NestedRouterView],
	['StackingRouterView', StackingRouterView],
])('%s', (_name, view) => {
	test.each([['a page in the bundle', false], ['a page loaded on demand', true]])('%s: error, loading and content', async (_kind, lazy) => {
		const pending: { resolve: () => void; reject: (e: unknown) => void }[] = [];
		const target = defineComponent({
			async setup() {
				await new Promise<void>((resolve, reject) => { pending.push({ resolve, reject }); });
				return () => h('i', { 'data-testid': 'content' });
			},
		});
		const router = fakeRouter(lazy ? defineAsyncComponent(async () => target) : target);
		const r = mount(() => h(view, { router: router as never }));
		await waitFor(() => expect(pending).toHaveLength(1));
		expect(r.queryByTestId('loading')).not.toBeNull();

		pending[0].reject(failure);
		await fireEvent.click(await r.findByTestId('error'));
		await waitFor(() => expect(pending).toHaveLength(2));
		expect(r.queryByTestId('error')).toBeNull();
		expect(r.queryByTestId('loading')).not.toBeNull();

		pending[1].resolve();
		await r.findByTestId('content');
		expect(r.queryByTestId('loading')).toBeNull();
	});

	test('a page that throws in setup without waiting shows an error, and its content after a retry', async () => {
		// 最初から描くと、test-utils が mount の例外として投げ直す
		const router = fakeRouter({ render: () => h('i', { 'data-testid': 'first' }) });
		const r = mount(() => h(view, { router: router as never }));
		let down = true;
		const broken = defineComponent({ setup() { if (down) throw failure; return () => h('i', { 'data-testid': 'content' }); } });
		await router.go('/broken', broken, broken);
		await r.findByTestId('error');
		down = false;
		await fireEvent.click(r.getByTestId('error'));
		await r.findByTestId('content');
	});

	test('can leave a page that failed', async () => {
		const router = fakeRouter(defineComponent({ async setup() { throw failure; } }));
		const r = mount(() => h(view, { router: router as never }));
		await r.findByTestId('error');
		const second = { render: () => h('i', { 'data-testid': 'second' }) };
		await router.go('/second', second, second);
		await r.findByTestId('second');
		if (view !== StackingRouterView) expect(r.queryByTestId('error')).toBeNull();
	});
});

describe('RouterView', () => {
	test('a page that failed can be retried after coming back', async () => {
		let down = true;
		const target = defineComponent({ async setup() { await nextTick(); if (down) throw failure; return () => h('i', { 'data-testid': 'content' }); } });
		const router = fakeRouter(target);
		const r = mount(() => h(RouterView, { router: router as never }));
		await r.findByTestId('error');
		await router.go('/second', { render: () => h('i', { 'data-testid': 'second' }) });
		await r.findByTestId('second');
		down = false;
		await router.go('/first', target);
		await fireEvent.click(await r.findByTestId('error'));
		await r.findByTestId('content');
	});

	test('a retry does not push the previous pages out of the cache', async () => {
		// RouterView は部品の名前でキャッシュから外す。stub の名前が本物と合っているかを見る
		expect((MkError as { __name?: string }).__name).toBe(stubs.MkError.name);
		// テストの準備 (test/setup.unit.ts) の設定には無いので、既定の値を入れる
		prefer.s.numberOfPageCache = 3;
		onTestFinished(() => { delete (prefer.s as Partial<typeof prefer.s>).numberOfPageCache; });
		const created: string[] = [];
		const cached = (name: string) => defineComponent({ setup() { created.push(name); return () => h('i', { 'data-testid': name }); } });
		let down = true;
		const broken = defineComponent({ async setup() { await nextTick(); if (down) throw failure; return () => h('i', { 'data-testid': 'content' }); } });
		const [a, b] = [cached('a'), cached('b')];
		const router = fakeRouter(a);
		const r = mount(() => h(RouterView, { router: router as never }));
		await router.go('/b', b);
		await router.go('/broken', broken);
		await r.findByTestId('error');
		down = false;
		await fireEvent.click(r.getByTestId('error'));
		await r.findByTestId('content');
		await router.go('/first', a);
		await r.findByTestId('a');
		expect(created).toEqual(['a', 'b']);
	});

	// 管理画面から設定へ移る途中で、さらに別のページへ移ったとき。Suspense ごと作り直すと、中のページが後始末されないまま失われる
	test('an inner page survives when the outer page changes twice in a row', async () => {
		const log: string[] = [];
		const innerPage = defineComponent({ setup() { onMounted(() => { log.push('mounted'); }); onUnmounted(() => { log.push('unmounted'); }); return () => h('i', { 'data-testid': 'inner' }); } });
		const pendingPage = defineComponent({ async setup() { await new Promise(() => {}); } });
		const shell = { render: () => h(NestedRouterView, { router: router as never }) };
		const router = fakeRouter(shell, {}, innerPage);
		const r = mount(() => h(RouterView, { router: router as never }));
		await r.findByTestId('inner');
		await router.go('/other', pendingPage, pendingPage);
		await r.findByTestId('loading');
		await router.go('/second', { render: () => h('i', { 'data-testid': 'second' }) });
		await r.findByTestId('second');
		await router.go('/first', shell, innerPage);
		await r.findByTestId('inner');
		expect(log).toEqual(['mounted']);
	});

	test('keeps a loaded page while another one is shown', async () => {
		let created = 0;
		let activated = 0;
		const target = defineAsyncComponent(async () => defineComponent({
			async setup() {
				created++;
				const count = ref(0);
				onActivated(() => { activated++; });
				await nextTick();
				return () => h('button', { 'data-testid': 'content', onClick: () => { count.value++; } }, String(count.value));
			},
		}));
		const router = fakeRouter(target);
		const r = mount(() => h(RouterView, { router: router as never }));
		await fireEvent.click(await r.findByTestId('content'));
		await router.go('/second', { render: () => h('i', { 'data-testid': 'second' }) });
		await r.findByTestId('second');
		expect(r.queryByTestId('content')).toBeNull();
		await router.go('/first', target);
		expect((await r.findByTestId('content')).textContent).toBe('1');
		expect(r.queryByTestId('second')).toBeNull();
		expect([created, activated]).toEqual([1, 2]);
	});
});

describe('MkPageBoundary', () => {
	test('does not replace the page when something fails after it was rendered', async () => {
		const r = mount(() => h(MkPageBoundary, { component: { render: () => h('button', { 'data-testid': 'content', onClick: () => { throw failure; } }) } }));
		await fireEvent.click(await r.findByTestId('content'));
		expect(captured).toEqual([failure]);
		await nextTick();
		expect(r.queryByTestId('error')).toBeNull();
		expect(r.queryByTestId('content')).not.toBeNull();
	});

	test('does not replace the page when a watcher fails during setup', async () => {
		const waiting = defineComponent({
			async setup() {
				watch(ref(0), async () => { throw failure; }, { immediate: true });
				await new Promise(resolve => { window.setTimeout(resolve, 20); });
				return () => h('i', { 'data-testid': 'content' });
			},
		});
		const r = mount(() => h(MkPageBoundary, { component: waiting }));
		await r.findByTestId('content');
		expect(captured).toEqual([failure]);
		expect(r.queryByTestId('error')).toBeNull();
	});

	test.each<[string, Component, boolean, boolean]>([
		['RouterView', RouterView, false, false], ['RouterView, lazy', RouterView, true, false], ['RouterView, inner view', RouterView, true, true],
		['NestedRouterView', NestedRouterView, false, false], ['NestedRouterView, lazy', NestedRouterView, true, false], ['NestedRouterView, inner view', NestedRouterView, true, true],
	])('does not replace the page when a component in it fails (%s)', async (_name, view, lazy, nested) => {
		const broken = defineComponent({ async setup() { await nextTick(); throw failure; } });
		const outer = defineComponent({
			render: () => h('div', { 'data-testid': 'outer' }, [nested ? h(NestedRouterView, { router: fakeRouter(broken) as never }) : h(broken)]),
		});
		const r = mount(() => h(view, { router: fakeRouter(lazy ? defineAsyncComponent(async () => outer) : outer) as never }));
		await waitFor(() => expect(captured).toEqual([failure]));
		await r.findByTestId('outer');
		expect(r.queryAllByTestId('error')).toHaveLength(nested ? 1 : 0);
	});

	// 本番用のVueは、説明の代わりに番号の付いたURLを渡す。Vueを上げて形が変わったら、ここで気付く
	test('recognizes a setup failure in the production build of Vue', async () => {
		const infos: string[] = [];
		const inner = { setup: async () => { throw failure; } };
		const app = createProdApp({ setup() {
			prodOnErrorCaptured((_e: unknown, _i: unknown, info: string) => { infos.push(info); return false; });
			return () => prodH(ProdSuspense, null, { default: () => prodH(inner) });
		} });
		app.mount(window.document.createElement('div'));
		await waitFor(() => expect(infos).toHaveLength(1));
		expect(infos[0]).not.toBe('setup function');
		expect(isSetupFailure(infos[0])).toBe(true);
		app.unmount();
	});

	test('other failures are not setup failures', () => {
		expect(isSetupFailure('setup function')).toBe(true);
		expect(isSetupFailure('native event handler')).toBe(false);
		expect(isSetupFailure('https://vuejs.org/error-reference/#runtime-10')).toBe(false);
	});
});

describe('parts of a page', () => {
	test('the security page stays usable when the captcha settings cannot be read', async () => {
		let down = true;
		m.api.mockImplementation(async (e: string) => {
			if (e !== 'admin/captcha/current') return answer();
			if (down) throw failure;
			return { provider: 'none', hcaptcha: {}, mcaptcha: {}, recaptcha: {}, turnstile: {} };
		});
		const { default: security } = await import('@/pages/admin/security.vue');
		const r = mount(() => h(MkPageBoundary, { component: security }), {
			PageWithHeader: slots, SearchMarker: { inheritAttrs: false, template: '<div><slot :isParentOfTarget="false"/></div>' },
			MkFolder: { template: '<i data-testid="folder"/>' },
		});
		await r.findByTestId('error');
		const folders = r.getAllByTestId('folder').length;
		expect(folders).toBeGreaterThan(0);

		down = false;
		await fireEvent.click(r.getByTestId('error'));
		await waitFor(() => expect(r.queryAllByTestId('folder')).toHaveLength(folders + 1));
		expect(r.queryByTestId('error')).toBeNull();
	});

	const select = { props: ['modelValue', 'items'], template: '<i data-testid="select">{{ items.map(i => i.label).join() }}</i>' };

	test('the role condition shows an error in place of the roles, and the roles after a retry', async () => {
		let down = true;
		m.api.mockImplementation(async () => {
			if (down) throw failure;
			return [{ id: 'a', name: 'manual-role', target: 'manual' }, { id: 'b', name: 'conditional-role', target: 'conditional' }];
		});
		const { default: formula } = await import('@/pages/admin/RolesEditorFormula.vue');
		const r = mount(() => h(formula, { modelValue: { id: 'f', type: 'roleAssignedTo', roleId: 'a' } }), { MkSelect: select });
		expect(r.queryByTestId('loading')).not.toBeNull();
		await r.findByTestId('error');
		expect(r.getAllByTestId('select')).toHaveLength(1);
		expect(r.queryByTestId('loading')).toBeNull();

		down = false;
		await fireEvent.click(r.getByTestId('error'));
		await waitFor(() => expect(r.getAllByTestId('select')).toHaveLength(2));
		expect(r.getAllByTestId('select')[1].textContent).toBe('manual-role');
		expect(r.queryByTestId('error')).toBeNull();
	});

	test('the role condition shows the roles even when an older request fails', async () => {
		const pending: { resolve: (roles: unknown[]) => void; reject: (e: unknown) => void }[] = [];
		m.api.mockImplementation((e: string) => e === 'admin/roles/list' ? new Promise((resolve, reject) => { pending.push({ resolve, reject }); }) : Promise.resolve([]));
		const { default: formula } = await import('@/pages/admin/RolesEditorFormula.vue');
		const value = ref<Record<string, unknown>>({ id: 'f', type: 'roleAssignedTo', roleId: 'a' });
		const r = mount(() => h(formula, { modelValue: value.value as never }), { MkSelect: select });
		value.value = { id: 'f', type: 'isBot' };
		await nextTick();
		value.value = { id: 'f', type: 'roleAssignedTo', roleId: 'a' };
		await waitFor(() => expect(pending).toHaveLength(2));
		pending[0].reject(failure);
		await r.findByTestId('error');
		pending[1].resolve([{ id: 'a', name: 'manual-role', target: 'manual' }]);
		await waitFor(() => expect(r.getAllByTestId('select')).toHaveLength(2));
		expect(r.queryByTestId('error')).toBeNull();
	});

	test('other role conditions can be edited without the roles', async () => {
		m.api.mockRejectedValue(failure);
		const { default: formula } = await import('@/pages/admin/RolesEditorFormula.vue');
		const r = mount(() => h(formula, { modelValue: { id: 'f', type: 'notesMoreThanOrEq', value: 1 } }), { MkSelect: select });
		await nextTick();
		expect(r.queryByTestId('content')).not.toBeNull();
		expect(r.queryByTestId('error')).toBeNull();
		expect(m.api.mock.calls.filter(c => c[0] === 'admin/roles/list')).toHaveLength(0);
	});
});
