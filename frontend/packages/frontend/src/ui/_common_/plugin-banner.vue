<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
	どの画面にも出るプラグインの帯 `app:banner` (#4493)。UI の枠 (universal・deck・zen) が
	ページの外に置くので、画面を移っても作り直されない。ログインしているときだけ出す。
-->
<template>
<MkPluginSlot v-if="$i" name="app:banner"/>
</template>

<script lang="ts" setup>
import MkPluginSlot from '@/components/MkPluginSlot.vue';
import { $i } from '@/i.js';
</script>
