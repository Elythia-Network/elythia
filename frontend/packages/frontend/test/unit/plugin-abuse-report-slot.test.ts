/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, describe, expect, it, vi } from 'vitest';
import { nextTick } from 'vue';
import { cleanup, render } from '@testing-library/vue';
import MkAbuseReport from '@/components/MkAbuseReport.vue';
import { _resetSlotsForTest, abuseReportSlotContext, launchServerPlugins } from '@/plugin-api.js';
import type { SlotContext } from '@/plugin-api.js';

// カードは対象と通報者のページを入れ子のルーターで描く。枠の検査には要らないので差し替える。
vi.mock('@/router.js', () => ({ createRouter: () => ({ init: () => {} }) }));
vi.mock('@/components/global/RouterView.vue', () => ({ default: { render: () => null } }));
vi.mock('@/os.js', async (importOriginal) => ({
	...await importOriginal<typeof import('@/os.js')>(),
	apiWithDialog: vi.fn(async () => {}),
}));

// 管理画面の API が返す通報の形 (使わない値も含めて渡す)。
const report = {
	id: 'r1',
	createdAt: '2026-12-09T00:00:00.000Z',
	comment: 'secret comment',
	moderationNote: 'secret note',
	resolved: false,
	resolvedAs: null,
	reporterId: 'u-reporter',
	targetUserId: 'u-target',
	assigneeId: null,
	forwarded: false,
	reporter: { id: 'u-reporter', username: 'a', host: null },
	targetUser: { id: 'u-target', username: 'b', host: 'remote.example' },
	assignee: null,
} as const;

describe('abuseReportSlotContext (#3183)', () => {
	it('hands only the id, the users and the state to plugins', () => {
		// 本文やモデレーションノート、利用者の詳細はプラグインへ渡さない
		expect(abuseReportSlotContext(report)).toStrictEqual({
			report: {
				id: 'r1',
				targetUserId: 'u-target',
				reporterId: 'u-reporter',
				resolved: false,
				resolvedAs: null,
			},
		});
	});

	it('carries how a resolved report was resolved', () => {
		expect(abuseReportSlotContext({ ...report, resolved: true, resolvedAs: 'reject' }).report).toStrictEqual({
			id: 'r1',
			targetUserId: 'u-target',
			reporterId: 'u-reporter',
			resolved: true,
			resolvedAs: 'reject',
		});
	});

	it('turns a missing resolvedAs into null', () => {
		const { resolvedAs: _, ...withoutResolvedAs } = report;
		expect(abuseReportSlotContext(withoutResolvedAs).report?.resolvedAs).toBeNull();
	});
});

describe('MkAbuseReport mounts the admin:abuse-report slot (#3183)', () => {
	afterEach(() => {
		cleanup();
		_resetSlotsForTest();
	});

	it('hands the slot the narrowed report, not the whole one', async () => {
		const received: SlotContext[] = [];
		await launchServerPlugins([{
			name: 'triage',
			setup(host) {
				host.slot('admin:abuse-report', (_el, ctx) => {
					received.push(ctx);
				});
			},
		}]);
		// 通知から 1 件を開いたときと同じく、畳まずに描画する (本体がすぐ描かれる)
		render(MkAbuseReport, { props: { report: report as never, collapsible: false } });
		await nextTick();
		// カードが report をそのまま渡すと、本文やモデレーションノートまで届く
		expect(received).toStrictEqual([abuseReportSlotContext(report)]);
	});
});
