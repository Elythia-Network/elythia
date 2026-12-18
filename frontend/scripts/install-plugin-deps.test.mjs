/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { test } from 'node:test';
import assert from 'node:assert/strict';
import * as fs from 'node:fs';
import * as os from 'node:os';
import * as path from 'node:path';
import { checkLockfile, checkPluginDir, installAll, main, minimumReleaseAge, pluginFrontendDirs, pnpmEnv, pnpmInstall, pnpmInstallArgs, releaseAgeExclude } from './install-plugin-deps.mjs';

function tmp() {
	return fs.mkdtempSync(path.join(os.tmpdir(), 'plugin-deps-'));
}

function plugin(root, name, files) {
	const dir = path.join(root, name);
	fs.mkdirSync(dir, { recursive: true });
	for (const [f, body] of Object.entries(files)) fs.writeFileSync(path.join(dir, f), body);
	return dir;
}

test('pluginFrontendDirs takes the directory of each entry, relative to the manifest', () => {
	const base = '/w/frontend/packages/frontend';
	assert.deepEqual(pluginFrontendDirs({ aliases: {
		'@mkplugin/b': '../../../plugins/b/frontend/index.ts',
		'@mkplugin/a': '../../../plugins/a/frontend/index.ts',
	} }, base), ['/w/plugins/a/frontend', '/w/plugins/b/frontend']);
	assert.deepEqual(pluginFrontendDirs({}, base), []);
});

test('pnpmInstallArgs pins the lockfile, skips install scripts and sets the release age', () => {
	assert.deepEqual(pnpmInstallArgs('10080'), [
		'install',
		'--frozen-lockfile',
		'--ignore-scripts',
		'--ignore-workspace',
		'--ignore-pnpmfile',
		'--config.manage-package-manager-versions=false',
		'--config.confirm-modules-purge=false',
		'--config.minimum-release-age=10080',
	]);
});

test('minimumReleaseAge reads the core setting', () => {
	assert.equal(minimumReleaseAge('packages:\n  - a\nminimumReleaseAge: 10080 # 7 days\n'), 10080);
	assert.equal(minimumReleaseAge('packages:\n  - a\n'), null);
});

test('checkPluginDir requires a lockfile and refuses local pnpm settings and vue', () => {
	const root = tmp();
	const ok = plugin(root, 'ok', { 'package.json': '{"dependencies":{"x":"1.0.0"}}', 'pnpm-lock.yaml': 'lockfileVersion: 9' });
	assert.deepEqual(checkPluginDir(ok), []);

	const noLock = plugin(root, 'nolock', { 'package.json': '{}' });
	assert.equal(checkPluginDir(noLock).length, 1);

	for (const f of ['pnpm-workspace.yaml', '.npmrc', '.pnpmfile.cjs', '.pnpmfile.mjs']) {
		const d = plugin(root, `with${f}`, { 'package.json': '{}', 'pnpm-lock.yaml': '', [f]: '' });
		assert.equal(checkPluginDir(d).length, 1, f);
	}

	for (const field of ['dependencies', 'devDependencies', 'optionalDependencies']) {
		const d = plugin(root, `vue-${field}`, { 'package.json': JSON.stringify({ [field]: { vue: '3' } }), 'pnpm-lock.yaml': '' });
		assert.equal(checkPluginDir(d).length, 1, field);
	}

	const broken = plugin(root, 'broken', { 'package.json': '{', 'pnpm-lock.yaml': '' });
	assert.equal(checkPluginDir(broken).length, 1);

	for (const field of ['packageManager', 'devEngines', 'pnpm']) {
		const d = plugin(root, `field-${field}`, { 'package.json': JSON.stringify({ [field]: {} }), 'pnpm-lock.yaml': '' });
		assert.equal(checkPluginDir(d).length, 1, field);
	}
});

test('checkPluginDir refuses pnpm settings in the plugin directory above frontend/', () => {
	for (const f of ['pnpm-workspace.yaml', '.npmrc', '.pnpmfile.cjs', '.pnpmfile.mjs']) {
		const root = tmp();
		fs.writeFileSync(path.join(root, f), '');
		const dir = plugin(root, 'frontend', { 'package.json': '{}', 'pnpm-lock.yaml': '' });
		assert.equal(checkPluginDir(dir).length, 1, f);
	}
});

// The entries are the ones pnpm 12 writes for each kind of dependency, and the
// same entries rewritten in YAML forms pnpm does not write but reads.
test('checkLockfile accepts only registry versions', () => {
	const registry = [
		'importers:', '  .:', '    dependencies:',
		'      left-pad:', '        specifier: 1.3.0', '        version: 1.3.0',
		'      lp:', '        specifier: npm:left-pad@1.3.0', '        version: left-pad@1.3.0',
		'      scoped:', '        specifier: 1.0.0', '        version: 1.0.0(vue@3.5.0)',
		'packages:', '  left-pad@1.3.0:', '    resolution: {integrity: sha512-XI5M==}', '',
	].join('\n');
	assert.deepEqual(checkLockfile(registry), []);
	assert.deepEqual(checkLockfile(''), []);
	for (const [what, text] of [
		['git', 'packages:\n  is-number@x:\n    resolution: {gitHosted: true, integrity: sha512-a==, tarball: https://codeload.github.com/u/r/tar.gz/98e8ff1}\n'],
		['directory', 'packages:\n  sub@file:sub:\n    resolution: {directory: sub, type: directory}\n'],
		['git repository', 'packages:\n  r@x:\n    resolution: {commit: abc, repo: https://example.com/r.git, type: git}\n'],
		['block style', 'packages:\n  left-pad@1.3.0:\n    resolution:\n      integrity: sha512-a==\n      tarball: https://example.com/x.tgz\n'],
		['quoted', 'packages:\n  left-pad@1.3.0:\n    resolution: {"integrity": "sha512-a==", "tarball": "https://example.com/x.tgz"}\n'],
		['no resolution', 'packages:\n  left-pad@1.3.0: {}\n'],
		['link', 'importers:\n  .:\n    dependencies:\n      sub2:\n        specifier: link:./sub\n        version: link:sub\n'],
		['quoted file', "importers:\n  .:\n    dependencies:\n      sub:\n        specifier: file:./sub\n        version: 'file:sub'\n"],
		['url', 'importers:\n  .:\n    devDependencies:\n      x:\n        specifier: https://example.com/x.tgz\n        version: https://example.com/x.tgz\n'],
		['peer from a path', 'importers:\n  .:\n    dependencies:\n      x:\n        specifier: 1.0.0\n        version: 1.0.0(sub@file:sub)\n'],
		['optional', 'importers:\n  .:\n    optionalDependencies:\n      x:\n        specifier: x\n        version: link:x\n'],
	]) {
		assert.ok(checkLockfile(text).length >= 1, what);
	}
	assert.equal(checkLockfile('packages: [').length, 1, 'broken yaml');
	assert.equal(checkLockfile('7').length, 1, 'not a mapping');
});

test('checkPluginDir reads the lockfile', () => {
	const dir = plugin(tmp(), 'git', { 'package.json': '{}', 'pnpm-lock.yaml': 'packages:\n  r@x:\n    resolution: {commit: abc, repo: r, type: git}\n' });
	assert.equal(checkPluginDir(dir).length, 1);
});

test('main installs from the manifest and returns the exit code', () => {
	const root = tmp();
	const ws = path.join(root, 'pnpm-workspace.yaml');
	fs.writeFileSync(ws, 'minimumReleaseAge: 10080\n');
	const dir = plugin(root, 'plugins/a/frontend', { 'package.json': '{}', 'pnpm-lock.yaml': '' });
	const manifestPath = path.join(root, 'manifest.json');
	fs.writeFileSync(manifestPath, JSON.stringify({ aliases: { '@mkplugin/a': 'plugins/a/frontend/index.ts' } }));
	const quiet = (fn) => { const log = console.log; console.log = () => {}; try { return fn(); } finally { console.log = log; } };

	const noPolicy = path.join(root, 'no-plugin-deps.yaml');
	assert.equal(main({ manifestPath: path.join(root, 'none.json'), workspacePath: ws, policyPath: noPolicy, run: () => 1 }), 0, 'no manifest: nothing to do');
	const ran = [];
	assert.equal(quiet(() => main({ manifestPath, workspacePath: ws, policyPath: noPolicy, run: (d, env) => { ran.push([d, env]); return 0; } })), 0);
	assert.deepEqual(ran, [[dir, { pnpm_config_minimum_release_age: '10080', pnpm_config_minimum_release_age_exclude: '[]' }]]);
	// plugin-deps.yaml の版を限った例外を渡す
	const policyPath = path.join(root, 'plugin-deps.yaml');
	fs.writeFileSync(policyPath, "minimumReleaseAgeExclude:\n  - a@1.2.3\n  - '@s/b@4.5.6'\n");
	ran.length = 0;
	assert.equal(quiet(() => main({ manifestPath, workspacePath: ws, policyPath, run: (d, env) => { ran.push([d, env]); return 0; } })), 0);
	assert.deepEqual(ran, [[dir, { pnpm_config_minimum_release_age: '10080', pnpm_config_minimum_release_age_exclude: '["a@1.2.3","@s/b@4.5.6"]' }]]);
	const err = console.error;
	console.error = () => {};
	try {
		assert.equal(quiet(() => main({ manifestPath, workspacePath: ws, policyPath: noPolicy, run: () => 1 })), 1, 'a failed install fails the build');
		// 版を限らない例外があれば、何も入れずに落とす
		fs.writeFileSync(policyPath, 'minimumReleaseAgeExclude:\n  - a\n');
		const ranBad = [];
		assert.equal(main({ manifestPath, workspacePath: ws, policyPath, run: (d) => { ranBad.push(d); return 0; } }), 1, 'an unpinned exception: refuse');
		assert.deepEqual(ranBad, []);
		fs.writeFileSync(ws, 'packages: []\n');
		assert.equal(main({ manifestPath, workspacePath: ws, policyPath: noPolicy, run: () => 0 }), 1, 'no release age: refuse');
	} finally {
		console.error = err;
	}
});

test('installAll installs only plugins with a package.json, with the core release age', () => {
	const root = tmp();
	const withDeps = plugin(root, 'with', { 'package.json': '{}', 'pnpm-lock.yaml': '' });
	const without = plugin(root, 'without', { 'index.ts': '' });
	const calls = [];
	const failures = installAll({
		dirs: [withDeps, without],
		releaseAge: 10080,
		run: (dir, env) => { calls.push([dir, env]); return 0; },
		log: () => {},
	});
	assert.deepEqual(failures, []);
	assert.deepEqual(calls, [[withDeps, { pnpm_config_minimum_release_age: '10080', pnpm_config_minimum_release_age_exclude: '[]' }]]);
});

test('releaseAgeExclude accepts only entries pinned to one version', () => {
	assert.deepEqual(releaseAgeExclude(null), { exclude: [], errors: [] });
	assert.deepEqual(releaseAgeExclude('minimumReleaseAgeExclude: []\n'), { exclude: [], errors: [] });
	assert.deepEqual(releaseAgeExclude('# nothing\n'), { exclude: [], errors: [] });
	const ok = releaseAgeExclude("minimumReleaseAgeExclude:\n  - matrix-js-sdk@45.4.0\n  - '@matrix-org/matrix-sdk-crypto-wasm@19.3.1'\n  - a.b_c-d@1.0.0-rc.1\n");
	assert.deepEqual(ok, { exclude: ['matrix-js-sdk@45.4.0', '@matrix-org/matrix-sdk-crypto-wasm@19.3.1', 'a.b_c-d@1.0.0-rc.1'], errors: [] });
	assert.deepEqual(releaseAgeExclude('minimumReleaseAgeExclude:\n  - JSONStream@1.3.5\n').exclude, ['JSONStream@1.3.5']);
	for (const bad of ['a', '@s/a', 'a@*', 'a@^1.0.0', 'a@1.x', 'a@1.0', '@s/*', 'a@1.0.0 || 2.0.0', 'a@>=1.0.0', '*', 'a@1.0.0+build', ' a@1.0.0']) {
		const r = releaseAgeExclude(`minimumReleaseAgeExclude:\n  - '${bad}'\n`);
		assert.deepEqual(r.exclude, [], bad);
		assert.equal(r.errors.length, 1, bad);
	}
	assert.equal(releaseAgeExclude('minimumReleaseAgeExclude:\n  - 1\n').errors.length, 1);
	assert.equal(releaseAgeExclude('minimumReleaseAgeExclude: a@1.0.0\n').errors.length, 1);
	assert.equal(releaseAgeExclude('minimumReleaseAgeExclude: [\n').errors.length, 1);
	// 綴り違いのキーや、形の違う文書は黙って空にしない
	assert.equal(releaseAgeExclude('minimumReleaseAgeExcludes:\n  - a@1.0.0\n').errors.length, 1);
	assert.equal(releaseAgeExclude('- a@1.0.0\n').errors.length, 1);
	assert.equal(releaseAgeExclude('a@1.0.0\n').errors.length, 1);
	assert.deepEqual(releaseAgeExclude('---\n'), { exclude: [], errors: [] });
});

test('pnpmInstall runs pnpm with the release age settings only from the core', () => {
	const saved = process.env.PNPM_CONFIG_MINIMUM_RELEASE_AGE_EXCLUDE;
	process.env.PNPM_CONFIG_MINIMUM_RELEASE_AGE_EXCLUDE = '["*"]';
	try {
		const calls = [];
		const status = pnpmInstall('/p', { pnpm_config_minimum_release_age: '10080', pnpm_config_minimum_release_age_exclude: '[]' }, (cmd, args, opts) => {
			calls.push({ cmd, args, opts });
			return { status: 0 };
		});
		assert.equal(status, 0);
		assert.equal(calls[0].cmd, 'pnpm');
		assert.equal(calls[0].opts.cwd, '/p');
		assert.ok(calls[0].args.includes('--config.minimum-release-age=10080'));
		assert.equal(calls[0].opts.env.pnpm_config_minimum_release_age_exclude, '[]');
		assert.equal(calls[0].opts.env.PNPM_CONFIG_MINIMUM_RELEASE_AGE_EXCLUDE, undefined);
	} finally {
		if (saved == null) delete process.env.PNPM_CONFIG_MINIMUM_RELEASE_AGE_EXCLUDE;
		else process.env.PNPM_CONFIG_MINIMUM_RELEASE_AGE_EXCLUDE = saved;
	}
});

test('pnpmEnv drops inherited release age settings in any spelling and keeps the rest', () => {
	const base = {
		PATH: '/bin',
		pnpm_config_store_dir: '/store',
		pnpm_config_minimum_release_age_exclude: '["*"]',
		PNPM_CONFIG_MINIMUM_RELEASE_AGE_EXCLUDE: '["*"]',
		npm_config_minimum_release_age_exclude: '["*"]',
		'npm_config_minimum-release-age': '0',
		NPM_CONFIG_MINIMUM_RELEASE_AGE: '0',
		pnpm_config_trust_lockfile: 'true',
		PNPM_CONFIG_REGISTRY_SUPPORTS_TIME_FIELD: 'false',
		npm_config_reference_time: '2099-01-01',
		pnpm_config_minimumReleaseAgeExclude: '["*"]',
	};
	const env = pnpmEnv(base, { pnpm_config_minimum_release_age: '10080', pnpm_config_minimum_release_age_exclude: '[]' });
	assert.deepEqual(env, {
		PATH: '/bin',
		pnpm_config_store_dir: '/store',
		pnpm_config_minimum_release_age: '10080',
		pnpm_config_minimum_release_age_exclude: '[]',
	});
});

test('the core plugin-deps.yaml is valid', () => {
	const text = fs.readFileSync(path.join(import.meta.dirname, '..', 'plugin-deps.yaml'), 'utf8');
	assert.deepEqual(releaseAgeExclude(text).errors, []);
});

test('installAll reports a refused plugin and a failed install, and does not run the refused one', () => {
	const root = tmp();
	const refused = plugin(root, 'refused', { 'package.json': '{}' });
	const failing = plugin(root, 'failing', { 'package.json': '{}', 'pnpm-lock.yaml': '' });
	const ran = [];
	const failures = installAll({
		dirs: [refused, failing],
		releaseAge: 10080,
		run: (dir) => { ran.push(dir); return 1; },
		log: () => {},
	});
	assert.equal(failures.length, 2);
	assert.deepEqual(ran, [failing]);
});
