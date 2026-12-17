/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// Checks that the frontend build bundled the fixture plugin's npm dependency
// (#4481): the plugin's code is in the bundle, it loads a separate chunk lazily,
// and that chunk is left-pad, resolved from the plugin's own node_modules.
//
// left-pad の chunk は、9 個の空白までの表 (n=[``,` `,...]) を持つ。minifier や
// LocaleInliner の出力の書式 (バッククォートの文字列、locale ごとの平らなディレクトリ)
// に頼っているので、書式が変わると、left-pad が入っていても落ちる (入っていないのに
// 通ることはない)。そのときはここを直す。
// Usage: node tests/plugin-frontend-deps/check-bundle.mjs <frontend/built/_frontend_vite_/ja-JP>

import * as fs from 'node:fs';

const dir = process.argv[2];
const files = fs.readdirSync(dir).filter(f => f.endsWith('.js'));
const entry = files.map(f => fs.readFileSync(`${dir}/${f}`, 'utf8')).find(t => t.includes('elythia-plugin-deps-fixture'));
if (entry == null) throw new Error('the fixture plugin is not in the bundle');
const before = entry.slice(0, entry.indexOf('elythia-plugin-deps-fixture'));
const chunk = [...before.matchAll(/import\(`\.\/([^`]+\.js)`\)/g)].at(-1)?.[1];
if (chunk == null) throw new Error('the fixture does not load its dependency lazily');
if (!fs.readFileSync(`${dir}/${chunk}`, 'utf8').includes('`         `]')) throw new Error(`${chunk} is not left-pad`);
console.log(`left-pad is bundled in ${chunk}`);
