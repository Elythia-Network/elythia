/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { cleanup, fireEvent, render, waitFor } from '@testing-library/vue';
import { defineComponent, h, nextTick, reactive, Suspense } from 'vue';
import type { Component } from 'vue';

const m = vi.hoisted(() => ({
	api: vi.fn(),
	me: {
		id: 'me', username: 'me', name: null, host: null, emojis: {}, avatarDecorations: [], notificationRecieveConfig: {},
		policies: { chatAvailability: 'available', avatarDecorationLimit: 1, userEachUserListsLimit: 50 },
	},
}));

vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi: m.api, misskeyApiGet: m.api }));
vi.mock('@/i.js', () => ({ $i: m.me, iAmModerator: false, iAmAdmin: false, ensureSignin: () => m.me }));
// 図そのものは描かない。canvas が出ることだけを見る
vi.mock('chart.js', () => ({ Chart: class { destroy() {} } }));
vi.mock('@/utility/init-chart.js', () => ({ initChart: () => {} }));
vi.mock('@/composables/use-chart-tooltip.js', () => ({ useChartTooltip: () => ({ handler: () => {} }) }));
vi.mock('@/pages/chat/XRoom.vue', () => ({ default: { props: ['room'], template: '<i data-testid="content"/>' } }));
vi.mock('@/pages/chat/XMessage.vue', () => ({ default: { template: '<i data-testid="content"/>' } }));
vi.mock('@/pages/settings/avatar-decoration.decoration.vue', () => ({ default: { template: '<i data-testid="content"/>' } }));
vi.mock('@/pages/settings/notifications.notification-config.vue', () => ({ default: { props: ['userLists'], template: '<i data-testid="content" :data-lists="userLists.length"/>' } }));

const slots = { template: '<div><slot name="label"/><slot/></div>' };
// 読み込むと画面と関係の無い依存まで引き込む部品は、モジュールごと差し替える
for (const name of [
	'MkButton', 'MkInput', 'MkSwitch', 'MkTextarea', 'MkRadios', 'MkInfo', 'MkFolder', 'MkFoldableSection', 'MkContainer',
	'MkUserCardMini', 'MkDriveFileThumbnail', 'MkFeatureBanner', 'MkPushNotificationAllowButton', 'form/link', 'form/section',
]) {
	vi.doMock(`@/components/${name}.vue`, () => ({ default: slots }));
}
vi.doMock('@/components/MkSelect.vue', () => ({ default: { props: ['modelValue', 'items'], emits: ['update:modelValue'], computed: { other() { return (this as any).items.find((i: any) => i.value !== (this as any).modelValue).value; } }, template: '<button data-testid="filter" @click="$emit(\'update:modelValue\', other)"/>' } }));
vi.doMock('@/components/MkPagination.vue', () => ({ default: { template: '<i data-testid="content"/>' } }));
vi.doMock('@/components/MkNoteMediaGrid.vue', () => ({ default: { template: '<i data-testid="content"/>' } }));

const stubs = {
	MkLoading: { template: '<i data-testid="loading"/>' },
	MkError: { emits: ['retry'], template: '<button data-testid="error" @click="$emit(\'retry\')"/>' },
	MkResult: { props: ['type'], template: '<i data-testid="result"/>' },
	PageWithHeader: { props: ['actions'], template: '<div><button v-for="a in actions" data-testid="action" :disabled="a.disabled"/><slot/></div>' },
	// ビルドが足す children という prop を、読み取り専用の DOM の属性へ流さない
	SearchMarker: { ...slots, inheritAttrs: false }, SearchLabel: slots, SearchText: slots, MkAvatar: true, MkUserName: true, MkTime: true, MkA: true,
};
const failure = { code: 'INTERNAL_ERROR', id: 'x', message: 'x' };
const callsOf = (endpoint: string) => m.api.mock.calls.filter(c => c[0] === endpoint).length;

/** Answers one endpoint with the handler. The others (made by imported modules) get an empty answer. */
function answer(endpoint: string, handler: (params: any) => unknown) {
	m.api.mockImplementation(async (e: string, params: unknown) => e === endpoint ? await handler(params) : []);
}

function mount(component: Component, props: Record<string, unknown> = {}) {
	return render(defineComponent({
		// render は最初の描画の後に根の要素を付け替えるので、div が無いと、await で待つ画面の中身が外れた要素へ描かれる
		render: () => h('div', [h(Suspense, null, { default: () => h(component, props) })]),
	}), { global: { stubs, directives: { panel: {}, tooltip: {}, anim: {}, adaptiveBorder: {} } } });
}

// 画面はテストの中で初めて読み込む。混んだ CI では、変換だけで既定の 5 秒を超えうる
vi.setConfig({ testTimeout: 30000 });

beforeEach(() => {
	m.api.mockReset();
});
afterEach(cleanup);

const room = { id: 'r', name: 'r' };
const announcement = (id: string) => ({ id, title: id, text: '', icon: 'info', display: 'normal', isActive: true, autoArchiveAt: null, reads: 0 });

describe('a page whose request failed', () => {
	test.each<[string, string, () => Promise<{ default: Component }>, Record<string, unknown>, unknown, string]>([
		['chat/home.ownedRooms', 'chat/rooms/owned', () => import('@/pages/chat/home.ownedRooms.vue'), {}, [room], '[data-testid=content]'],
		['chat/home.joiningRooms', 'chat/rooms/joining', () => import('@/pages/chat/home.joiningRooms.vue'), {}, [{ id: 'm', room }], '[data-testid=content]'],
		['chat/home.invitations', 'chat/rooms/invitations/inbox', () => import('@/pages/chat/home.invitations.vue'), {}, [{ id: 'i', createdAt: '2026-12-31T00:00:00.000Z', room: { ...room, owner: m.me, description: '' } }], 'hr'],
		['chat/message', 'chat/messages/show', () => import('@/pages/chat/message.vue'), { messageId: 'x' }, { id: 'x' }, '[data-testid=content]'],
		['settings/avatar-decoration', 'get-avatar-decorations', () => import('@/pages/settings/avatar-decoration.vue'), {}, [{ id: 'd', name: 'd', url: '', category: null, roleIdsThatCanBeUsedThisDecoration: [] }], '[data-testid=content]'],
		['settings/drive-cleaner', 'drive', () => import('@/pages/settings/drive-cleaner.vue'), {}, { capacity: 1, usage: 0 }, '[data-testid=content]'],
		['settings/notifications', 'users/lists/list', () => import('@/pages/settings/notifications.vue'), {}, [{ id: 'l', name: 'l' }], '[data-lists="1"]'],
		['my-lists/list', 'users/lists/show', () => import('@/pages/my-lists/list.vue'), { listId: 'l' }, { id: 'l', name: 'l', isPublic: false, userIds: [] }, '[data-testid=content]'],
		['user/index.files', 'users/notes', () => import('@/pages/user/index.files.vue'), { user: { id: 'u' } }, [{ id: 'n' }], '[data-testid=content]'],
		['admin/announcements', 'admin/announcements/list', () => import('@/pages/admin/announcements.vue'), {}, [announcement('a')], '[helptext]'],
		['MkRetentionHeatmap', 'retention', () => import('@/components/MkRetentionHeatmap.vue'), {}, [{ createdAt: '2026-12-31T00:00:00.000Z', users: 1, data: {} }], 'canvas'],
	])('%s shows an error, and its content after a retry', async (_name, endpoint, load, props, response, content) => {
		let broken = true;
		answer(endpoint, async () => {
			await new Promise(resolve => window.setTimeout(resolve, 10));
			if (broken) throw failure;
			return response;
		});
		const view = mount((await load()).default, props);

		const retry = await waitFor(() => view.getByTestId('error'));
		expect(callsOf(endpoint)).toBe(1);
		expect(view.queryByTestId('loading')).toBeNull();
		expect(view.queryByTestId('result')).toBeNull();

		// やり直しも失敗したら、またエラーを出す
		await fireEvent.click(retry);
		expect(callsOf(endpoint)).toBe(2);
		expect(view.queryByTestId('error')).toBeNull();
		expect(view.queryByTestId('loading')).not.toBeNull();
		await waitFor(() => expect(view.queryByTestId('error')).not.toBeNull());
		expect(view.queryByTestId('loading')).toBeNull();

		broken = false;
		await fireEvent.click(view.getByTestId('error'));
		await waitFor(() => expect(view.container.querySelector(content)).not.toBeNull());
		expect(view.queryByTestId('error')).toBeNull();
		expect(view.queryByTestId('loading')).toBeNull();
	});
});

test('the notification settings keep the parts that do not need the lists', async () => {
	answer('users/lists/list', () => { throw failure; });
	const view = mount((await import('@/pages/settings/notifications.vue')).default);
	await waitFor(() => view.getByTestId('error'));
	expect(view.container.textContent).toContain((await import('@/i18n.js')).i18n.ts._notification.sendTestNotification);
});

/** Makes every request wait until the test settles it. */
function deferRequests(endpoint: string) {
	const pending: { params: any; resolve: (v: unknown) => void; reject: (e: unknown) => void }[] = [];
	answer(endpoint, params => new Promise((resolve, reject) => {
		pending.push({ params, resolve, reject });
	}));
	return pending;
}
const settle = async () => {
	await new Promise(r => window.setTimeout(r, 0));
	await nextTick();
};

test.each(['failure', 'answer'])('the list page ignores a late %s for the previous list', async (kind) => {
	const pending = deferRequests('users/lists/show');
	const props = reactive({ listId: 'a' });
	const view = mount((await import('@/pages/my-lists/list.vue')).default, props);
	props.listId = 'b';
	await settle();
	expect(pending.map(p => p.params.listId)).toEqual(['a', 'b']);

	if (kind === 'failure') pending[0].reject(failure);
	else pending[0].resolve({ id: 'a', name: 'a', isPublic: false, userIds: [] });
	await settle();
	expect(view.queryByTestId('error')).toBeNull();
	expect(view.queryByTestId('content')).toBeNull();

	pending[1].resolve({ id: 'b', name: 'b', isPublic: false, userIds: [] });
	await waitFor(() => view.getByTestId('content'));

	// 読めなかったリストへ移ったら、前のリストを残さない
	props.listId = 'c';
	await settle();
	pending[2].reject(failure);
	await waitFor(() => view.getByTestId('error'));
	expect(view.queryByTestId('content')).toBeNull();
	expect(view.queryByTestId('action')).toBeNull();
});

test('the announcement list offers a retry when loading more fails', async () => {
	let broken = false;
	answer('admin/announcements/list', (params: { untilId?: string }) => {
		if (params.untilId == null) return [announcement('a')];
		if (broken) throw failure;
		return [announcement('b')];
	});
	const view = mount((await import('@/pages/admin/announcements.vue')).default);
	const { i18n } = await import('@/i18n.js');
	const more = await waitFor(() => view.getByText(i18n.ts.more));

	broken = true;
	await fireEvent.click(more);
	const retry = await waitFor(() => view.getByTestId('error'));
	expect(view.queryByTestId('loading')).toBeNull();
	// 読めていた分は残す
	expect(view.getByText('a')).toBeTruthy();

	broken = false;
	await fireEvent.click(retry);
	await waitFor(() => view.getByText('b'));
	expect(view.queryByTestId('error')).toBeNull();
	expect(view.getByText(i18n.ts.more)).toBeTruthy();
});

test('announcements cannot be added until the list is loaded', async () => {
	const pending = deferRequests('admin/announcements/list');
	const view = mount((await import('@/pages/admin/announcements.vue')).default);
	await waitFor(() => expect(pending.length).toBe(1));
	const add = () => view.getByTestId('action') as HTMLButtonElement;
	expect(add().disabled).toBe(true);
	pending[0].reject(failure);
	const retry = await waitFor(() => view.getByTestId('error'));
	expect(add().disabled).toBe(true);

	await fireEvent.click(retry);
	expect(add().disabled).toBe(true);
	pending[1].resolve([]);
	await waitFor(() => expect(add().disabled).toBe(false));
});

test.each(['failure', 'answer'])('the announcement list ignores a late %s to an earlier request', async (kind) => {
	const pending = deferRequests('admin/announcements/list');
	const view = mount((await import('@/pages/admin/announcements.vue')).default);
	await waitFor(() => expect(pending.length).toBe(1));
	await fireEvent.click(view.getByTestId('filter'));
	await waitFor(() => expect(pending.map(p => p.params.status)).toEqual(['active', 'archived']));

	pending[1].resolve([announcement('new')]);
	await waitFor(() => view.getByText('new'));
	if (kind === 'failure') pending[0].reject(failure);
	else pending[0].resolve([announcement('old')]);
	await settle();
	expect(view.queryByTestId('error')).toBeNull();
	expect(view.getByText('new')).toBeTruthy();
});

test.each(['failure', 'answer'])('the drive cleaner ignores a late %s to an earlier request', async (kind) => {
	const pending = deferRequests('drive');
	const view = mount((await import('@/pages/settings/drive-cleaner.vue')).default);
	await waitFor(() => expect(pending.length).toBe(1));
	await fireEvent.click(view.getByTestId('filter'));
	await waitFor(() => expect(pending.length).toBe(2));

	if (kind === 'failure') pending[0].reject(failure);
	else pending[0].resolve({ capacity: 1, usage: 0 });
	await settle();
	expect(view.queryByTestId('error')).toBeNull();
	expect(view.queryByTestId('loading')).not.toBeNull();

	pending[1].resolve({ capacity: 1, usage: 0 });
	await waitFor(() => view.getByTestId('content'));
});

test.each(['failure', 'answer'])('the announcement list ignores a late %s to "more" after the filter changed', async (kind) => {
	const pending = deferRequests('admin/announcements/list');
	const view = mount((await import('@/pages/admin/announcements.vue')).default);
	await waitFor(() => expect(pending.length).toBe(1));
	pending[0].resolve([announcement('a')]);
	const { i18n } = await import('@/i18n.js');
	await fireEvent.click(await waitFor(() => view.getByText(i18n.ts.more)));
	expect(pending[1].params.untilId).toBe('a');
	await fireEvent.click(view.getByTestId('filter'));
	await waitFor(() => expect(pending.length).toBe(3));
	pending[2].resolve([announcement('archived')]);
	await waitFor(() => view.getByText('archived'));
	expect(view.queryByTestId('loading')).toBeNull();

	// 前の一覧の続きが終わっていなくても、新しい一覧の続きを読める
	await fireEvent.click(view.getByText(i18n.ts.more));
	expect(pending[3].params).toMatchObject({ status: 'archived', untilId: 'archived' });

	if (kind === 'failure') pending[1].reject(failure);
	else pending[1].resolve([announcement('b')]);
	await settle();
	expect(view.queryByTestId('error')).toBeNull();
	expect(view.queryByTestId('loading')).not.toBeNull();
	expect(view.queryByText('b')).toBeNull();

	pending[3].resolve([]);
	await waitFor(() => expect(view.queryByTestId('loading')).toBeNull());
});

test('loading more works when there are no announcements', async () => {
	answer('admin/announcements/list', () => []);
	const view = mount((await import('@/pages/admin/announcements.vue')).default);
	const { i18n } = await import('@/i18n.js');
	await fireEvent.click(await waitFor(() => view.getByText(i18n.ts.more)));
	await waitFor(() => expect(callsOf('admin/announcements/list')).toBe(2));
	await waitFor(() => expect(view.queryByTestId('loading')).toBeNull());
});

test('pressing "more" twice sends one request', async () => {
	const pending = deferRequests('admin/announcements/list');
	const view = mount((await import('@/pages/admin/announcements.vue')).default);
	await waitFor(() => expect(pending.length).toBe(1));
	pending[0].resolve([announcement('a')]);
	const { i18n } = await import('@/i18n.js');
	const more = await waitFor(() => view.getByText(i18n.ts.more));
	await fireEvent.click(more);
	await fireEvent.click(more);
	expect(pending.length).toBe(2);
});
