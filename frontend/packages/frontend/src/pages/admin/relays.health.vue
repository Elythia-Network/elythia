<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
	Elythia: リレーごとの受信と、リレーへ送った配送の失敗 (#3059)。純正 backend にはこの
	endpoint が無いので、取れなければ何も出さない。
-->
<template>
<div :class="$style.root" data-testid="relay-health">
	<MkInfo v-if="health.stale" warn data-testid="relay-health-stale">{{ i18n.tsx._relayHealth.stale({ n: staleAfterDays }) }}</MkInfo>
	<div :class="$style.row">
		<span :class="$style.label">{{ i18n.ts._relayHealth.lastReceived }}</span>
		<MkTime v-if="health.lastReceivedAt" :time="health.lastReceivedAt"/>
		<span v-else :class="$style.sub">{{ i18n.ts._relayHealth.neverReceived }}</span>
	</div>
	<div :class="$style.row">
		<span :class="$style.label">{{ i18n.ts._relayHealth.received }}</span>
		<span data-testid="relay-health-received">{{ number(receivedTotal) }}</span>
		<span v-for="k in receivedKinds" :key="k.kind" :class="[$style.chip, '_monospace']">{{ k.kind }} <b>{{ number(k.count) }}</b></span>
	</div>
	<div :class="$style.row">
		<span :class="$style.label">{{ i18n.ts._relayHealth.deliveryFailures }}</span>
		<span v-if="health.deliveryFailures.length === 0" :class="$style.sub">{{ i18n.ts._relayHealth.noDeliveryFailures }}</span>
		<span v-for="f in health.deliveryFailures" v-else :key="`${f.kind}|${f.class}`" :class="[$style.chip, $style.bad, '_monospace']" data-testid="relay-health-failure">{{ f.kind }} · {{ f.class }} <b>{{ number(f.count) }}</b></span>
	</div>
</div>
</template>

<script lang="ts" setup>
import { computed } from 'vue';
import type * as Elythia from 'elythia-js';
import MkInfo from '@/components/MkInfo.vue';
import MkTime from '@/components/global/MkTime.vue';
import { i18n } from '@/i18n.js';

const props = defineProps<{
	health: Elythia.RelayHealth;
	staleAfterDays: number;
}>();

// 今日と過去 7 日の合計を種別ごとに足し、多い順に並べる。
const receivedKinds = computed(() => {
	const sum = new Map<string, number>();
	for (const day of props.health.received) {
		for (const c of day.counts) sum.set(c.kind, (sum.get(c.kind) ?? 0) + c.count);
	}
	return [...sum.entries()]
		.map(([kind, count]) => ({ kind, count }))
		.sort((a, b) => b.count - a.count || a.kind.localeCompare(b.kind));
});

const receivedTotal = computed(() => receivedKinds.value.reduce((s, k) => s + k.count, 0));

const number = (n: number) => n.toLocaleString();
</script>

<style lang="scss" module>
.root {
	display: flex;
	flex-direction: column;
	gap: 6px;
	margin: 8px 0;
	font-size: 0.9em;
}

.row {
	display: flex;
	flex-wrap: wrap;
	align-items: baseline;
	gap: 4px 8px;
}

.label {
	opacity: 0.8;
}

.sub {
	opacity: 0.7;
}

.chip {
	border: solid 1px var(--MI_THEME-divider);
	border-radius: 999px;
	padding: 0 8px;
	font-size: 0.9em;
	word-break: break-all;
}

.bad {
	border-color: var(--MI_THEME-error);
}
</style>
