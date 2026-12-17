/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { definePlugin } from '@/plugin-api.js';

// プラグインの側の node_modules から解決されることを確かめるためだけの依存 (#4481)。
// 遅延読み込みにして、別の chunk に分かれることも確かめる。
export default definePlugin({
	name: 'depfixture',
	setup() {
		void import('left-pad').then(({ default: leftPad }) => {
			console.debug(leftPad('elythia-plugin-deps-fixture', 32));
		});
	},
});
