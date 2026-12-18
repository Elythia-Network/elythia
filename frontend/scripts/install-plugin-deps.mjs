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
// 本体より厳しい。7 日の例外は、版を限ったものだけを plugin-deps.yaml に置ける (#4486)。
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
const defaultPolicyPath = path.join(frontendRoot, 'plugin-deps.yaml');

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

// 名前@x.y.z (プレリリースの -rc.1 なども許す)。範囲・`*`・名前だけは通さない。名前の
// 大文字は、古いパッケージ (JSONStream など) にあるので許す
const PINNED_SPEC = /^(@[A-Za-z0-9][A-Za-z0-9._-]*\/)?[A-Za-z0-9][A-Za-z0-9._-]*@\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$/;

/**
 * Reads the release age exceptions for plugin dependencies from plugin-deps.yaml.
 * Every entry must name one version (`name@x.y.z`).
 *
 * **版を限らない例外は拒む。** 名前だけや範囲を許すと、その名前の次の版まで 7 日を
 * 待たずに入る。7 日の規則は、乗っ取られた公開を避けるためのもの。
 * @param {string | null} text the file, or null when it does not exist
 * @returns {{ exclude: string[], errors: string[] }}
 */
export function releaseAgeExclude(text) {
	// コメントだけのファイルは空 (この js-yaml は空の文書を読むと例外になる)
	if (text == null || !/^[ \t]*[^#\s]/m.test(text)) return { exclude: [], errors: [] };
	let doc;
	try {
		doc = loadYaml(text);
	} catch (err) {
		return { exclude: [], errors: [`plugin-deps.yaml を読めない: ${err.message}`] };
	}
	if (doc == null) return { exclude: [], errors: [] };
	// 綴りを違えたキーは黙って無視せず落とす (書いたのに効かない、を避ける)
	if (typeof doc !== 'object' || Array.isArray(doc)) return { exclude: [], errors: ['plugin-deps.yaml の形が違う (minimumReleaseAgeExclude: の配列を書く)'] };
	const unknown = Object.keys(doc).filter(k => k !== 'minimumReleaseAgeExclude');
	if (unknown.length > 0) return { exclude: [], errors: [`plugin-deps.yaml に知らないキーがある: ${unknown.join(', ')}`] };
	const list = doc.minimumReleaseAgeExclude ?? [];
	if (!Array.isArray(list)) return { exclude: [], errors: ['plugin-deps.yaml の minimumReleaseAgeExclude が配列でない'] };
	const errors = [];
	const exclude = [];
	for (const entry of list) {
		if (typeof entry === 'string' && PINNED_SPEC.test(entry)) {
			exclude.push(entry);
		} else {
			errors.push(`plugin-deps.yaml の ${JSON.stringify(entry)} は版を限っていない (名前@x.y.z で書く)`);
		}
	}
	return { exclude, errors };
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
 *
 * **例外の一覧は、空でも必ず渡す。** 渡さないと、ビルドを流す環境の
 * pnpm_config_minimum_release_age_exclude がそのまま pnpm に届き、版を限らない例外が
 * 入りうる。
 * @param {{ dirs: string[], releaseAge: number, exclude?: string[], run: (dir: string, env: Record<string, string>) => number, log?: (msg: string) => void }} opts
 * @returns {string[]} the failures, empty when all succeeded
 */
export function installAll({ dirs, releaseAge, exclude = [], run, log = console.log }) {
	const failures = [];
	for (const dir of dirs) {
		if (!fs.existsSync(path.join(dir, 'package.json'))) continue;
		const errors = checkPluginDir(dir);
		if (errors.length > 0) {
			failures.push(...errors.map(e => `${dir}: ${e}`));
			continue;
		}
		log(`[plugin-deps] ${dir}`);
		const status = run(dir, {
			pnpm_config_minimum_release_age: String(releaseAge),
			pnpm_config_minimum_release_age_exclude: JSON.stringify(exclude),
		});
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

// pnpm は pnpm_config_ と npm_config_ の両方を、大文字でも読む。リリースの時刻の規則に
// 関わる設定だけは、ビルドを流す環境から引き継がない。綴りの揺れ (大文字、`-`、
// camelCase) は、小文字にして区切りを消してから比べる
const RELEASE_AGE_SETTINGS = /^p?npmconfig(?:minimumreleaseage|trustlockfile|registrysupportstimefield|referencetime)/;

/**
 * The environment of the pnpm install: the inherited one without the settings
 * of the release age rule, plus the core's values.
 *
 * **外の環境変数で規則を緩めさせない。** 本体の値と別の綴り (大文字、npm_config_) で
 * 例外の一覧を渡されると、どちらが効くかは pnpm 次第になる。
 * @param {Record<string, string | undefined>} base the inherited environment
 * @param {Record<string, string>} env the core's values
 * @returns {Record<string, string | undefined>}
 */
export function pnpmEnv(base, env) {
	const out = {};
	for (const [k, v] of Object.entries(base)) {
		if (!RELEASE_AGE_SETTINGS.test(k.toLowerCase().replace(/[-_]/g, ''))) out[k] = v;
	}
	return { ...out, ...env };
}

/**
 * Runs the pnpm install for one plugin.
 * @param {string} dir
 * @param {Record<string, string>} env the core's values (installAll)
 * @param {typeof spawnSync} [spawn]
 * @returns {number} the exit status
 */
export function pnpmInstall(dir, env, spawn = spawnSync) {
	const res = spawn('pnpm', pnpmInstallArgs(env.pnpm_config_minimum_release_age), {
		cwd: dir,
		stdio: 'inherit',
		env: pnpmEnv(process.env, env),
		// Windows では pnpm は pnpm.cmd なので、shell を通さないと見つからない
		shell: process.platform === 'win32',
	});
	if (res.error) console.error(`[plugin-deps] pnpm を起動できない: ${res.error.message}`);
	return res.status ?? 1;
}

/**
 * @param {{ manifestPath?: string, workspacePath?: string, policyPath?: string, run?: (dir: string, env: Record<string, string>) => number }} [opts]
 * @returns {number} the exit code
 */
export function main({ manifestPath = defaultManifestPath, workspacePath = path.join(frontendRoot, 'pnpm-workspace.yaml'), policyPath = defaultPolicyPath, run = pnpmInstall } = {}) {
	if (!fs.existsSync(manifestPath)) return 0;
	const manifest = JSON.parse(fs.readFileSync(manifestPath, 'utf8'));
	const releaseAge = minimumReleaseAge(fs.readFileSync(workspacePath, 'utf8'));
	if (releaseAge == null) {
		console.error('[plugin-deps] 本体の pnpm-workspace.yaml から minimumReleaseAge を読めない');
		return 1;
	}
	const policy = releaseAgeExclude(fs.existsSync(policyPath) ? fs.readFileSync(policyPath, 'utf8') : null);
	if (policy.errors.length > 0) {
		for (const e of policy.errors) console.error(`[plugin-deps] ${e}`);
		return 1;
	}
	const failures = installAll({
		dirs: pluginFrontendDirs(manifest, path.dirname(manifestPath)),
		releaseAge,
		exclude: policy.exclude,
		run,
	});
	for (const f of failures) console.error(`[plugin-deps] ${f}`);
	return failures.length > 0 ? 1 : 0;
}

if (process.argv[1] != null && import.meta.url === pathToFileURL(process.argv[1]).href) {
	process.exit(main());
}
