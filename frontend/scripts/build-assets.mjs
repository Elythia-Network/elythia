/*
 * SPDX-FileCopyrightText: syuilo and misskey-project
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// 本家はここで、publishTarballInsteadOfProvideRepositoryUrl が有効なときにソースの
// 書庫 (built/tarball) を作る。Elythia は /tarball/ を配信しない (providesTarball は
// 常に false。#2700) ので、書庫を作る処理 (scripts/tarball.mjs) と、それだけが使って
// いた依存の tar / ignore-walk を外した。
// `pnpm build` / `pnpm dev` / Dockerfile.bundled が呼ぶので、ファイルと script は残す。
