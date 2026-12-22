<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
	Elythia: 連合先のサーバーへの外向きの接続の経路とIPv4/IPv6 (#4511)。

	サーバーの情報のページに、管理者のときだけ置く (変えられるのは管理者だけ)。
	値は federation/show-instance がモデレーター以上にだけ返すもので、本家のサーバーと
	古い版では欠けるので、そのときは節ごと出さない。選んだらその場で保存する。
-->

<template>
<FormSection v-if="route != null && family != null" data-testid="outbound-policy">
	<template #label>{{ i18n.ts._federationOutboundPolicy.label }}</template>
	<div class="_gaps_m">
		<div :class="$style.caption">{{ i18n.ts._federationOutboundPolicy.description }}</div>
		<MkSelect v-model="route" :items="routeItems" :disabled="saving" data-testid="outbound-route" @update:modelValue="save">
			<template #label>{{ i18n.ts._federationOutboundPolicy.route }}</template>
			<template #caption>{{ i18n.ts._federationOutboundPolicy._routeCaptions[route] }}</template>
		</MkSelect>
		<MkSelect v-model="family" :items="familyItems" :disabled="saving" data-testid="outbound-family" @update:modelValue="save">
			<template #label>{{ i18n.ts._federationOutboundPolicy.family }}</template>
			<template #caption>
				<div>{{ i18n.ts._federationOutboundPolicy._familyCaptions[family] }}</div>
				<div>{{ i18n.ts._federationOutboundPolicy.familyNote }}</div>
			</template>
		</MkSelect>
	</div>
</FormSection>
</template>

<script lang="ts" setup>
import { ref, watch } from 'vue';
import type * as Elythia from 'elythia-js';
import FormSection from '@/components/form/section.vue';
import MkSelect from '@/components/MkSelect.vue';
import * as os from '@/os.js';
import { misskeyApi } from '@/utility/misskey-api.js';
import { i18n } from '@/i18n.js';

const props = defineProps<{
	instance: Elythia.FederationInstance;
}>();

const ROUTES = ['default', 'direct', 'proxy', 'relay'] as const satisfies readonly Elythia.InstanceOutboundRoute[];
const FAMILIES = ['default', 'ipv4', 'ipv6', 'prefer-ipv4', 'prefer-ipv6'] as const satisfies readonly Elythia.InstanceOutboundAddressFamily[];

const routeItems = ROUTES.map((value) => ({ value, label: i18n.ts._federationOutboundPolicy._routes[value] }));
const familyItems = FAMILIES.map((value) => ({ value, label: i18n.ts._federationOutboundPolicy._families[value] }));

const route = ref<Elythia.InstanceOutboundRoute | null>(null);
const family = ref<Elythia.InstanceOutboundAddressFamily | null>(null);
// 保存に成功した値。失敗したら選択をここへ戻す (画面に残った値が効いていると誤解させない)。
let savedRoute: Elythia.InstanceOutboundRoute | null = null;
let savedFamily: Elythia.InstanceOutboundAddressFamily | null = null;
const saving = ref(false);

watch(() => props.instance, (inst) => {
	route.value = savedRoute = inst.outboundRoute ?? null;
	family.value = savedFamily = inst.outboundAddressFamily ?? null;
}, { immediate: true });

async function save(): Promise<void> {
	if (route.value == null || family.value == null) return;
	// 変えた方だけを送る。もう片方はサーバーが今の値のまま残すので、別の管理者が同時に
	// 変えた値を、この画面の古い値で上書きしない。
	const params: { outboundRoute?: Elythia.InstanceOutboundRoute; outboundAddressFamily?: Elythia.InstanceOutboundAddressFamily } = {};
	if (route.value !== savedRoute) params.outboundRoute = route.value;
	if (family.value !== savedFamily) params.outboundAddressFamily = family.value;
	if (Object.keys(params).length === 0) return;
	saving.value = true;
	try {
		await misskeyApi('admin/federation/update-instance', { host: props.instance.host, ...params });
		savedRoute = params.outboundRoute ?? savedRoute;
		savedFamily = params.outboundAddressFamily ?? savedFamily;
	} catch (err) {
		route.value = savedRoute;
		family.value = savedFamily;
		os.alert({
			type: 'error',
			title: i18n.ts._federationOutboundPolicy.saveFailed,
			text: (err as { message?: string } | null)?.message,
		});
	} finally {
		saving.value = false;
	}
}
</script>

<style lang="scss" module>
.caption {
	font-size: 0.85em;
	opacity: 0.7;
}
</style>
