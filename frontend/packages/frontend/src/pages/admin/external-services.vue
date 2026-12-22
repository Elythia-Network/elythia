<!--
SPDX-FileCopyrightText: syuilo and misskey-project
SPDX-License-Identifier: AGPL-3.0-only
-->

<template>
<PageWithHeader :actions="headerActions" :tabs="headerTabs">
	<div class="_spacer" style="--MI_SPACER-w: 700px; --MI_SPACER-min: 16px; --MI_SPACER-max: 32px;">
		<SearchMarker path="/admin/external-services" :label="i18n.ts.externalServices" :keywords="['external', 'services', 'thirdparty']" icon="ti ti-link">
			<div class="_gaps_m">
				<SearchMarker v-slot="slotProps">
					<MkFolder :defaultOpen="slotProps.isParentOfTarget">
						<template #label><SearchLabel>Google Analytics</SearchLabel><span class="_beta">{{ i18n.ts.beta }}</span></template>

						<div class="_gaps_m">
							<SearchMarker>
								<MkInput v-model="googleAnalyticsMeasurementId">
									<template #prefix><i class="ti ti-key"></i></template>
									<template #label><SearchLabel>Measurement ID</SearchLabel></template>
								</MkInput>
							</SearchMarker>

							<MkButton primary @click="save_googleAnalytics">Save</MkButton>
						</div>
					</MkFolder>
				</SearchMarker>

				<!-- 翻訳のエンジンの選択と LibreTranslate の設定 (Elythia 独自、#4505) -->
				<SearchMarker v-slot="slotProps" :keywords="['translation', 'translator', 'libretranslate', 'deepl']">
					<MkFolder :defaultOpen="slotProps.isParentOfTarget">
						<template #label><SearchLabel>{{ i18n.ts._translator.title }}</SearchLabel></template>

						<div class="_gaps_m">
							<SearchMarker>
								<MkRadios
									v-model="translatorType"
									:options="[
										{ value: 'deepl', label: 'DeepL' },
										{ value: 'libretranslate', label: i18n.ts._translator.libreTranslate },
									]"
								>
									<template #label><SearchLabel>{{ i18n.ts._translator.engine }}</SearchLabel></template>
									<template #caption>{{ i18n.ts._translator.engineDescription }}</template>
								</MkRadios>
							</SearchMarker>

							<template v-if="translatorType === 'libretranslate'">
								<SearchMarker>
									<MkInput v-model="libreTranslateEndPoint" type="url" data-testid="admin-libretranslate-endpoint">
										<template #prefix><i class="ti ti-link"></i></template>
										<template #label><SearchLabel>{{ i18n.ts._translator.endpoint }}</SearchLabel></template>
										<template #caption>{{ i18n.ts._translator.endpointDescription }}</template>
									</MkInput>
								</SearchMarker>

								<SearchMarker>
									<MkInput v-model="libreTranslateApiKey" type="password" autocomplete="new-password">
										<template #prefix><i class="ti ti-key"></i></template>
										<template #label><SearchLabel>{{ i18n.ts._translator.apiKey }}</SearchLabel></template>
										<template #caption>{{ i18n.ts._translator.apiKeyDescription }}</template>
									</MkInput>
								</SearchMarker>
							</template>

							<MkButton primary @click="save_translator">Save</MkButton>
						</div>
					</MkFolder>
				</SearchMarker>

				<SearchMarker v-slot="slotProps">
					<MkFolder :defaultOpen="slotProps.isParentOfTarget">
						<template #label><SearchLabel>DeepL Translation</SearchLabel></template>

						<div class="_gaps_m">
							<SearchMarker>
								<MkInput v-model="deeplAuthKey" type="password" autocomplete="new-password">
									<template #prefix><i class="ti ti-key"></i></template>
									<template #label><SearchLabel>Auth Key</SearchLabel></template>
								</MkInput>
							</SearchMarker>

							<SearchMarker>
								<MkSwitch v-model="deeplIsPro">
									<template #label><SearchLabel>Pro account</SearchLabel></template>
								</MkSwitch>
							</SearchMarker>

							<MkButton primary @click="save_deepl">Save</MkButton>
						</div>
					</MkFolder>
				</SearchMarker>
			</div>
		</SearchMarker>
	</div>
</PageWithHeader>
</template>

<script lang="ts" setup>
import { ref, computed } from 'vue';
import MkInput from '@/components/MkInput.vue';
import MkButton from '@/components/MkButton.vue';
import MkSwitch from '@/components/MkSwitch.vue';
import MkRadios from '@/components/MkRadios.vue';
import * as os from '@/os.js';
import { misskeyApi } from '@/utility/misskey-api.js';
import { fetchInstance } from '@/instance.js';
import { i18n } from '@/i18n.js';
import { definePage } from '@/page.js';
import MkFolder from '@/components/MkFolder.vue';

const meta = await misskeyApi('admin/meta');

const deeplAuthKey = ref(meta.deeplAuthKey ?? '');
const deeplIsPro = ref(meta.deeplIsPro);
const googleAnalyticsMeasurementId = ref(meta.googleAnalyticsMeasurementId ?? '');
// LibreTranslate を選んでいなければ DeepL (CherryPick の ctav3 などの値も DeepL として扱う)。
// 大文字・小文字は区別しない (古い CherryPick は "Libretranslate" と保存していた)
const translatorType = ref<'deepl' | 'libretranslate'>(meta.translatorType?.toLowerCase() === 'libretranslate' ? 'libretranslate' : 'deepl');
const libreTranslateEndPoint = ref(meta.libreTranslateEndPoint ?? '');
// 設定済みなら伏せ字が返る。そのまま送り返すと「変えない」と読まれる
const libreTranslateApiKey = ref(meta.libreTranslateApiKey ?? '');

// DeepL のときは、隠れている LibreTranslate の欄を送らない (CherryPick から移した、
// Elythia の検査を通らない URL が残っていても、DeepL への切り替えは保存できるように)
function save_translator() {
	os.apiWithDialog('admin/update-meta', translatorType.value === 'libretranslate' ? {
		translatorType: translatorType.value,
		libreTranslateEndPoint: libreTranslateEndPoint.value,
		libreTranslateApiKey: libreTranslateApiKey.value,
	} : {
		translatorType: translatorType.value,
	}).then(() => {
		fetchInstance(true);
	});
}

function save_deepl() {
	os.apiWithDialog('admin/update-meta', {
		deeplAuthKey: deeplAuthKey.value,
		deeplIsPro: deeplIsPro.value,
	}).then(() => {
		fetchInstance(true);
	});
}

function save_googleAnalytics() {
	os.apiWithDialog('admin/update-meta', {
		googleAnalyticsMeasurementId: googleAnalyticsMeasurementId.value,
	}).then(() => {
		fetchInstance(true);
	});
}

const headerActions = computed(() => []);

const headerTabs = computed(() => []);

definePage(() => ({
	title: i18n.ts.externalServices,
	icon: 'ti ti-link',
}));
</script>
