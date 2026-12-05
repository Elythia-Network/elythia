<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
	Elythia: 受信を止める IP の、止める前の確認 (#4340)。

	一覧の行ごとに admin/federation/inbound-ips (#4339) を引き、その IP や範囲から
	送ってきたサーバーを出す。配送を中継するサービスや大きなホスティングでは多くの
	サーバーが同じ IP から送ってくるので、巻き添えになるサーバーが無いかを確かめるため。
-->

<template>
<div class="_gaps_s" data-testid="inbound-ip-block-preview">
	<MkButton :disabled="loading || entries.length === 0" data-testid="inbound-ip-block-preview-run" @click="run">
		<i class="ti ti-search"></i> {{ i18n.ts._inboundIpBlock.preview }}
	</MkButton>
	<div v-for="r in results" :key="r.entry" :class="$style.entry" data-testid="inbound-ip-block-preview-entry" :data-entry="r.entry">
		<div class="_monospace">{{ r.entry }}</div>
		<MkInfo v-if="r.failed" warn>{{ i18n.ts._inboundIpBlock.previewFailed }}</MkInfo>
		<div v-else-if="r.items.length === 0" :class="$style.caption">{{ i18n.ts._inboundIpBlock.previewNone }}</div>
		<MkA v-for="item in r.items" v-else :key="item.host + ' ' + item.ip" :to="`/instance-info/${item.host}`" :class="$style.host" data-testid="inbound-ip-block-preview-host">
			<span>{{ item.host }}</span>
			<span class="_monospace" :class="$style.ip">{{ item.ip }}</span>
			<MkTime :time="item.lastSeenAt" :class="$style.ip"/>
		</MkA>
	</div>
</div>
</template>

<script lang="ts" setup>
import { computed, ref, watch } from 'vue';
import type * as Elythia from 'elythia-js';
import MkButton from '@/components/MkButton.vue';
import MkInfo from '@/components/MkInfo.vue';
import { misskeyApi } from '@/utility/misskey-api.js';
import { i18n } from '@/i18n.js';

const props = defineProps<{
	// 1 行に 1 つの、IP アドレスか CIDR の範囲。
	value: string;
}>();

type Result = {
	entry: string;
	failed: boolean;
	items: Elythia.FederationInboundIP[];
};

const loading = ref(false);
const results = ref<Result[]>([]);
const entries = computed(() => [...new Set(props.value.split('\n').map((l) => l.trim()).filter((l) => l !== ''))]);

// 一覧を書き換えたら、前の一覧で引いた結果は消す (書き換えた後の一覧の結果と取り違えないため)。
let generation = 0;
watch(() => props.value, () => {
	generation++;
	results.value = [];
	loading.value = false;
});

// 一度に投げる数。行が多いときに rate limit に当たって「読み込めませんでした」が並ばないよう抑える。
const CONCURRENCY = 4;

async function lookup(entry: string): Promise<Result> {
	try {
		const res = await misskeyApi('admin/federation/inbound-ips', { ip: entry });
		return { entry, failed: false, items: res.items };
	} catch {
		// 読めない行 (IP として読めない・広すぎる範囲) や API の失敗は、「記録された
		// サーバーはありません」と出さず、読めなかったことを出す。
		return { entry, failed: true, items: [] };
	}
}

async function run(): Promise<void> {
	const gen = ++generation;
	const todo = entries.value;
	const out: Result[] = new Array(todo.length);
	let next = 0;
	loading.value = true;
	results.value = [];
	try {
		await Promise.all(Array.from({ length: Math.min(CONCURRENCY, todo.length) }, async () => {
			while (next < todo.length && gen === generation) {
				const i = next++;
				out[i] = await lookup(todo[i]);
			}
		}));
		if (gen === generation) results.value = out;
	} finally {
		if (gen === generation) loading.value = false;
	}
}
</script>

<style lang="scss" module>
.entry {
	padding: 8px 0;
}

.entry + .entry {
	border-top: solid 0.5px var(--MI_THEME-divider);
}

.caption {
	font-size: 0.85em;
	opacity: 0.7;
}

.host {
	display: flex;
	flex-wrap: wrap;
	gap: 8px;
	padding: 2px 0;
}

.ip {
	opacity: 0.7;
}
</style>
