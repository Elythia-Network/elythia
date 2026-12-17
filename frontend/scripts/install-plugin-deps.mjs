/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// Installs the npm dependencies of server plugins' frontends (#4481).
//
// プラグインの frontend (plugins/<名前>/frontend/) は本体の workspace の外にあり、Vite は
// import したファイルの場所から node_modules を探す (vue だけは @vitejs/plugin-vue の
// dedupe で本体のものを使う)。依存を持つプラグインは、その場所に node_modules が要る。
//
// **規則は本体が決める。** lockfile で固定し (--frozen-lockfile)、install script を
// 動かさず (--ignore-scripts)、公開から間もない版を入れない (本体の pnpm-workspace.yaml の
// minimumReleaseAge)。本体の allowBuilds と minimumReleaseAgeExclude は引き継がないので、
// 本体より厳しい。
//
// プラグインが規則を緩める経路は塞ぐ。pnpm は cwd から上へ pnpm-workspace.yaml を探し、
// 見つけた workspace の .npmrc・.pnpmfile.cjs (任意の JS が走る)・lockfile を使うので、
// --ignore-workspace と --ignore-pnpmfile を渡したうえで、プラグインのディレクトリに
// 置かれた設定のファイルも拒む。package.json の packageManager は別の版の pnpm
// (minimumReleaseAge を知らない版) に切り替えさせうるので拒み、切り替えも止める。
// registry の外 (git・tarball・ディレクトリ) の依存には公開時刻が無く、release age が
// かからないので、lockfile にあれば拒む。
//
// build-pre.mjs から呼ぶ。全部のビルドの経路 (pnpm build、Dockerfile.bundled の
// pnpm build-pre) が通る場所なので、経路ごとに段を足さなくて済む。

import * as fs from 'node:fs';
import * as path from 'node:path';
import { spawnSync } from 'node:child_process';
import { pathToFileURL } from 'node:url';
import { load as loadYaml } from 'js-yaml';

const frontendRoot = path.resolve(import.meta.dirname, '..');
const defaultManifestPath = path.join(frontendRoot, 'packages/frontend/mk-plugins.generated.json');

/** Files that would change how pnpm installs, refused in a plugin. */
const PNPM_SETTING_FILES = ['pnpm-workspace.yaml', '.npmrc', '.pnpmfile.cjs', '.pnpmfile.mjs'];

/** package.json fields that would change how pnpm installs, refused in a plugin. */
const PNPM_SETTING_FIELDS = ['packageManager', 'devEngines', 'pnpm'];

/**
 * Returns the frontend directories of the plugins in the manifest that
 * tools/pluginbuild writes. The aliases point at each plugin's entry file,
 * relative to packages/frontend.
 * @param {{ aliases?: Record<string, string> }} manifest
 * @param {string} base the directory the aliases are relative to
 * @returns {string[]}
 */
export function pluginFrontendDirs(manifest, base) {
	return Object.values(manifest.aliases ?? {})
		.map(entry => path.dirname(path.resolve(base, entry)))
		.sort();
}

/**
 * Reads minimumReleaseAge (minutes) from the core's pnpm-workspace.yaml.
 * @param {string} text
 * @returns {number | null}
 */
export function minimumReleaseAge(text) {
	const m = /^minimumReleaseAge:\s*(\d+)/m.exec(text);
	return m ? Number(m[1]) : null;
}

/**
 * Packages a plugin must take from the core, not install itself. vue は本体の
 * ものに dedupe されるので、入れても使われず、型だけが二重になる。
 */
const CORE_PACKAGES = ['vue'];

/**
 * Reports why a plugin's frontend directory cannot be installed, or [] when it
 * can. A directory without package.json has no dependencies and is skipped by
 * the caller.
 * @param {string} dir
 * @returns {string[]}
 */
export function checkPluginDir(dir) {
	const errors = [];
	const lockPath = path.join(dir, 'pnpm-lock.yaml');
	if (!fs.existsSync(lockPath)) {
		errors.push('pnpm-lock.yaml が無い (依存は lockfile で固定する)');
	} else {
		errors.push(...checkLockfile(fs.readFileSync(lockPath, 'utf8')));
	}
	// frontend/ と、その上のプラグインのディレクトリ (plugins/<名前>/) の両方を見る
	for (const d of [dir, path.dirname(dir)]) {
		for (const name of PNPM_SETTING_FILES) {
			if (fs.existsSync(path.join(d, name))) {
				errors.push(`${path.relative(path.dirname(dir), path.join(d, name))} を置かない (入れ方の規則は本体が決める)`);
			}
		}
	}
	let pkg;
	try {
		pkg = JSON.parse(fs.readFileSync(path.join(dir, 'package.json'), 'utf8'));
	} catch (err) {
		errors.push(`package.json を読めない: ${err.message}`);
		return errors;
	}
	for (const field of PNPM_SETTING_FIELDS) {
		if (pkg[field] != null) {
			errors.push(`package.json に ${field} を書かない (入れ方の規則は本体が決める)`);
		}
	}
	for (const field of ['dependencies', 'devDependencies', 'optionalDependencies']) {
		for (const name of CORE_PACKAGES) {
			if (pkg[field]?.[name] != null) {
				errors.push(`${field} に ${name} を書かない (本体のものを使う)`);
			}
		}
	}
	return errors;
}

/**
 * Reports the lockfile entries that do not come from the registry. git・tarball・
 * ディレクトリの依存には公開時刻が無く、minimumReleaseAge で判定できない。
 *
 * **YAML として読み、許す形だけを通す。** --frozen-lockfile は lockfile を書き直さずに
 * 読むので、pnpm が書かない書式 (ブロック形式、引用符) でも同じ意味になる。文字列の
 * 拒否リストでは、その書き換えで素通りされる。
 * @param {string} text the pnpm-lock.yaml
 * @returns {string[]}
 */
export function checkLockfile(text) {
	// 空の lockfile は依存を持たない。package.json と合わなければ --frozen-lockfile が落とす
	if (text.trim() === '') return [];
	let lock;
	try {
		lock = loadYaml(text);
	} catch (err) {
		return [`pnpm-lock.yaml を読めない: ${err.message}`];
	}
	if (lock == null) return [];
	if (typeof lock !== 'object') return ['pnpm-lock.yaml の形が違う'];
	const errors = [];
	// registry の版は resolution に integrity だけを持つ。tarball・commit・directory な
	// どがあれば registry の外
	for (const [name, entry] of Object.entries(lock.packages ?? {})) {
		const keys = Object.keys(entry?.resolution ?? {});
		if (keys.length !== 1 || keys[0] !== 'integrity') {
			errors.push(`lockfile の ${name} が registry の外から取る依存になっている (registry の版だけを使う)`);
		}
	}
	// importers の version は、registry の版なら semver (と peer の括弧。npm: の別名なら
	// 頭に名前@) で、link: や file: などのプロトコルや URL を持たない
	for (const importer of Object.values(lock.importers ?? {})) {
		for (const field of ['dependencies', 'devDependencies', 'optionalDependencies']) {
			for (const [name, dep] of Object.entries(importer?.[field] ?? {})) {
				const version = String(dep?.version ?? '');
				if (!/^(@?[^@\s:/]+(\/[^@\s:/]+)?@)?\d+\.\d+\.\d+[^:]*$/.test(version)) {
					errors.push(`lockfile の ${name} (${version}) が registry の外から取る依存になっている (registry の版だけを使う)`);
				}
			}
		}
	}
	return errors;
}

/**
 * Installs the dependencies of every plugin frontend that has a package.json.
 * @param {{ dirs: string[], releaseAge: number, run: (dir: string, env: Record<string, string>) => number, log?: (msg: string) => void }} opts
 * @returns {string[]} the failures, empty when all succeeded
 */
export function installAll({ dirs, releaseAge, run, log = console.log }) {
	const failures = [];
	for (const dir of dirs) {
		if (!fs.existsSync(path.join(dir, 'package.json'))) continue;
		const errors = checkPluginDir(dir);
		if (errors.length > 0) {
			failures.push(...errors.map(e => `${dir}: ${e}`));
			continue;
		}
		log(`[plugin-deps] ${dir}`);
		const status = run(dir, { pnpm_config_minimum_release_age: String(releaseAge) });
		if (status !== 0) failures.push(`${dir}: pnpm install が失敗した (exit ${status})`);
	}
	return failures;
}

/**
 * The arguments of the pnpm install for one plugin.
 * @param {string} releaseAge minutes
 * @returns {string[]}
 */
export function pnpmInstallArgs(releaseAge) {
	return [
		'install',
		'--frozen-lockfile',
		'--ignore-scripts',
		// 上の階層の workspace と、その pnpmfile を使わせない
		'--ignore-workspace',
		'--ignore-pnpmfile',
		// packageManager で別の版の pnpm に切り替えさせない
		'--config.manage-package-manager-versions=false',
		// node_modules を作り直す確認で止めない (TTY が無いと落ちる)
		'--config.confirm-modules-purge=false',
		`--config.minimum-release-age=${releaseAge}`,
	];
}

function pnpmInstall(dir, env) {
	const res = spawnSync('pnpm', pnpmInstallArgs(env.pnpm_config_minimum_release_age), {
		cwd: dir,
		stdio: 'inherit',
		env: { ...process.env, ...env },
		// Windows では pnpm は pnpm.cmd なので、shell を通さないと見つからない
		shell: process.platform === 'win32',
	});
	if (res.error) console.error(`[plugin-deps] pnpm を起動できない: ${res.error.message}`);
	return res.status ?? 1;
}

/**
 * @param {{ manifestPath?: string, workspacePath?: string, run?: (dir: string, env: Record<string, string>) => number }} [opts]
 * @returns {number} the exit code
 */
export function main({ manifestPath = defaultManifestPath, workspacePath = path.join(frontendRoot, 'pnpm-workspace.yaml'), run = pnpmInstall } = {}) {
	if (!fs.existsSync(manifestPath)) return 0;
	const manifest = JSON.parse(fs.readFileSync(manifestPath, 'utf8'));
	const releaseAge = minimumReleaseAge(fs.readFileSync(workspacePath, 'utf8'));
	if (releaseAge == null) {
		console.error('[plugin-deps] 本体の pnpm-workspace.yaml から minimumReleaseAge を読めない');
		return 1;
	}
	const failures = installAll({
		dirs: pluginFrontendDirs(manifest, path.dirname(manifestPath)),
		releaseAge,
		run,
	});
	for (const f of failures) console.error(`[plugin-deps] ${f}`);
	return failures.length > 0 ? 1 : 0;
}

if (process.argv[1] != null && import.meta.url === pathToFileURL(process.argv[1]).href) {
	process.exit(main());
}
