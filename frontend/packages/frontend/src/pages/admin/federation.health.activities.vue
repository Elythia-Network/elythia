<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
	Elythia: 配送の結果を activity の種別ごとに出す (#3060)。純正 backend にはこの
	endpoint が無い。上の窓 (最大 1 時間) とは別に、UTC の日ごとに今日と過去 7 日を読む。
-->
<template>
<MkFolder :defaultOpen="true" data-testid="delivery-activities">
	<template #label>{{ i18n.ts._deliveryActivities.title }}</template>
	<template v-if="report !== null" #suffix>{{ i18n.tsx._deliveryActivities.failedSuffix({ n: number(selectedFailed) }) }}</template>
	<div class="_gaps_s">
		<div :class="$style.caption">{{ i18n.ts._deliveryActivities.description }}</div>
		<MkInfo v-if="unavailable" warn>{{ i18n.ts._deliveryActivities.unavailable }}</MkInfo>
		<MkLoading v-else-if="report === null"/>
		<template v-else>
			<MkSelect v-model="period" :items="periodDef">
				<template #label>{{ i18n.ts._deliveryActivities.period }}</template>
			</MkSelect>
			<!-- **相手ごとの一覧が欠けていたら出す。** 欠けたまま見せると「出ていない = 失敗なし」と読まれる。 -->
			<MkInfo v-if="selectedDropped > 0" warn>{{ i18n.tsx._deliveryActivities.dropped({ n: number(selectedDropped) }) }}</MkInfo>
			<!-- 省いた行の数は日ごとの数で、日をまたいで足すと同じ行を重ねて数えるので出さない。 -->
			<MkInfo v-if="hasOmitted" warn>{{ i18n.ts._deliveryActivities.omitted }}</MkInfo>

			<div v-if="kindRows.length === 0" :class="$style.empty">{{ i18n.ts._deliveryActivities.noDeliveries }}</div>
			<div v-else :class="$style.tableWrap">
				<table :class="$style.table">
					<thead>
						<tr>
							<th>{{ i18n.ts._deliveryActivities.kind }}</th>
							<th>{{ i18n.ts._federationHealth.succeeded }}</th>
							<th>{{ i18n.ts._federationHealth.failed }}</th>
							<th>{{ i18n.ts._deliveryActivities.breakdown }}</th>
						</tr>
					</thead>
					<tbody>
						<tr v-for="row in kindRows" :key="row.kind" data-testid="delivery-activities-kind-row">
							<td class="_monospace">{{ row.kind }}</td>
							<td>{{ number(row.success) }}</td>
							<td :class="{ [$style.bad]: row.failed > 0 }">{{ number(row.failed) }}</td>
							<td>
								<span v-for="c in row.failures" :key="c.class" :class="[$style.chip, $style[toneOf(c.class)]]">{{ c.class }} <b>{{ number(c.count) }}</b></span>
							</td>
						</tr>
					</tbody>
				</table>
			</div>

			<div :class="$style.subTitle">{{ i18n.ts._deliveryActivities.failuresByHost }}</div>
			<div v-if="failureRows.length === 0" :class="$style.empty">{{ i18n.ts._deliveryActivities.noFailures }}</div>
			<template v-else>
				<div :class="$style.tableWrap">
					<table :class="$style.table">
						<thead>
							<tr>
								<th>{{ i18n.ts.host }}</th>
								<th>{{ i18n.ts._deliveryActivities.kind }}</th>
								<th>{{ i18n.ts._deliveryActivities.class }}</th>
								<th>{{ i18n.ts._deliveryActivities.count }}</th>
							</tr>
						</thead>
						<tbody>
							<tr v-for="row in pagedFailureRows" :key="`${row.host}|${row.kind}|${row.class}`" data-testid="delivery-activities-failure-row">
								<td class="_monospace" :class="$style.host">{{ row.host }}</td>
								<td class="_monospace">{{ row.kind }}</td>
								<td><span :class="[$style.chip, $style[toneOf(row.class)]]">{{ row.class }}</span></td>
								<td>{{ number(row.count) }}</td>
							</tr>
						</tbody>
					</table>
				</div>
				<MkButton v-if="pagedFailureRows.length < failureRows.length" :class="$style.loadMore" @click="failureLimit += FAILURE_PAGE_SIZE">
					{{ i18n.ts.loadMore }}
				</MkButton>
			</template>
			<div :class="$style.caption">{{ i18n.ts._deliveryActivities.note }}</div>
		</template>
	</div>
</MkFolder>
</template>

<script lang="ts" setup>
import { computed, onMounted, ref, watch } from 'vue';
import type * as Elythia from 'elythia-js';
import MkFolder from '@/components/MkFolder.vue';
import MkInfo from '@/components/MkInfo.vue';
import MkLoading from '@/components/global/MkLoading.vue';
import MkSelect from '@/components/MkSelect.vue';
import type { MkSelectItem } from '@/components/MkSelect.vue';
import MkButton from '@/components/MkButton.vue';
import { i18n } from '@/i18n.js';
import { misskeyApi } from '@/utility/misskey-api.js';

const FAILURE_PAGE_SIZE = 50;
// 期間の選択で「今日と過去 7 日の合計」を表す値。日付 (YYYY-MM-DD) と重ならない。
const ALL_DAYS = 'all';

const report = ref<Elythia.DeliveryActivitiesReport | null>(null);
const unavailable = ref(false);
const failureLimit = ref(FAILURE_PAGE_SIZE);

// 日付は応答で決まるので、選択肢は computed で作る (useMkSelect は固定の選択肢向け)。
const period = ref<string>(ALL_DAYS);
const periodDef = computed<MkSelectItem[]>(() => [
	{ label: i18n.ts._deliveryActivities.allDays, value: ALL_DAYS },
	...(report.value?.days ?? []).map(d => ({ label: d.date, value: d.date })),
]);

watch(period, () => {
	failureLimit.value = FAILURE_PAGE_SIZE;
});

const selectedDays = computed(() => {
	const days = report.value?.days ?? [];
	return period.value === ALL_DAYS ? days : days.filter(d => d.date === period.value);
});

const selectedDropped = computed(() => selectedDays.value.reduce((sum, d) => sum + d.dropped, 0));
const hasOmitted = computed(() => selectedDays.value.some(d => d.omittedFailures > 0));

type KindRow = {
	kind: string;
	success: number;
	failed: number;
	failures: { class: Elythia.DeliveryOutcomeClass; count: number }[];
};

// 失敗の多い種別を上に出す。同数なら種別の名前の順。
const kindRows = computed<KindRow[]>(() => {
	const rows = new Map<string, KindRow>();
	const byClass = new Map<string, Map<Elythia.DeliveryOutcomeClass, number>>();
	for (const day of selectedDays.value) {
		for (const t of day.totals) {
			let row = rows.get(t.kind);
			if (row == null) {
				row = { kind: t.kind, success: 0, failed: 0, failures: [] };
				rows.set(t.kind, row);
				byClass.set(t.kind, new Map());
			}
			if (t.class === 'success') {
				row.success += t.count;
			} else {
				row.failed += t.count;
				const m = byClass.get(t.kind)!;
				m.set(t.class, (m.get(t.class) ?? 0) + t.count);
			}
		}
	}
	for (const row of rows.values()) {
		row.failures = [...byClass.get(row.kind)!.entries()]
			.map(([cls, count]) => ({ class: cls, count }))
			.sort((a, b) => b.count - a.count || a.class.localeCompare(b.class));
	}
	return [...rows.values()].sort((a, b) => b.failed - a.failed || a.kind.localeCompare(b.kind));
});

const selectedFailed = computed(() => kindRows.value.reduce((sum, r) => sum + r.failed, 0));

const failureRows = computed<Elythia.DeliveryKindFailure[]>(() => {
	const rows = new Map<string, Elythia.DeliveryKindFailure>();
	for (const day of selectedDays.value) {
		for (const f of day.failures) {
			const key = `${f.host}|${f.kind}|${f.class}`;
			const row = rows.get(key);
			if (row == null) {
				rows.set(key, { ...f });
			} else {
				row.count += f.count;
			}
		}
	}
	return [...rows.values()].sort((a, b) => b.count - a.count
		|| a.host.localeCompare(b.host)
		|| a.kind.localeCompare(b.kind)
		|| a.class.localeCompare(b.class));
});

const pagedFailureRows = computed(() => failureRows.value.slice(0, failureLimit.value));

// 上の一覧 (federation.health.vue) と同じ色分け。gone と rateLimited は相手が
// 応答しているので黄にする。
const toneOf = (cls: Elythia.DeliveryOutcomeClass): 'ok' | 'warn' | 'error' => {
	switch (cls) {
		case 'success': return 'ok';
		case 'gone':
		case 'rateLimited': return 'warn';
		default: return 'error';
	}
};

const number = (n: number) => n.toLocaleString();

async function load() {
	unavailable.value = false;
	try {
		report.value = await misskeyApi('admin/federation/delivery-activities', {});
	} catch {
		report.value = null;
		unavailable.value = true;
	}
}

onMounted(load);

defineExpose({ load });
</script>

<style lang="scss" module>
.caption {
	font-size: 0.9em;
	opacity: 0.8;
}

.subTitle {
	font-weight: bold;
	margin-top: 8px;
}

.empty {
	opacity: 0.7;
	font-size: 0.9em;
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

.host {
	word-break: break-all;
}

.bad {
	color: var(--MI_THEME-error);
	font-weight: bold;
}

.chip {
	display: inline-block;
	border: solid 1px var(--MI_THEME-divider);
	border-radius: 999px;
	padding: 0 8px;
	margin: 0 0 2px 4px;
	font-size: 0.85em;
	white-space: nowrap;

	&.ok { border-color: var(--MI_THEME-success); }
	&.warn { border-color: var(--MI_THEME-warn); }
	&.error { border-color: var(--MI_THEME-error); }
}

.loadMore {
	margin: 0 auto;
}
</style>
