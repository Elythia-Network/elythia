<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
	Elythia: 連合のサーバーの配送元のIP (#4339)。

	ドメインを取り直してはサーバーを立て直す相手を、送ってくるマシンで見分けるため。
	サーバーの情報のページに、管理者のときだけ置く (呼び出す API も管理者だけ)。
	IPごとに、同じIPから送ってきたほかのサーバーを開いて見られる。
-->

<template>
<FormSection data-testid="inbound-ips">
	<template #label>{{ i18n.ts._federationInboundIp.label }}</template>
	<div :class="$style.caption">
		<template v-if="retentionDays != null">{{ i18n.tsx._federationInboundIp.description({ n: retentionDays }) }}</template>
		{{ i18n.ts._federationInboundIp.sharedNote }}
	</div>
	<MkInfo v-if="!loading && !failed && !loggingEnabled" warn data-testid="inbound-ips-logging-disabled">{{ i18n.ts._federationInboundIp.loggingDisabled }}</MkInfo>
	<MkLoading v-if="loading"/>
	<MkInfo v-else-if="failed" warn data-testid="inbound-ips-failed">{{ i18n.ts._federationInboundIp.failed }}</MkInfo>
	<div v-else-if="items.length === 0" :class="$style.caption" data-testid="inbound-ips-none">{{ i18n.ts._federationInboundIp.none }}</div>
	<div v-else>
		<div v-for="item in items" :key="item.ip" :class="$style.row" data-testid="inbound-ip" :data-ip="item.ip">
			<div class="_monospace">{{ item.ip }}</div>
			<MkKeyValue oneline :class="$style.kv">
				<template #key>{{ i18n.ts._federationInboundIp.lastSeenAt }}</template>
				<template #value><MkTime :time="item.lastSeenAt" mode="detail"/></template>
			</MkKeyValue>
			<MkKeyValue oneline :class="$style.kv">
				<template #key>{{ i18n.ts._federationInboundIp.firstSeenAt }}</template>
				<template #value><MkTime :time="item.firstSeenAt" mode="detail"/></template>
			</MkKeyValue>
			<MkKeyValue oneline :class="$style.kv">
				<template #key>{{ i18n.ts._federationInboundIp.count }}</template>
				<template #value>{{ i18n.tsx._federationInboundIp.countValue({ n: number(item.count) }) }}</template>
			</MkKeyValue>
			<MkButton small :disabled="hostsLoading[item.ip] === true" data-testid="inbound-ip-hosts-toggle" @click="toggleHosts(item.ip)">
				<i :class="hosts[item.ip] != null ? 'ti ti-chevron-up' : 'ti ti-chevron-down'"></i> {{ i18n.ts._federationInboundIp.showHosts }}
			</MkButton>
			<MkInfo v-if="hostsFailed[item.ip] === true" warn :class="$style.hosts" data-testid="inbound-ip-hosts-failed">{{ i18n.ts._federationInboundIp.hostsFailed }}</MkInfo>
			<div v-if="hosts[item.ip] != null" :class="$style.hosts" data-testid="inbound-ip-hosts">
				<div v-if="otherHosts(item.ip).length === 0" :class="$style.caption">{{ i18n.ts._federationInboundIp.noOtherHosts }}</div>
				<MkA v-for="h in otherHosts(item.ip)" :key="h.host" :to="`/instance-info/${h.host}`" :class="$style.host" data-testid="inbound-ip-host">
					<span>{{ h.host }}</span>
					<MkTime :time="h.lastSeenAt" :class="$style.hostTime"/>
				</MkA>
			</div>
		</div>
	</div>
</FormSection>
</template>

<script lang="ts" setup>
import { ref } from 'vue';
import type * as Elythia from 'elythia-js';
import FormSection from '@/components/form/section.vue';
import MkButton from '@/components/MkButton.vue';
import MkInfo from '@/components/MkInfo.vue';
import MkKeyValue from '@/components/MkKeyValue.vue';
import { misskeyApi } from '@/utility/misskey-api.js';
import number from '@/filters/number.js';
import { i18n } from '@/i18n.js';

const props = defineProps<{
	host: string;
}>();

const loading = ref(true);
const failed = ref(false);
const retentionDays = ref<number | null>(null);
// IP の記録 (enableIpLogging) が有効か。無効でも、残っている記録は出す。
const loggingEnabled = ref(true);
const items = ref<Elythia.FederationInboundIP[]>([]);
// IPごとの、そのIPから送ってきたサーバーの一覧。開いていないIPは持たない。
const hosts = ref<Partial<Record<string, Elythia.FederationInboundIP[]>>>({});
const hostsLoading = ref<Partial<Record<string, boolean>>>({});
const hostsFailed = ref<Partial<Record<string, boolean>>>({});

async function load(): Promise<void> {
	loading.value = true;
	failed.value = false;
	try {
		const res = await misskeyApi('admin/federation/inbound-ips', { host: props.host });
		retentionDays.value = res.retentionDays;
		loggingEnabled.value = res.loggingEnabled;
		items.value = res.items;
	} catch {
		// 読めないときに「記録はありません」と出すと、誤った事実になる。
		failed.value = true;
	} finally {
		loading.value = false;
	}
}

async function toggleHosts(ip: string): Promise<void> {
	if (hosts.value[ip] != null) {
		const next = { ...hosts.value };
		delete next[ip];
		hosts.value = next;
		return;
	}
	hostsLoading.value = { ...hostsLoading.value, [ip]: true };
	hostsFailed.value = { ...hostsFailed.value, [ip]: false };
	try {
		const res = await misskeyApi('admin/federation/inbound-ips', { ip });
		hosts.value = { ...hosts.value, [ip]: res.items };
	} catch {
		// 読めなかったときに「ほかにはありません」と出すと、誤った事実になる。
		hostsFailed.value = { ...hostsFailed.value, [ip]: true };
	} finally {
		hostsLoading.value = { ...hostsLoading.value, [ip]: false };
	}
}

function otherHosts(ip: string): Elythia.FederationInboundIP[] {
	// 記録のホストは小文字に揃えてある。URL に大文字が混ざっていても、自分を除く。
	const self = props.host.toLowerCase();
	return (hosts.value[ip] ?? []).filter((h) => h.host !== self);
}

load();
</script>

<style lang="scss" module>
.caption {
	font-size: 0.85em;
	opacity: 0.7;
	margin-bottom: 8px;
}

.row {
	padding: 12px 0;
}

.row + .row {
	border-top: solid 0.5px var(--MI_THEME-divider);
}

.kv {
	margin: 0.5em 0;
}

.hosts {
	margin-top: 8px;
	padding-left: 12px;
	border-left: solid 2px var(--MI_THEME-divider);
}

.host {
	display: flex;
	gap: 8px;
	padding: 4px 0;
}

.hostTime {
	opacity: 0.7;
}
</style>
