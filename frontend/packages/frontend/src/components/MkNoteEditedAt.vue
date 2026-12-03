<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
Shows that a note was edited (#4321): a pencil whose tooltip tells the edit
time, or the edit time written out when `detail` is set.
-->
<template>
<span v-if="updatedAt != null && detail" :class="$style.detail" data-testid="note-edited">
	<i class="ti ti-pencil"></i> {{ label }}
</span>
<span v-else-if="updatedAt != null" v-tooltip="label" :class="$style.mini" :aria-label="label" data-testid="note-edited">
	<i class="ti ti-pencil"></i>
</span>
</template>

<script lang="ts" setup>
import { computed } from 'vue';
import { i18n } from '@/i18n.js';
import { dateString } from '@/filters/date.js';

const props = withDefaults(defineProps<{
	updatedAt: string | null | undefined;
	detail?: boolean;
}>(), {
	detail: false,
});

const label = computed(() => props.updatedAt != null ? i18n.tsx._noteEdit.editedAt({ date: dateString(props.updatedAt) }) : '');
</script>

<style lang="scss" module>
.mini {
	margin-left: 0.5em;
	opacity: 0.7;
}

.detail {
	opacity: 0.7;
}
</style>
