<!--
SPDX-FileCopyrightText: syuilo and misskey-project
SPDX-License-Identifier: AGPL-3.0-only
-->

<template>
<div v-if="metrics" :class="$style.root" data-testid="server-metrics" :data-goroutines="metrics.go.goroutines">
	<div class="_table status">
		<div class="_row">
			<div class="_cell"><div class="_label">{{ i18n.ts._mkgoServerMetrics.goroutines }}</div>{{ number(metrics.go.goroutines) }}</div>
			<div class="_cell"><div class="_label">{{ i18n.ts._mkgoServerMetrics.heap }}</div>{{ bytes(metrics.go.heapAllocBytes) }}</div>
			<div class="_cell"><div class="_label">{{ i18n.ts._mkgoServerMetrics.gc }}</div>{{ number(metrics.go.gcNum) }}</div>
			<div class="_cell"><div class="_label">{{ i18n.ts._mkgoServerMetrics.uptime }}</div>{{ uptimeLabel }}</div>
		</div>
	</div>

	<div class="charts">
		<div class="chart">
			<div class="title">{{ i18n.ts._mkgoServerMetrics.goroutines }}</div>
			<MkMiniChart v-if="goroutineHistory.length > 1" class="graph" :src="goroutineHistory"/>
		</div>
		<div class="chart">
			<div class="title">{{ i18n.ts._mkgoServerMetrics.heap }}</div>
			<MkMiniChart v-if="heapHistory.length > 1" class="graph" :src="heapHistory"/>
		</div>
	</div>

	<div :class="$style.version">Elythia {{ metrics.version.mkGo }} / Misskey {{ metrics.version.misskey }}</div>
</div>
</template>

<script lang="ts" setup>
import { computed, ref } from 'vue';
import type * as Elythia from 'elythia-js';
import MkMiniChart from '@/components/MkMiniChart.vue';
import { i18n } from '@/i18n.js';
import number from '@/filters/number.js';
import bytes from '@/filters/bytes.js';
import { misskeyApi } from '@/utility/misskey-api.js';
import { useInterval } from '@@/js/use-interval.js';

// mk-go 独自の admin/server-metrics (#2395)。純正 backend には無い。
type ServerMetrics = Elythia.ServerMetrics;

// 推移はサーバーに残さずクライアント側のリングバッファで持つ。30 点 = 表示していた 5 分ぶん。
const HISTORY_LEN = 30;
// ReadMemStats は stop-the-world を伴うので、短い間隔で叩くと観測が観測対象を
// 汚す。10s なら実用上の鮮度と両立する。
const POLL_INTERVAL_MS = 10_000;

const metrics = ref<ServerMetrics | null>(null);
const goroutineHistory = ref<number[]>([]);
const heapHistory = ref<number[]>([]);

const uptimeLabel = computed(() => {
	if (metrics.value == null) return '';
	const totalSec = Math.floor(metrics.value.uptimeMs / 1000);
	const d = Math.floor(totalSec / 86400);
	const h = Math.floor((totalSec % 86400) / 3600);
	const m = Math.floor((totalSec % 3600) / 60);
	if (d > 0) return `${d}d ${h}h`;
	if (h > 0) return `${h}h ${m}m`;
	return `${m}m`;
});

// MkMiniChart は描画前に src を reverse するため、**新しい順** (index 0 が最新) の
// 配列を期待する。head の丸印も src[0] の位置に打たれる。古い順で渡すと時間軸が
// 左右反転して描かれるので、先頭に積んで末尾を捨てる。
function push(buf: number[], value: number): number[] {
	const next = [value, ...buf];
	return next.length > HISTORY_LEN ? next.slice(0, HISTORY_LEN) : next;
}

async function fetchMetrics() {
	// 純正 backend では endpoint ごと存在しない。取得できなければ metrics を
	// null のままにして、セクション全体を出さない。
	const res = await misskeyApi('admin/server-metrics');
	metrics.value = res;
	goroutineHistory.value = push(goroutineHistory.value, res.go.goroutines);
	heapHistory.value = push(heapHistory.value, res.go.heapAllocBytes);
}

// 管理画面は KeepAlive で残るので、別の画面へ移っている間も止める。止めないと、
// 閉じ忘れたタブが 10s ごとに ReadMemStats を叩き続ける。
const stopPolling = useInterval(() => {
	fetchMetrics().catch(() => {
		// 1 回も取れていなければ endpoint 不在 / 権限なし。以降ポーリングもしない。
		if (metrics.value == null) stopPolling?.();
	});
}, POLL_INTERVAL_MS, {
	immediate: true,
	afterMounted: true,
});
</script>

<style lang="scss" module>
.root {
	&:global {
		> .status {
			padding: 0 0 16px 0;
		}

		> .charts {
			display: grid;
			grid-template-columns: 1fr 1fr;
			gap: 12px;
			padding-bottom: 16px;

			> .chart {
				min-width: 0;
				padding: 16px;
				background: var(--MI_THEME-panel);
				border-radius: var(--MI-radius);

				> .title {
					font-size: 0.85em;
				}

				> .graph {
					height: 60px;
				}
			}
		}
	}
}

.version {
	font-size: 0.85em;
	opacity: 0.7;
}
</style>
