<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
	Elythia: 外向きの通信の経路の状態と件数 (#4358)。純正 backend にはこの endpoint が無い。
	管理者だけが開ける (プロキシのホストを出すので、モデレーターには出さない)。
-->
<template>
<PageWithHeader>
	<div class="_spacer" style="--MI_SPACER-w: 900px; --MI_SPACER-min: 16px; --MI_SPACER-max: 32px;">
		<div class="_gaps_m">
			<div :class="$style.caption">{{ i18n.ts._outbound.description }}</div>
			<div class="_buttons">
				<MkButton :disabled="busy" data-testid="outbound-reload" @click="load"><i class="ti ti-refresh"></i> {{ i18n.ts._outbound.reload }}</MkButton>
			</div>
			<MkInfo v-if="error !== null" warn>{{ i18n.ts._outbound.unavailable }} {{ error }}</MkInfo>
			<MkLoading v-else-if="status === null"/>
			<template v-else>
				<MkFolder :defaultOpen="true" data-testid="outbound-relay">
					<template #label>{{ i18n.ts._outbound.relay }}</template>
					<template v-if="status.relay.configured" #suffix>{{ status.relay.disabled ? i18n.ts._outbound.relayDisabled : i18n.ts._outbound.relayActive }}</template>
					<div v-if="!status.relay.configured" :class="$style.caption">{{ i18n.ts._outbound.relayNotConfigured }}</div>
					<div v-else class="_gaps_s">
						<div>{{ i18n.tsx._outbound.relayTodayCount({ count: number(status.relay.todayCount), limit: number(status.relay.dailyLimit) }) }}</div>
						<div v-if="status.relay.purposes.length > 0" data-testid="outbound-relay-purposes">
							<div :class="$style.sub">{{ i18n.ts._outbound.relayPurposes }}</div>
							<div v-for="pu in status.relay.purposes" :key="pu" :class="$style.row" data-testid="outbound-relay-purpose">
								<span :class="$style.name">{{ purposeLabel(pu) }}</span>
								<span>{{ status.relay.preferFor.includes(pu) ? i18n.ts._outbound.relayPreferred : i18n.ts._outbound.relayInOrder }}</span>
							</div>
						</div>
						<div class="_buttons">
							<MkButton v-if="status.relay.disabled" primary :disabled="busy" data-testid="outbound-relay-enable" @click="setRelayDisabled(false)"><i class="ti ti-player-play"></i> {{ i18n.ts._outbound.relayEnable }}</MkButton>
							<MkButton v-else danger :disabled="busy" data-testid="outbound-relay-disable" @click="setRelayDisabled(true)"><i class="ti ti-player-pause"></i> {{ i18n.ts._outbound.relayDisable }}</MkButton>
						</div>
					</div>
				</MkFolder>

				<MkFolder :defaultOpen="true" data-testid="outbound-routes">
					<template #label>{{ i18n.ts._outbound.routes }}</template>
					<div class="_gaps_s">
						<div :class="$style.caption">{{ i18n.ts._outbound.routesCaption }}</div>
						<div v-if="status.processes.length === 0" :class="$style.caption">{{ i18n.ts._outbound.noProcesses }}</div>
						<div v-for="p in status.processes" :key="p.id" class="_gaps_s" data-testid="outbound-process">
							<div :class="$style.processHead">
								<span class="_monospace">{{ i18n.tsx._outbound.processLabel({ id: p.id, role: p.role }) }}</span>
								<span :class="$style.sub">{{ i18n.ts._outbound.updatedAt }}: <MkTime :time="p.updatedAt"/></span>
							</div>
							<div v-if="p.routes.length === 0" :class="$style.caption">{{ i18n.ts._outbound.noProxy }}</div>
							<div v-for="(r, i) in p.routes" :key="i" :class="$style.row" data-testid="outbound-route">
								<span :class="$style.name">{{ routeLabel(r.kind, r.name) }}</span>
								<span v-if="r.disabled" :class="$style.warn">{{ i18n.ts._outbound.stateDisabled }}</span>
								<span v-else-if="r.quotaReached" :class="$style.warn">{{ i18n.ts._outbound.stateQuota }}</span>
								<span v-else-if="r.down" :class="$style.warn">
									{{ i18n.ts._outbound.stateDown }}<template v-if="isFuture(r.retryAt)"> ({{ i18n.ts._outbound.retryAt }}: <MkTime :time="r.retryAt" mode="detail"/>)</template>
								</span>
								<span v-else :class="$style.ok">{{ i18n.ts._outbound.stateUp }}</span>
							</div>
						</div>
					</div>
				</MkFolder>

				<MkFolder :defaultOpen="true" data-testid="outbound-today">
					<template #label>{{ i18n.ts._outbound.today }}</template>
					<div class="_gaps_s">
						<div :class="$style.caption">{{ i18n.ts._outbound.countsCaption }}</div>
						<div v-if="todayRows.length === 0" :class="$style.caption">{{ i18n.ts._outbound.noCounts }}</div>
						<div v-else :class="$style.tableWrap">
							<table :class="$style.table">
								<thead>
									<tr>
										<th>{{ i18n.ts._outbound.route }}</th>
										<th v-for="pu in purposes" :key="pu">{{ purposeLabel(pu) }}</th>
										<th>{{ i18n.ts._outbound.total }}</th>
									</tr>
								</thead>
								<tbody>
									<tr v-for="row in todayRows" :key="row.key" data-testid="outbound-today-row">
										<td :class="$style.name">{{ row.label }}</td>
										<td v-for="pu in purposes" :key="pu">
											<div>{{ number(row.cells[pu].total) }}</div>
											<div v-if="row.cells[pu].errors > 0 || row.cells[pu].retried > 0" :class="$style.sub">{{ i18n.tsx._outbound.countDetail({ errors: number(row.cells[pu].errors), retried: number(row.cells[pu].retried) }) }}</div>
										</td>
										<td>{{ number(row.total) }}</td>
									</tr>
								</tbody>
							</table>
						</div>
					</div>
				</MkFolder>

				<MkFolder :defaultOpen="true" data-testid="outbound-history">
					<template #label>{{ i18n.ts._outbound.history }}</template>
					<div :class="$style.tableWrap">
						<table :class="$style.table">
							<thead>
								<tr>
									<th>{{ i18n.ts._outbound.date }}</th>
									<th v-for="pu in purposes" :key="pu">{{ purposeLabel(pu) }}</th>
									<th>{{ i18n.ts._outbound.total }}</th>
								</tr>
							</thead>
							<tbody>
								<tr v-for="day in historyRows" :key="day.date" data-testid="outbound-history-row">
									<td class="_monospace">{{ day.date }}</td>
									<td v-for="pu in purposes" :key="pu">
										<div>{{ number(day.cells[pu].total) }}</div>
										<div v-if="day.cells[pu].errors > 0 || day.cells[pu].retried > 0" :class="$style.sub">{{ i18n.tsx._outbound.countDetail({ errors: number(day.cells[pu].errors), retried: number(day.cells[pu].retried) }) }}</div>
									</td>
									<td>{{ number(day.total) }}</td>
								</tr>
							</tbody>
						</table>
					</div>
				</MkFolder>
			</template>
		</div>
	</div>
</PageWithHeader>
</template>

<script lang="ts" setup>
import { computed, ref } from 'vue';
import type * as Elythia from 'elythia-js';
import MkButton from '@/components/MkButton.vue';
import MkFolder from '@/components/MkFolder.vue';
import MkInfo from '@/components/MkInfo.vue';
import * as os from '@/os.js';
import { misskeyApi } from '@/utility/misskey-api.js';
import { i18n } from '@/i18n.js';
import { definePage } from '@/page.js';
import number from '@/filters/number.js';

type Purpose = Elythia.OutboundCount['purpose'];
type Cell = { total: number; errors: number; retried: number };

const purposes: Purpose[] = ['deliver', 'fetch', 'media', 'other'];

const status = ref<Elythia.OutboundStatus | null>(null);
// 取得できなかったときのサーバーのエラーの文言。空の表を出すと「何も送っていない」と読めてしまう。
const error = ref<string | null>(null);
const busy = ref(false);

function routeLabel(kind: Elythia.OutboundRouteKind, name: string): string {
	switch (kind) {
		case 'proxy': return `${i18n.ts._outbound.kindProxy} ${name}`;
		case 'workers': return i18n.ts._outbound.kindWorkers;
		case 'direct': return i18n.ts._outbound.kindDirect;
		case 'none': return i18n.ts._outbound.kindNone;
		default: return name === '' ? i18n.ts._outbound.kindUnknown : `${i18n.ts._outbound.kindUnknown} ${name}`;
	}
}

// 試し直す時刻を過ぎていれば、次の要求で試し直すので時刻は出さない。
function isFuture(t: string | null): boolean {
	return t !== null && new Date(t).getTime() > Date.now();
}

function purposeLabel(p: Purpose): string {
	switch (p) {
		case 'deliver': return i18n.ts._outbound.purposeDeliver;
		case 'fetch': return i18n.ts._outbound.purposeFetch;
		case 'media': return i18n.ts._outbound.purposeMedia;
		default: return i18n.ts._outbound.purposeOther;
	}
}

function emptyCells(): Record<Purpose, Cell> {
	return { deliver: { total: 0, errors: 0, retried: 0 }, fetch: { total: 0, errors: 0, retried: 0 }, media: { total: 0, errors: 0, retried: 0 }, other: { total: 0, errors: 0, retried: 0 } };
}

// 件数の 1 行を足す。「合計」は宛先への要求の数として、送り直した分を含めない
// (送り直した要求は、最後の経路でもう 1 件として数えてある)。
function addCount(cells: Record<Purpose, Cell>, c: Elythia.OutboundCount): number {
	const cell = cells[c.purpose] ?? cells.other;
	if (c.result === 'retried') {
		cell.retried += c.count;
		return 0;
	}
	cell.total += c.count;
	if (c.result === 'error') cell.errors += c.count;
	return c.count;
}

const todayRows = computed(() => {
	const today = status.value?.days[0];
	if (!today) return [];
	const rows = new Map<string, { key: string; label: string; cells: Record<Purpose, Cell>; total: number }>();
	for (const c of today.counts) {
		const key = `${c.kind}:${c.route}`;
		let row = rows.get(key);
		if (!row) {
			row = { key, label: routeLabel(c.kind, c.route), cells: emptyCells(), total: 0 };
			rows.set(key, row);
		}
		row.total += addCount(row.cells, c);
	}
	return [...rows.values()];
});

const historyRows = computed(() => (status.value?.days ?? []).map(day => {
	const cells = emptyCells();
	let total = 0;
	for (const c of day.counts) total += addCount(cells, c);
	return { date: day.date, cells, total };
}));

async function load(): Promise<void> {
	busy.value = true;
	try {
		status.value = await misskeyApi('admin/outbound/status', {});
		error.value = null;
	} catch (err) {
		error.value = (err as { message?: string } | null)?.message ?? String(err);
	} finally {
		busy.value = false;
	}
}

async function setRelayDisabled(disabled: boolean): Promise<void> {
	const { canceled } = await os.confirm({
		type: disabled ? 'warning' : 'question',
		text: disabled ? i18n.ts._outbound.relayDisableConfirm : i18n.ts._outbound.relayEnableConfirm,
	});
	if (canceled) return;
	busy.value = true;
	try {
		await os.apiWithDialog('admin/outbound/relay/update', { disabled });
	} finally {
		busy.value = false;
	}
	await load();
}

load();

definePage(() => ({
	title: i18n.ts._outbound.title,
	icon: 'ti ti-world-upload',
}));
</script>

<style lang="scss" module>
.caption {
	font-size: 0.9em;
	opacity: 0.8;
}

.processHead {
	display: flex;
	flex-wrap: wrap;
	gap: 4px 12px;
	align-items: baseline;
	font-weight: bold;
}

.row {
	display: flex;
	flex-wrap: wrap;
	align-items: baseline;
	gap: 4px 12px;
	padding: 6px 0;
	border-bottom: solid 0.5px var(--MI_THEME-divider);
}

.name {
	word-break: break-all;
}

.sub {
	font-size: 0.85em;
	opacity: 0.8;
}

.ok {
	font-size: 0.9em;
	color: var(--MI_THEME-success);
}

.warn {
	font-size: 0.9em;
	color: var(--MI_THEME-warn);
}

.tableWrap {
	overflow-x: auto;
}

.table {
	width: 100%;
	border-collapse: collapse;
	font-size: 0.9em;

	th, td {
		padding: 6px 8px;
		text-align: right;
		border-bottom: solid 0.5px var(--MI_THEME-divider);
		vertical-align: top;
	}

	th:first-child, td:first-child {
		text-align: left;
	}
}
</style>
