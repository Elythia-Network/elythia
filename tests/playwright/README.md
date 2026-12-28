# Playwright e2e (#744)

Elythia 向けの Playwright e2e。spec は upstream Misskey TS の API 互換挙動を
期待値として書き、Elythia backend に対して走らせて drop-in 互換 regression を
検出する。

## 使い方

```bash
# stack 起動 (postgres / redis / mkgo)
make playwright-up

# Playwright runner で spec 実行
make playwright-test

# stack 停止 (volume 削除)
make playwright-down
```

## 構成

```
[Playwright runner] → [nginx (TLS)] → [mkgo] → [postgres / redis]
```

frontend asset を組み込んだ Elythia に対して実ブラウザから叩く。nginx は
self-signed cert で TLS を終端する (spec 側は `ignoreHTTPSErrors` で受ける)。

## upstream / elythia の分割

```
specs/
├── upstream/       # upstream Misskey にも存在する機能の検証
│   ├── ui/         # ブラウザを駆動する (243 spec)
│   └── api/        # API の shape / 挙動 (96 spec)
└── elythia/        # Elythia 独自機能の検証と、helper のガード、見た目の差分、設定の表 (49 件)
```

### ui と api の境界

**判定は `page` fixture を使うかどうかで行う。** ブラウザを駆動するなら `ui/`、
使わないなら `api/`。

**`ui/` はブラウザを駆動する。** クリックや入力を伴うものだけでなく、`page.goto` して
HTTP status やリダイレクト先を見るだけの spec、`page.setContent` で iframe を張って
描画を確かめる spec も含む。画面が出せなければ落ちる以上、それは UI の検証にあたる。

**`api/` はブラウザを一切使わない。** `request` fixture で API を叩き、レスポンスの
shape や挙動を検証する spec。

分割前は `ui/` という名前のディレクトリに API 検証が混ざっており、**名前と中身が
一致していなかった**。「UI が壊れていないか」を知りたいときにどれを見ればよいか
分からない状態だったので、実態で分けた。

この判定条件は 2 度直している。いずれも「何をもって UI 検証と呼ぶか」を狭く取り
すぎたのが原因。

  - 分割時は「クリック等の操作があるか / 要素の表示を検証しているか」で振り分けた。
    **`page.goto` してレスポンスの status だけを見る spec がどちらにも当たらず**
    api 側へ落ち (70 件)、`upstream/api/ui/` という自己矛盾したパスが生まれた
  - 次に `page.goto` の有無へ改めたが、今度は **`uiSigninAsRoot()` のような helper
    経由で遷移する spec と、`page.setContent()` で iframe を張る spec** が漏れた
    (`post_note` / `embed` の 2 件)。どちらも実ブラウザでの操作そのものを見ている

`page` fixture を使うかどうかなら、遷移の書き方に依存しない。

この境界は「どちらが上等か」ではない。API の shape 検証は drop-in 互換の regression
検出に不可欠で、UI 操作より速く安定する。両方を別々に育てる。

**290 spec が `upstream/`、11 spec が `elythia/`。** 分割時に全 spec を確認したが、Elythia 独自
機能 (cherrypick 由来の chat 拡張、`mkGoVersion` 等の additive field) を検証するものは
1 件も無かった。むしろ `i/profile_extra.spec.ts` のように **Elythia 拡張を明示的に scope
外としている** spec もある。

`elythia/` の 11 件のうち 9 件は、公式 image では通らない。`ui/about_elythia.spec.ts` (#2700)
は Elythia 固有ページ `/about-elythia` を開く。`ui/boot_error_reload.spec.ts`
(#2786) は fork の `2026.7.0-mk.22c` で足した `#mkBootReload` を見る。
`ui/csp_enforce.spec.ts` (#2788) は Elythia 独自キー
`frontendContentSecurityPolicy` が返す CSP header を見るので、公式 image では
header 自体が無い。`ui/note_report_abuse_via_menu.spec.ts` と
`ui/user_report_abuse_via_menu.spec.ts` (#2879) は fork の `2026.9.0-mk.1` で入れた
通報の定型フォーム (`data-testid="abuse-report-details"` やカテゴリの `MkSelect`) を
見るので、公式 image では要素自体が無い。`ui/profile_moderation_note_button_align.spec.ts`
(#2926) はモデレーションノート追加ボタンの中央揃えを幾何で測るが、**純正はこれを
今も直していない**ので公式 image では左に寄ったまま落ちる。
`ui/federation_health_render.spec.ts` (#2944) は Elythia 独自の
`admin/federation/{delivery,inbox}-health` を叩くタブを見るので、公式 image では
endpoint 自体が無い。`ui/profile_avatar_lightbox.spec.ts` (#3124) は fork の
`2026.9.0-mk.38` で入れた「プロフィールのアイコンを押すと拡大表示する」を見るが、
**純正のアイコンは押せない素の画像**なので公式 image では何も開かない。
`ui/embed_iframe_id.spec.ts` (#3892) は埋め込みページが親ウィンドウ以外から届いた
`iframeId` を受けないことを見るが、**純正は送り元を確かめない**ので公式 image では落ちる。
残る 3 件は Elythia の機能ではなく、spec の helper そのもののガードで、
`ui/route_not_found_guard.spec.ts` (#4025) は `gotoRoute` / `expectRoutedPage` が
not-found のページを落とすことを、`ui/signin_state_guard.spec.ts` (#4026) はサインインの
helper が本当にその利用者になることを、`ui/known_page_errors.spec.ts` (#4635) は
全ルートの表の spec が除く page error の判定を見る。helper は backend に依らないので、1 つの
backend で見れば足りる。**`make playwright-ts-test` は `specs/upstream` に絞ってある**
ので、TS backend 実行がこれらで落ちることはない。

この境界には 2 つの意味がある。

  - **`upstream/` の spec は Misskey TS backend に対しても通る**。`make playwright-ts-test`
    と CI の `workflow_dispatch` 実行がそれを担保している。期待値そのものが upstream の
    実挙動と一致していることの検証になる。例外は、Elythia の frontend で足した `data-testid` で
    要素を取る spec で、公式 image には要素が無いので落ちる (既知の例外。
    [docs/playwright.md](../../docs/playwright.md#elythia-で足した-data-testid-を使う-spec-は公式-image-では落ちる))
  - **本家へ還元しやすい**。`upstream/` の spec は本家にも存在する機能を検証しているので、
    本家の Playwright スイートへ持っていける (Elythia で足した `data-testid` で要素を取るものは、
    本家に `data-testid` を足さないと持っていけない)

Elythia 独自機能の spec を書くときは `elythia/` に置く。そちらは TS backend では通らないので、
`upstream/` に混ぜると `playwright-ts-test` が壊れる。本家にもある要素に `data-testid` だけを
足して取る spec は、例外として `upstream/` に置く (上の例外)。

## ライセンスヘッダ

全 spec と fixtures に SPDX ヘッダを付けている。

```
/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */
```

Elythia リポジトリ自体が AGPL-3.0 なのでファイル単位のヘッダは必須ではないが、**由来を
明示する**ために入れている。本家の SPDX チェック
(`.github/workflows/check-spdx-license-id.yml`) は `SPDX-FileCopyrightText: syuilo and
misskey-project` **または** `SPDX-License-Identifier: AGPL-3.0-only` の OR 条件なので、
この表記のままでも本家 CI は通る。

## ディレクトリ構造

```
tests/playwright/
├── playwright.config.ts        # chromium のみ (`projects` は定義していない)
├── global-setup.ts             # Redis flush / root 確保 / registration open / quota purge
├── package.json                # @playwright/test 依存
├── Dockerfile.runner           # Playwright runner image
├── instance.yml                # Elythia config
├── nginx/                      # self-signed TLS を終端する reverse proxy
├── specs/
│   ├── upstream/ui/            # ブラウザを駆動する (243 spec)
│   ├── upstream/api/           # API の shape / 挙動 (96 spec)
│   └── elythia/                # Elythia 独自と helper のガード、見た目の差分 (ui/visual/)、設定の表 (ui/settings/) (49 件)
└── fixtures/                   # 26 ファイル
    ├── api.ts                  # POST /api/<endpoint> ラッパ
    ├── auth.ts                 # signup / signin helper
    ├── ui_auth.ts              # ブラウザのサインイン (root は保存した state を読み込む)
    ├── ui_route.ts             # gotoRoute / expectRoutedPage (not-found を落とす)
    ├── quota.ts                # role policy 上限の後始末
    ├── visual.ts               # 見た目の差分の種まきと撮り方 (docs/playwright.md の「見た目の差分」)
    ├── settings_table.ts       # 設定の表の 1 行を回す (docs/playwright.md の「設定の表」)
    └── ...                     # abuse_report / backend / chat / files / notes / notifications / rate_limit / streaming / timeline / ui_click / ui_folder / ui_input
```

## 並列度

**1 スタックに対しては直列で回すしかない** (`workers: 1`)。397 spec のうち 194 が
共有の root (alice) で**ブラウザでサインインした状態**を使い (helper 経由が 193 で、
`upstream/ui/signin.spec.ts` だけ signin フォームを直接駆動する。数え方は
`grep -rlE 'uiSigninAsRoot|signinAdmin|runMetaRow|runPolicyRow' specs --include='*.spec.ts' | wc -l` に 1 を足す)、
さらに 45 が root ではサインインせずに root の token で API を叩く (`root.json` を読み、root で
サインインしないもの。数え方は
`grep -rl 'root.json' specs --include='*.spec.ts' | xargs grep -LE 'uiSigninAsRoot|signinAdmin|runMetaRow|runPolicyRow' | grep -v '/signin.spec.ts$' | wc -l`)。instance meta は全 spec が共有する。Playwright は
ファイル単位で並列化するので、`workers` を上げると `profile_iscat_toggle` と
`profile_isbot_toggle` が同じアカウントを、`admin_branding_save` と
`about_page_render` が同じ meta を取り合う。root の quota
(antenna 5 / webhook 3 / clip 10) を消費する spec も 18 ある。

**並列度はスタックごと分けることでしか稼げない。** CI は `PLAYWRIGHT_SHARD=i/11` で 11 job に
分けて、それぞれ独立した stack を立てる (#2609)。割り振りは所要時間で均す
(`shard-plan.mjs` と `shard-durations.json`、#4026。[docs/playwright.md](../../docs/playwright.md#shard-の割り振り))。

## design 原則

- spec は backend-agnostic (= TS / Elythia 両方で同 spec が pass するべき)。例外は Elythia で足した `data-testid` を使う spec (上の「境界」)
- 失敗 = 非互換 / regression として issue 化する運用
- pytest 版の drop-in e2e (`tests/dropin/`) / cypress 版 (`tests/dropin-frontend/`) は
  別系統として並走する。前者は TS ↔ Elythia の切替、後者は 3 TS インスタンスでの
  frontend 互換を見ており、守備範囲が重ならない
