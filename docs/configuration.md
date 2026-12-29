# 設定リファレンス

## 設定ファイル

設定ファイルはMisskey互換のYAML形式。CLIフラグで指定する:

```bash
./built/elythia serve -config .config/default.yml
```

**設定ファイル(と、それを上書きする`MK_*`の環境変数)は、プロセスの起動時に読んだ値を使い続ける。** [メンテナンスモード](deployment.md#メンテナンスモード)を抜けるときの作り直し(DBへの接続とサーバーの中身を作り直す)でも読み直さない。`Supervisor`(`internal/server/lifecycle.go`)が、起動時に読んだ同じ`*config.Config`で作り直すため。設定ファイルを変えたら、プロセスを再起動する。

管理画面の設定(DBの`meta`)は、これとは別の経路で読む。変えると`internal:metaUpdated`が全プロセスに届き、各プロセスが`meta`のキャッシュを捨てる。DeepLのキー(`deeplAuthKey` / `deeplIsPro`)、`enableReactionsBuffering`、`/nodeinfo`の応答も、再起動せずにこれで変わる(#3663)。ただし`/nodeinfo`で捨てるのはサーバーが持つ分だけで、応答には`Cache-Control: public, max-age=600`を付けているので、前段のプロキシやCDN、取得した側は最大10分古いものを持ちうる。通知を取りこぼしたプロセスでは、DeepLのキーは`meta`のキャッシュの期限(5分)で、`/nodeinfo`は応答のキャッシュの期限(10分)で揃う。`enableReactionsBuffering`は、全部のプロセスがflushの周期(30秒)ごとに`meta`から読み直すので、`meta`のキャッシュの期限(5分)で揃う。

### 初回セットアップ

`.config/` 配下には Misskey 本家流儀で `.example` テンプレートを配布している。初回は以下のいずれかを手元の `.config/default.yml` (および `docker.yml`) として複製してから編集する:

```bash
# ローカル開発 / バイナリ直起動
cp .config/default.yml.example .config/default.yml

# Docker / docker-compose
cp .config/docker.yml.example .config/docker.yml
```

`.config/default.yml` と `.config/docker.yml` は `.gitignore` 対象 (operator-local) なので、コピーした手元のファイルが履歴に混入することはない。Docker image は build 時に `.config/docker.yml.example` をコンテナ内の `/app/.config/default.yml` として焼き込むので、運用環境では docker-compose 等で実 config を volume mount で上書きする想定。

## 全設定項目

### 基本設定

| キー | 型 | デフォルト | 説明 |
|---|---|---|---|
| `url` | string | (必須) | サーバーの公開URL (例: `https://misskey.example.com`)。`http`だと、`https`を前提にする相手との連合が壊れる。ホストがlocalhostかループバックのアドレスでなければ、起動時に警告する([効いていない設定の警告](#効いていない設定の警告-3056)) |
| `port` | int | - | HTTPポート。**既定値は無い** (`SetDefault` していないので未指定だと `:0` を listen し、OS が空きポートを割り当てる)。`socket` を使うときを除いて必ず指定する |
| `socket` | string | - | UNIXドメインソケットパス (設定するとTCPの代わりにUDSでリッスン) |
| `chmodSocket` | string | - | UDSファイルのパーミッション (例: `"770"`) |
| `id` | string | `"aidx"` | IDジェネレータ (`aidx`, `aid`, `meid`, `meidg`, `ulid`, `objectid`)。大文字と小文字は区別しない。ほかの値では起動しない (#4556)。以前は、知らない値 (`meidg`を含む) を黙って`aidx`として動かしていた。そのサーバーを上げるときは[deployment.md](deployment.md#id-に知らない値を書いていたサーバーを上げる-4556)。`sinceDate` / `untilDate`と、DBで検索するときの日時の範囲は、日時をこの方式のIDに直して絞る (#4643)。`objectid`は時刻を秒単位で持つので、境目も秒単位になる。**運用の途中で変えない。** 作成時刻はIDから読むので、古い方式のIDと新しい方式のIDは並び順で比べられない。リモートノートの掃除などの「古いものを消す」処理は、古い方式の行を、方式の組み合わせによって「常に対象外」か「年齢に関係なく対象」として扱う (#4542) |
| `setupPassword` | string | - | 初期セットアップ時のパスワード |
| `disableHsts` | bool | `false` | HSTSヘッダーを無効化。`url` が https のとき既定で `Strict-Transport-Security: max-age=15552000; preload` を付ける (upstream ServerService と同値・同条件)。http の構成では `disableHsts` に関わらず付けない — 平文で配っている host に付くと、ブラウザが以後 https でしか開かなくなり max-age の間は戻せない |
| `bcryptCost` | int | `10` | アカウントパスワードの bcrypt work factor (4-31)。upstream は全経路 8 固定で設定不可。**+1 ごとにハッシュ生成も検証も倍**になるので、ログインの待ち時間でもある (実測: 10=約50ms / 12=約185ms / 13=約370ms)。cost は `$2a$NN$` に埋まるので上げても drop-in で TS 側が検証できる。既存利用者のハッシュはログイン成功時に焼き直されるので、上げれば戻ってきた順に移行する。範囲外は警告して既定に落とす |
| `crossOriginOpenerPolicy` | string | `off` | `Cross-Origin-Opener-Policy` の値。`off` / `same-origin-allow-popups` / `same-origin`。upstream はテスト専用の cross-origin-isolation モードでしか出さない。**既定を off にしてあるのは、外部アプリが認証ページをポップアップで開いて閉じるのを待つ形の連携を切りうるため。** MiAuth / OAuth は callbackUrl で完結するので通常は問題にならないが、切れたときの症状から原因に辿り着きにくい。未知の値は警告して無視 |
| `noteHookConcurrency` | int | `GOMAXPROCS * 2` | 投稿後のベストエフォートフック (タイムライン配布 / 通知 / 連合 / チャンネル / 索引 / チャート / webhook) を種別ごとに何本まで同時に走らせるか。**絞らないと応答のテールが伸びる** — 投稿の集中で数百 goroutine が生まれ、応答を返す goroutine と実行機会を奪い合うため (2 CPU の実測で `notes/create` p95 が 105ms → 181ms)。枠は「タイムライン配布」「検索の索引への登録」「その他」に分けてあり (#4557)、遅いフックが配布を止めて反映が遅れるのを防ぐ。**リアクションとノートの削除の配送、削除したノートを索引から外す処理の枠 (それぞれ別) にも同じ値を使う** (#4216。要求の外で積むようになったため)。0 以下は既定値扱い |
| `mediaProxyConcurrency` | int | `GOMAXPROCS / 2` (最低 1) | media proxy の画像処理 (decode/resize/encode) を同時に何本走らせてよいか (#3032)。**ピークメモリの上限**にあたる — 同時に走る本数がそのまま同時に確保される中間バッファの本数になり、内蔵プロキシは API サーバーと同じプロセスなのでそれがインスタンス全体の RSS になる。8 core で AVIF を c=8 流したときの peak RSS の実測は枠 1 → 131MB / 2 → 409MB / 4 → 636MB / 8 → 995MB / 無制限 → 959MB、同条件の jpg→avatar スループットは 30.7 / 45.5 / 63.9 / 71.2 / 71.6 rps。既定は peak RSS -34% をスループット -11% で買う点。枠が 5 秒空かなければ 503 (`?fallback` 指定時はダミー画像) で落とす。0 以下は既定値扱い |
| `enableIpRateLimit` | bool | `true` | IPベースのレート制限を有効化 |
| `disableEndpointRateLimits` | bool | `false` | per-endpoint rate limit table 全体を無効化。Misskey TS の `NODE_ENV=development` 相当で、ベンチマーク等で公正比較する用途専用。**本番で絶対に使わない** |
| `pidFile` | string | - | PIDファイルパス |
| `testMode` | bool | `false` | テスト用エンドポイント(/api/reset-db)を有効化。**本番で絶対に使わない** |
| `enablePprof` | bool | `false` | `/debug/pprof/*` ハンドラを公開。ローカルプロファイリング専用。**本番で絶対に使わない**。`MK_ENABLEPPROF`で上書き可。診断のためどうしても一時的に有効化する場合は、reverse proxy 側で`/debug`を落としてからにする (`deploy/uds/nginx/mkgo.conf`と[deployment.md](deployment.md)のnginx例はどちらも404にしてある)。取得はUDSへ直接 (`curl --unix-socket`)。 |
| `enableMetrics` | bool | `false` | Prometheus `/metrics` エンドポイントを公開。job queue 系 metric (`mk_job_workers_active` / `mk_job_workers_quarantined` / `mk_job_handlers_abandoned` / `mk_job_handler_abandonments_total` / `mk_job_queue_pending` / `mk_job_dispatch_wait_seconds` / `mk_job_processing_seconds` / `mk_job_scale_events_total` / `mk_job_scrape_errors_total`) と、外向きの HTTP の要求の数 `mk_outbound_requests_total{purpose, result}` (#4303。`purpose` は `deliver` (配送) / `fetch` (AP の取得・WebFinger・nodeinfo・リモートの Misskey API (利用者の統計、絵文字のメタデータ)・プラグインの peer。check-host の疎通の診断が読む nodeinfo と WebFinger は `other`) / `media` (media proxy・添付の確認・リモートの絵文字の画像のコピー・URL からのアップロード) / `other`、`result` は `response` (応答あり、status は問わない) / `error` (接続の失敗や応答待ちの時間切れ)。プロキシを替えて送り直しても 1 件、リダイレクトは 1 hop ごとに 1 件。数えるのはサーバーの外向きの client (共有の Transport を使うものと、プラグイン・疎通の診断・OAuth の client) で送る要求で、運営者が設定する外のサービス (captcha、DeepL、NSFW の判定など) への要求も `other` に入る。別の client や Transport を使う経路 (admin/self-check、summaly proxy、動画のサムネイルの生成、object storage、検索、Sentry) は数えない。サーバーの世代ごとの数で、再起動とメンテナンスの作り直しで 0 に戻る) を expose。同じ数は `enableMetrics` に関係なく、1 時間ごとに info のログ `outbound: requests by purpose` にも出す (その 1 時間の数。最初の窓は起動 (`StartBackground`) から数え、それより前の起動の処理の中の要求は `/metrics` にだけ入る。要求が無ければ出さず、止めるときは最後の行の後の数を出す。止める途中で終わった要求は、最後の行に入らないことがある)。認証無しで公開されるため、外部公開する場合は nginx / LB ACL で access 制限すること。job queue 系の詳細は `docs/design/auto-scale-job-workers.md` §6.1。`MK_ENABLEMETRICS`で上書き可。 |
| `jobQueueDriver` | string | `"mkq"` | ジョブキュー実装の選択。**指定できるのは `mkq` だけ** (BullMQ wire-compatible で admin queue 画面が Misskey TS frontend 前提のまま動く + per-queue concurrency / rate-limit が効く)。legacy の `asynq` は #2985 で削除済みで、明示すると**起動エラー**になる (黙って別の driver で起動しないため。行を消せば既定の `mkq`)。**移行は片道** — asynq の未処理ジョブは Redis の `asynq:{<queue>}:*` に居り mkq (`bull:*`) からは見えないので、切り替え前に**旧ビルドで捌ききる**こと (新ビルドは起動を拒むので後から捌けない)。`MK_JOBQUEUEDRIVER`で上書き可。 |
| `publishTarballInsteadOfProvideRepositoryUrl` | bool | `false` | **Elythia では効かない** (upstream YAML 互換のために読むだけ)。upstream は `built/tarball` を `/tarball/` に静的配信するが Elythia にはそのルートが無く、`/api/meta` の `providesTarball` は常に `false` を返す。有効にすると起動時に warn が出る。**404 で気付ける類ではない** — SPA の catchall が拾うので `misskey-<version>.tar.gz` という名前の HTML が 200 で返る。ソースの案内は `meta.repositoryUrl` (管理画面の 全般 → 情報) で行うこと。新規インスタンスは Elythia のリポジトリが既定で入る (#2700) |
| `pluginSecretKey` | string | - | サーバープラグインの秘密の値 (API キーなど) を暗号化する鍵 (#3470)。32 バイトを base64 で書いたもの (`openssl rand -base64 32`)。標準 / URL 用の base64 のどちらでもよく、padding の有無も問わない。**長さが違う・base64 として読めない値は起動エラー** (黙って未設定に倒さない)。未設定なら秘密の値を保存できない (管理画面にそう出る)。ロールを分けたときは全プロセスに同じ値を渡す。入れ替えと紛失の手順は[プラグイン — 運営者向け](plugins/operating.md#秘密の値)。`elythia config-dump` では有無だけを出す。`MK_PLUGINSECRETKEY`で上書き可 |
| `effectivePolicyProviderCacheEntries` | int | `10000` | build-time pluginのeffective-policy providerごとに保持する成功結果LRUの最大件数。正の値だけを受理し、0以下は警告して既定へ戻す。TTLは無く、eviction時はresolverを再実行する。変更にはprocess再起動が必要。`MK_EFFECTIVEPOLICYPROVIDERCACHEENTRIES`で上書き可 |

### データベース (`db.*`)

| キー | 型 | デフォルト | 説明 |
|---|---|---|---|
| `db.host` | string | `"localhost"` | ホスト (`/`始まりならUNIXソケット) |
| `db.port` | int | `5432` | ポート |
| `db.db` | string | `"misskey"` | データベース名 |
| `db.user` | string | `"misskey"` | ユーザー名 |
| `db.pass` | string | - | パスワード |
| `db.disableCache` | bool | `false` | **no-op**。Misskey YAML 互換のために受け付けるだけで、どこからも読んでいない |
| `db.extra.ssl` | bool / map / `no-verify` | `false` | TLS接続。`true` は**サーバー証明書とホスト名を検証する** (`sslmode=verify-full`、システムの CA)。upstream (node-postgres) の形 `{ rejectUnauthorized: false }` と `'no-verify'` は検証しない TLS (`sslmode=require`)。詳細は下記 |
| `db.extra.sslmode` | string | - | **Elythia 独自**。libpq の `sslmode` を直接指定する (`disable` / `allow` / `prefer` / `require` / `verify-ca` / `verify-full`)。`db.extra.ssl` と同時には書けない |
| `db.extra.sslrootcert` | string | - | **Elythia 独自**。検証に使う CA 証明書 (PEM) の**ファイルパス**。自己署名 / 私設 CA の DB に使う |
| `db.extra.connectionTimeoutMillis` | int (ミリ秒) | `10000` | 1 回の接続の確立 (TCP / UNIX ソケットの接続、TLS、認証) を待つ上限。`0` は待ち続ける。負の値・数でない値・`2147483647` を超える値は起動エラー。詳細は下記 |
| `db.jit` | bool | `false` | **Elythia独自**。`false`(既定)では、Elythiaの接続でPostgreSQLのJITを切る(接続の開始時に`options=-c jit=off`を送る)。`true`にすると何も送らず、PostgreSQLの設定に任せる。詳細は下記 |

`dbReplications: true`とすると`dbSlaves`設定でリードレプリカを使用可能。レプリカは primary の `db.extra` の TLS 設定と接続の待ち時間 (`connectionTimeoutMillis`) を引き継ぐ (ホスト名の検証はレプリカ自身の `host` で行う)。次の値をプロセスの中のキャッシュに積むための読み込みは、複製の遅れで古い行を持ち続けないよう、レプリカではなくprimaryを読む: 利用者とプロフィール (1人ずつ引くとき)、アクセストークン、ロールとその割り当て、リモートの利用者の公開鍵、連合先のサーバー、有効なアンテナ、絵文字、サーバー設定、ミュート・ブロック・フォローの一覧、有効なWebhook。ストリーミングの接続が持つミュート・ブロック・フォローの一覧も、関係を変えたときにだけ読み直すので、primaryを読む (#4644)。ストリーミングの購読を受け付けるかの確認 (リスト・アンテナ・クリップ・チャットルーム) と、リストのメンバーごとの「返信を含める」もprimaryを読む。投稿の更新の購読は、レプリカで見つからないか見られないときだけprimaryで確かめ直す。購読した後に、フォロワー限定の投稿やチャットルームをまだ見られるかを見直すときも、primaryを読む (#4648)。リバーシの対局は、読んだ内容をもとに書き戻すので、一覧も含めてprimaryを読む (#4650)。広告など、ここに無い値のキャッシュはレプリカから読むことがあり、複製が遅れていると、キャッシュの期限まで古い値を使う。

#### PostgreSQLのJIT (`db.jit`)

Elythiaの接続は、既定でPostgreSQLのJITを切って動く(#4327)。

- **理由**: Elythiaの問い合わせの多くは`ORDER BY id DESC LIMIT`の形で、実際には数十行で止まる。それでも見積もりの費用は`jit_above_cost`(既定は10万)を超えやすく、そのたびにLLVMのコンパイルが乗る。試験データ(ノート60万件)では、`notes/search`の1回が737ms(うちJITが690ms)から6msに、リストのタイムラインのDBからの組み立てが62msから0.9msになった。JITの元が取れるほど長い分析の問い合わせは、Elythiaには無い
- **切り方**: 接続の開始時(startup)の`options`で`-c jit=off`を送る。Elythiaの接続にだけ効き、`postgresql.conf`も、同じDBを使うほかのアプリも変えない。本体・read replica(`dbSlaves`)・プラグイン・保守の処理(`elythia migrate`の前のCherryPickの確認など)の接続が対象。migrationそのものと、バックアップ(`pg_dump`・`pg_restore`ほか)は、別の形の接続文字列(URL)を使うので、送らない
- **環境変数`PGOPTIONS`**: 設定していれば、`-c jit=off`の後ろにつなげて送る(`PGOPTIONS`は消えない)。同じ設定は後ろが勝つので、`PGOPTIONS`で`jit`を明示すればそちらが効く
- **接続プーラー(PgBouncerなど)を挟んでいる構成**: PgBouncerは既定では、追跡していないstartupのパラメータを`unsupported startup parameter`で拒む。`options`の中の`jit`も拒まれ、Elythiaは起動できない(PgBouncerの文言で拒まれたときは、起動のエラーに対処を添える)。次のどちらかで対処する
  - プーラーに`jit`を受け付けさせる。PgBouncerなら`track_extra_parameters`に`jit`を足す。`track_extra_parameters`の無い古い版では、この方法は使えない
  - `db.jit: true`(または`MK_DB_JIT=true`)にして、`options`を送らないようにする。JITを切りたいなら、DB側で`ALTER ROLE <Elythiaのユーザー> SET jit = off;`とする
- PgBouncerの`ignore_startup_parameters`に`options`か`jit`を書いている構成では、Elythiaは起動するが、`-c jit=off`は黙って捨てられ、JITは切れない。切りたいなら、上と同じく役割の既定値で切る

#### DB への接続を待つ上限 (`db.extra.connectionTimeoutMillis`)

接続を受け付けたまま応答しない相手 (止まりかけの PostgreSQL、経路の途中で詰まったネットワーク) に繋ぐと、上限が無ければ起動も DB を使う処理も戻らない (#3632)。Elythia は既定で 10 秒で区切る。

- **キーと単位は upstream と同じだが、区切る範囲と既定が違う。** upstream は `db.extra` を node-postgres の pool へ素通しするので、`connectionTimeoutMillis` (pool の option、ミリ秒) を書いた設定はそのまま読める
  - **区切る範囲**: Elythia が区切るのは接続の確立だけ。upstream (pg-pool) は同じ値で、pool が満杯のときに空きを待つ時間も区切る (`timeout exceeded when trying to connect`)。Elythia (database/sql) は空き待ちを区切らない。また upstream は 1 回の接続全体をミリ秒で、Elythia はアドレスごとに秒で区切る (下記)
  - **既定**: upstream は TypeORM の `connectTimeoutMS` も指定しておらず、node-postgres の既定 `0` (待ち続ける) で動く。Elythia は 10 秒
- **秒へ切り上げる。** pgx と libpq の `connect_timeout` は秒単位なので、`1500` は 2 秒、`1` は 1 秒になる (切り捨てると 1〜999 が `0` = 待ち続けるになるため)。`pg_dump` / `pg_restore` (libpq) は、libpq 16 以前だけ 1 秒を 2 秒に切り上げる (17 以降は 1 秒のまま。同梱の image は `postgres:18-alpine` の `pg_dump` を使うので 1 秒のまま)
- **上限は接続先のアドレスごと。** `db.host` が複数のアドレスに解決される (`localhost` が `::1` と `127.0.0.1` になるなど) と、全体ではアドレスの数だけ長く待つことがある
- 接続の確立だけを区切る。繋がった後のクエリの時間は区切らない (upstream が既定で付ける `statement_timeout` に当たる `db.extra.statement_timeout` は Elythia では読まない)
- 本体・レプリカ (`dbSlaves`)・`elythia migrate`・バックアップ (`pg_dump` / `pg_restore` を含む)・プラグインの保存先など、`db:` から接続先を作る全ての接続に効く。UNIX ソケットでも効く
- 起動時の最初の接続が時間切れになると、`elythia serve` と `elythia migrate` は相手のアドレスと設定のキー名を添えたエラーで終了する。serve は `failed to connect to database (PostgreSQL at <host>:<port> did not answer within 10s; ... db.extra.connectionTimeoutMillis ...)` (UNIX ソケットでは `<host>:<port>` の代わりに `<db.host>/.s.PGSQL.<port>`)、migrate は `failed to create migrator` のログの `hint` に同じ文を出す (標準の構成では migrate が先に DB へ繋ぐ)
- 環境変数 `MK_DB_EXTRA_CONNECTIONTIMEOUTMILLIS` で、設定ファイルに書かなくても変えられる (`bindEnvKeys()` に登録してある)。libpq の `PGCONNECT_TIMEOUT` は読まない (接続文字列に常に書くため)

#### DB 接続の TLS (`db.extra`)

| 書き方 | 意味 | pgx の `sslmode` |
|---|---|---|
| 未設定 / `ssl: false` | 平文 | `disable` |
| `ssl: true` | TLS + 証明書とホスト名の検証 (システムの CA) | `verify-full` |
| `ssl: true` + `sslrootcert: /path/ca.pem` | TLS + 指定した CA で検証 | `verify-full` |
| `ssl: { rejectUnauthorized: false }` / `ssl: no-verify` | TLS だが**検証しない** (盗聴・なりすましに無防備) | `require` |
| `sslmode: <値>` (+ `sslrootcert`) | libpq の意味そのまま (`prefer` / `allow` と `sslrootcert` の併記は起動エラー) | 指定値 |

- **`ssl: true` の意味が変わった (破壊的変更)。** 以前の Elythia は `ssl: 'true'` (文字列) のときだけ `sslmode=require` = **証明書を検証しない TLS** で繋いでいた。しかも YAML の bool の `ssl: true` は設定の読み込みで `"1"` になって比較に外れ、**平文で繋いでいた**。upstream (node-postgres) の `ssl: true` は Node の既定 (`rejectUnauthorized: true`) で検証するので、それに揃えた。自己署名証明書の DB に `ssl: true` で繋いでいた構成は起動時に `certificate signed by unknown authority` 等で落ちる。その場合は (a) CA を `db.extra.sslrootcert` に指定する、または (b) 検証を明示的に無効にする (`ssl: { rejectUnauthorized: false }`) のどちらかを選ぶ。起動エラーにも同じ案内を出す。
- **upstream の object 形式で解釈するのは `rejectUnauthorized` だけ。** node-postgres の `ca` は PEM の中身を受けるが、pgx はファイルパスしか受けないので `ca` は起動エラーにする (CA をファイルに保存して `sslrootcert` へ)。`cert` / `key` / `servername` 等も黙って捨てずに起動エラーにする。`ssl` / `sslmode` / `sslrootcert` / `connectionTimeoutMillis` 以外の `extra` のキー (`statement_timeout` 等、upstream が pool へ渡すもの) は無視する。
- **`ssl: no-verify` は `{ rejectUnauthorized: false }` と同じ。** node-postgres (upstream が使う pg 8.23.0 の `lib/connection-parameters.js`) が同じ意味で受ける書き方なので、そのまま移せる。
- 矛盾する組み合わせ (`ssl` と `sslmode` の併記、TLS 無効なのに `sslrootcert`、`rejectUnauthorized: false` / `no-verify` と `sslrootcert` の併記、`sslmode: prefer` / `allow` と `sslrootcert` の併記) は起動エラーにする。最後のものは、pgx が `prefer` / `allow` では CA を渡しても**証明書を検証せず**、TLS を断られると**平文へ落ちる**ため (CA を書いた運営者の意図と逆になる)。検証したいなら `verify-full` (または `verify-ca`) にする。
- 証明書の検証に失敗したときの起動エラーには、書いた設定に合わせた対処を添える (`ssl: true` なら「以前は検証していなかった」旨と `sslrootcert` / `rejectUnauthorized: false`、`sslmode` を明示していれば `sslrootcert` / `sslmode: require`、`sslrootcert` を指定していればその CA ファイルと `db.host` の確認)。
- **環境変数で渡すなら設定ファイルにキーを書いておく。** `db.extra.*` は (`connectionTimeoutMillis` を除き) `bindEnvKeys()` に登録していないので、`MK_DB_EXTRA_SSL` / `MK_DB_EXTRA_SSLMODE` / `MK_DB_EXTRA_SSLROOTCERT` は**設定ファイルに同じキー (`extra:` の下の `ssl:` 等) があるときだけ**効く (下の「環境変数オーバーライド」を参照)。ファイルに無いまま export しても黙って平文で繋ぐ。
- **UNIX ソケット (`host` が `/` 始まり) では TLS を張らない** (`sslmode=disable` 固定)。
- `elythia migrate` / `elythia doctor` / `elythia backfill` などのサブコマンドも本体と同じ接続設定 (TLS・パスワードのエスケープ) を使う。

### Redis (`redis.*`)

基本のRedis設定。全フィールドは各用途別Redis設定にも適用可能。

| キー | 型 | デフォルト | 説明 |
|---|---|---|---|
| `redis.host` | string | `"localhost"` | ホスト |
| `redis.port` | int | `6379` | ポート |
| `redis.pass` | string | - | パスワード |
| `redis.db` | int | `0` | データベース番号 |
| `redis.username` | string | - | ユーザー名 (Redis 6+ ACL) |
| `redis.prefix` | string | - | キープレフィックス |

### 用途別Redis

設定しない場合は`redis`にフォールバック。

| キー | 用途 |
|---|---|
| `redisForPubsub.*` | PubSub (イベント配信) |
| `redisForJobQueue.*` | ジョブキュー (mkq が使う) |
| `redisForTimelines.*` | タイムラインキャッシュ |
| `redisForReactions.*` | リアクションバッファ (`enableReactionsBuffering`)。#4578 より前の版は、書いても読まず `redis` を使っていた。`redis` と違う接続先が起動時に応答しなければ、`redisForReactions does not answer` を Error で出す (起動は止めない。バッファが有効な間、リアクションのたびに接続を待ってから DB へ直接書く。#4621)。**`prefix`は効かない**(バッファのキーは`reaction-buffer:<ノートのID>`のまま)。複数のサーバーで同じRedisを共有するときは、`db`を分ける |

**`redisForPubsub` のユーザーに Redis の ACL を設定するときは、チャネルを接頭辞の単位で許す (`&stream:*` と `&internal:*`、または `allchannels`)。** Elythia は購読者のいるチャネルだけを、チャネルごとに `SUBSCRIBE` する (#3991)。チャネルの一部だけを許す設定では、拒まれたチャネルを送り直し続け、拒まれるチャネルが多いと受信全体が遅れる。拒まれるチャネルを抱えたまま Redis への接続が切れると、繋ぎ直しで許されたチャネルまで張られなくなる。#3991 より前の形 (`PSUBSCRIBE stream:*`) は、チャネルの一部だけを許す設定ではそもそも購読できなかった。

### ジョブキュー制御

| キー | 型 | デフォルト | 説明 |
|---|---|---|---|
| `deliverJobConcurrency` | int | `16` | AP配信worker数。deliver queue 専用の worker 数 |
| `inboxJobConcurrency` | int | `16` | Inbox処理 worker 数 (#534 で非同期化済)。inbox queue 専用 worker (未指定時の default は 16) |
| `frontendContentSecurityPolicy` | string | `off` | SPA shell (frontend HTML) と `/embed/` に付ける CSP。`off` / `report-only` / `enforce` (#2425)。**upstream Misskey には無い Elythia 独自の hardening** なので opt-in。`report-only` は何もブロックせず違反を報告するだけだが、違反があると全利用者のブラウザ console に出る。`off` 以外にすると `POST /csp-report` が生え、ブラウザからの違反報告を INFO ログに落とす。**公開インスタンスで有効にする場合は、前段の nginx / CDN で `/csp-report` にレート制限を掛けること** (認証不要の POST なので、無いとログ増幅に使える。Elythia 側は body 64KiB 上限のみ)。`useObjectStorage` が有効ならファイルの配信元の origin (`objectStorageBaseUrl`。空なら `objectStorageEndpoint` と `objectStoragePort` から組んだもの、#4581) を、外部 `mediaProxy` 構成ならその origin を `img-src` / `media-src` / `connect-src` に自動で加える (drive のファイル配信と通知音の fetch が別オリジンになるため、#2501)。有効な captcha 業者 (hCaptcha / reCAPTCHA / Turnstile) の origin も `script-src` (hCaptcha は公式要求に従い `connect-src` / `style-src` も) に自動で加える (#2502。mcaptcha は iframe + バンドル済み glue のため不要)。**captcha の origin は SPA shell だけ** — `/embed/` はサインアップ経路を持たないので足さない (#2789)。あわせて **`img-src` には固定で 2 つの host が入る** (`avatars.githubusercontent.com` / `assets.misskey-hub.net`)。upstream の `/about-misskey` が謝辞のアイコン 62 枚をそこから直接読むためで、許さないとそのページに壊れた画像が並ぶ (#2892)。設定では消せない。captcha と同じ理由で `/embed/` には足さない |
| `queueIdlePollSeconds` | int | 120 | ジョブが無いとき worker が marker key を待つ秒数。30 秒以上なら毎回この秒数を待つ。30 秒未満なら初回の待ちで、mkq v1.0.4 以降は空振りのたびに待ちが倍になり 30 秒で頭打ちになる (ジョブを処理すると戻る)。1 を指定すると、待機中の空振りの間隔は mkq の既定に近くなる (Redis が戻ってから再開するまでの時間は 120 と変わらない)。既定の 120 秒は、待機中の worker の BZPOPMIN を mkq の既定 (30 秒で頭打ち) の約 3 分の 1 に減らす (Queue ベンチのスタックで待機中の 5 分を INFO commandstats で数えて、BZPOPMIN 106.6 → 36.8 回/分、Redis のコマンド全体 1370.8 → 823.2 回/分、#4215)。**延びるのは次の 2 つ**。(1) marker を取り逃したとき (Redis のフェイルオーバーなど) に気付くまで。(2) Redis が戻ってから取得を再開するまで。mkq v1.5.2 から、取り出しが失敗した後の眠りはこの値に従わず 1 秒から倍にして 5 秒で頭打ちになる (mkq#154) ので、最大約 5 秒 (Redis を 5 秒止めて戻した実測で、mkq の既定 0.1 秒 → 3.28 秒。mkq v1.5.2 より前で 120 秒にすると 115 秒止まった)。**ジョブ取得は遅くならない** — Lua が marker を push するので worker はミリ秒で起きる (interval 30 秒でも取得 18.9ms を実測)。**停止も遅くならない** — 待機中の worker は Stop ですぐ抜け、同じ queue の worker で共有している BZPOPMIN は最後の worker の Stop が専用の wake key を突いて起こすので、interval に関わらずミリ秒台 (#4392) (mkq v1.0.4 以前は発行済みの BZPOPMIN を中断できず、停止に最大 interval かかっていた) |
| `queueStuckWorkerSeconds` | int | キューごと | 1 件の job の handler が何秒戻ってこなければ、その worker を**キューの worker 数に数えない**扱いにするか。worker は 1 本が 1 dispatcher goroutine なので、handler から戻らなくなるとその分だけキューの処理能力が黙って減る (#2657 の本番障害では inbox の 4 本すべてが AP handler の中で 1 日以上戻らなかった)。該当 worker は**停止せず**脇に退ける + 代わりを立てるので、単に遅かっただけの job はそのまま完走し、完走後に pool へ戻る。**退けている間は実効の並列度が上がる** (上限は「到達した最大 worker 数 + max(設定値, 4)」。この枠は `queueHandlerDeadlineSeconds` で放棄した handler と共用で、達するとそのキューの worker を 0 まで縮めて止める。autoscale 無効なら設定値 + max(設定値, 4)、有効なら max(設定値, `maxWorkers`) + max(設定値, 4))。未設定はキューごとの既定 = deliver / inbox / relationship / push / webhook は 30 分、export / objectStorage / maintenance は**追跡しない** (分単位のページング処理が正常なため)。**既定が長いのは意図的**で、狙いは「恒久的に戻ってこない worker の回収」(#2657 は 1 日以上戻らなかった) であって遅い job の検出ではない。短くすると、正当に遅い job のたびに worker を差し替えて実効の並列度が設定値を超えた状態が定常化する。正値は全キューに適用、負値で機能ごと無効 |
| `queueHandlerDeadlineSeconds` | int | `3600` | 1 件の job の handler を何秒待ってから諦めて worker を返すか。**超過しても handler は止まらない** — Go では goroutine を殺せないので、止まるのは待つ側だけ。放棄した handler は DB 接続などを掴んだまま走り続け、job は失敗して retry に回るので、放棄した実行と retry が重なりうる。それでも 1 回の詰まりで dispatcher を永久に失う (#2657 は inbox の 4 本すべてを失った) よりは軽い。**放棄した handler は `queueStuckWorkerSeconds` の隔離と同じ枠を食い**、枠に達するとそのキューの worker を 0 まで縮めて止める (goroutine と DB 接続を食い潰してプロセス全体を巻き込むより、キュー 1 本を止めるほうがましという判断)。この枠は隔離の有無に関わらず効くので、隔離対象外の maintenance / export / objectStorage でも同じ。`queueStuckWorkerSeconds` より後に発火するのは意図的で、あちらが先に capacity を戻し、こちらが後から worker 本体を回収する。1 job が分単位でページングするのが正常な task type (export / import / objectStorage:cleanRemoteFiles / maintenance:deleteAccount / maintenance:cleanRemoteNotes 等) は**対象外**でこの値を無視する (期限を切ると job が失敗して retry に回り永久に完了しない)。負値で機能ごと無効 |
| `relationshipJobConcurrency` | int | `4` | follow / unfollow / block / unblock の worker 数。relationship queue 専用 worker (#2403)。既定を upstream の 16 でなく 4 にしているのは、relationship job が DB bound で `db.maxOpenConns` (既定 25) を HTTP 経路と共有するため |
| `deliverJobPerSec` | int | - | AP配信レート上限 (tasks/sec)。**未設定なら上限なし** (本家は未設定でも 128。[本家との違い](divergence/config.md#4-3-job-queue-の構成差分))。設定すると `mkq.WithRateLimit` で worker dispatch が back-pressure される |
| `inboxJobPerSec` | int | - | Inbox処理レート上限 (tasks/sec) (#534)。**未設定なら上限なし** (本家は未設定でも 32。[本家との違い](divergence/config.md#4-3-job-queue-の構成差分))。設定すると `mkq.WithRateLimit` で worker dispatch が back-pressure される |
| `relationshipJobPerSec` | int | - | relationship 処理のレート上限 (tasks/sec)。**未設定なら上限なし** (本家は未設定でも 64。[本家との違い](divergence/config.md#4-3-job-queue-の構成差分))。設定すると `mkq.WithRateLimit` で worker dispatch が back-pressure される (#2403) |
| `deliverJobMaxAttempts` | int | driver 既定 | AP配信の**総試行回数** (初回 + retry) のdefault。BullMQ `attempts` と同じ意味で、TS Misskey YAML 互換。EnqueueDeliver で `WithMaxRetry` 未指定時にだけ適用される (#495)。例: `deliverJobMaxAttempts: 8` で 1 回失敗するごとに retry されて最大 8 回試行 |
| `inboxJobMaxAttempts` | int | driver 既定 | Inbox処理の**総試行回数** (#534)。BullMQ `attempts` と同じ意味で、TS Misskey YAML 互換。EnqueueInbox で `WithMaxRetry` 未指定時にだけ適用される。受信の再投函の記録の期限もこの値から決める (再試行の 1 回の待ちの最大が延びる分だけ長くなり、10 時間 51 分で止まる)。**受付と worker を別のノードで動かすときは、両方で同じ値にする。** 値を下げるときは、変える前に積んだ受信のジョブがなくなってから下げる |
| `jobQueueAutoScale` | bool | `false` | AIMD auto-scale controller (#1120) を opt-in 有効化。`true` で個別 `<queue>JobConcurrency` 未設定の queue が `[minWorkers, maxWorkers]` 範囲で動的に伸縮する。詳細は `docs/design/auto-scale-job-workers.md`。 |
| `maxWorkers` | int | `runtime.NumCPU() × 16` | auto-scale の **per-queue 上限**。`jobQueueAutoScale: true` のときだけ意味を持つ。例: 8-core で default 128 per queue。 |
| `minWorkers` | int | `4` | auto-scale の **per-queue 下限**。idle 状態でも各 queue で常時起動する worker 数。 |
| `maxWorkersGlobal` | int | (unset) | 全 auto-scale 対象 queue 合計の worker 数 hard cap。**未設定は無制限** (= 各 queue が独立に maxWorkers まで膨張)。multi-pod 運用で DB pool / Redis pool を共有する場合のみ明示設定 (例: 3 pod、DB pool=240 → per-pod `maxWorkersGlobal: 64`)。 |
| `autoScaleCooldownSeconds` | int | `1` | scale event 発火後の連続発火抑止間隔。通常は default 1 秒で OK。 |

> **worker 数の扱い**:
> - `mkq` driver は queue ごとに worker を分けているので `deliverJobConcurrency` / `inboxJobConcurrency` / `relationshipJobConcurrency` はそれぞれの queue 専用 worker 数として扱われる。明示指定の無い queue は hot queue 優先の per-queue 既定値 (inbox=16 / deliver=16 / relationship=4 / objectStorage=4 / webhook=4 / push=4 / export=2 / maintenance=2) を使う。旧来の `総budget / len(queues)` 均等割りだと inbox が starve していた (#1374) ため hot-tuned default に変更。全 worker が忙しいときの Redis 接続数は worker 数に比例する (アイドルの間は、同じ queue の worker が待ち受けの接続を 1 本に共有する。#4392) ので、`redisForJobQueue.poolSize` 未設定時は mkq driver が worker 総数 + 隔離許容ぶん (`queueStuckWorkerSeconds` 参照) + 余裕に自動サイジングする (`<queue>JobConcurrency` を上げると pool も追従)。明示設定した場合はその値が尊重される。**自動サイジングが効くのは `poolSize` 未指定のときだけで、`jobQueueAutoScale` による増加は見込んでいない。** autoscale を有効にするなら、追跡対象キューでは worker が最大 `max(<queue>JobConcurrency, maxWorkers) + max(<queue>JobConcurrency, 4)` 本走りうる (`queueStuckWorkerSeconds` 参照) ので、おおむね `maxWorkers` の 2 倍を賄える値を明示すること (隔離の許容幅は autoscale ではなく**設定値**に紐づくので、`maxWorkers + max(<queue>JobConcurrency, 4)` が正確な上限)。**`poolSize` は接続数の上限ではない。** go-redis v9.23 から、pipeline は別の接続のプール (クライアントごとに最大 10 本、設定では変えられない) を使う。`serve` は Redis のクライアントを 7 つ (用途ごとの `default` / `pubsub` / `jobQueue` / `timelines` / `reactions` と、mkq driver が作る 2 つ) 作るので、pipeline が同時に走ると、最大で約 70 本の接続が増えうる (接続は要るときに張る)。接続数の上限の低いマネージドの Redis では、その分を見込む (#4215)。
> - 落ちた worker が残した job を戻す走査 (stalled-check) は、queue ごとに 1 つの worker だけが回す (#3592)。縮小ではその worker を、queue の worker を全部止めるとき以外は止めない。そのため、縮小のときに idle な worker がその 1 つしか無いと、代わりに処理中の worker を 1 つ止める (縮小 1 回で最大 1 件。止めた job は retry に回り、試行を 1 回消費する)。縮小が起きるのは主に `jobQueueAutoScale` を有効にしたとき
>
> **rate limit (`*JobPerSec`) の挙動**:
> - `mkq.WithRateLimit` で **worker pull レイヤ** に制御が入るため、レート制限が他 queue の処理を阻害しない。
> - リミッタの実体は Redis キーなので**プロセスを跨いで効く**。queue プロセスを複数立てても合計は設定値のまま。
>
> **`mkq` driver の rate limit は per-queue**:
> - Elythia の `mkq` driver は queue ごとに **N 個の `mkq.Worker`** を起動する pool-of-Workers 構造で運用される (auto-scale (#1120) と queue 単位 dynamic Resize を実現するため)。
> - それでも **`mkq.WithRateLimit` は queue 単位で効く**。リミッタの実体は BullMQ 互換の
>   `bull:<queue>:limiter` という **queue ごとに 1 本の Redis キー**で、pool 内の全 Worker が
>   同じキーを INCR する。Worker ごとの独立したバケットではない。
> - したがって `deliverJobPerSec: 128` は **worker 数によらず約 128 jobs/sec**。
>   `deliverJobConcurrency` で割る必要は無い。
> - **以前ここには「per-Worker なので合計は N × rl。目標値を worker 数で割って設定せよ」と
>   書いてあったが誤り** (#2640)。そのとおりにすると狙った値の 1/N しか出ない。
>   `TestServer_RateLimit_IsPerQueueNotPerWorker` が worker 1 と 16 で実効レートが
>   変わらないことを固定している (実測 2.02s / 2.01s)。

### メディア

ローカルストレージ (S3未設定時) のファイル保存先は`./drive-files`固定。Docker環境ではコンテナ内の`/app/drive-files`にボリュームマウントが必要。

| キー | 型 | デフォルト | 説明 |
|---|---|---|---|
| `maxFileSize` | int | `262144000` (250MB) | アップロードファイルの最大サイズ (バイト)。上げるときは、手前のnginxの`/api/drive/files/create`の`client_max_body_size`も、それより大きくする (同梱の設定と例は512MB。[deployment.md](deployment.md#tcp構成)) |
| `mediaProxy` | string | - | メディアプロキシURL |
| `mediaProxySecret` | string | - | メディアプロキシの署名シークレット |
| `videoThumbnailGenerator` | string | - | 動画サムネイル生成サービスURL |
| `videoThumbnailGeneratorMode` | string | `post` | 生成サービスの呼び出し方式。`post` (multipart POST、SSRF surface を generator に持ち込まない) / `get` (Misskey TS の GET `?url=` 仕様互換) |
| `nsfwDetectorUrl` | string | - | Elythia 独自の汎用 NSFW 判定 service endpoint。`POST` に画像/動画 bytes、応答は `{"score": float64}`。**upstream 2026.7.0 の公式 sensitive-detector (meta の `sensitiveMediaDetectionApiUrl`) が未設定のときの fallback** として動く。空なら手動 isSensitive フラグのみ |
| `nsfwDetectorAuthHeader` | string | - | 上記 detector へ付与する 1 行 HTTP header (例 `Authorization: Bearer xxx`)。SaaS detector を thin proxy 無しで直接呼ぶ用 |
| `nsfwDetectorTimeout` | duration | `30s` | 上記 detector 1 リクエストあたりの timeout |

### ネットワーク

| キー | 型 | デフォルト | 説明 |
|---|---|---|---|
| `proxy` | string | - | 外向き HTTP のプロキシ URL (PR #485)。`proxyBypassHosts` 以外の宛先は proxy に渡す前に Elythia 側で検査する (リテラル IP はそのまま、ホスト名は手元で解決した全アドレス。1 つでも private / 予約済みなら拒否し、手元で解決できない宛先も渡さない。Unicode の IDN は接続時と同じ punycode の名前で解決する。`0x7f.1` / `2130706433` / `127.1` のような厳密な dotted-quad でない数値表記は渡さない)。通過した宛先は 30 秒間覚えて、その間はリクエストごとの名前解決を省く (拒否した宛先は覚えない)。`http` / `https` の proxy では、**https の宛先へは、ホスト名ではなく、Elythia が解決して検査した IP へ CONNECT する** (#4509)。`outgoingAddressFamily` で絞った後の IP を名前の解決の順 (Go の resolver が並べた順) に試し、proxy がその IP へつなげなかった (500 / 502 / 503 / 504) か、次の IP が残っているのに答えが 10 秒来なかったときは、proxy へつなぎ直して次の IP を試す (ただし net/http が CONNECT 全体を待つのは、proxy へつないでから 1 分で、名前の解決やつなぎ直しの時間もこれに入る。答えない IP が 5 つほど続くと、その先の IP は試されないことがある)。**proxy の Happy Eyeballs (IPv4 と IPv6 の選び直し) は使われない** — 選び直すのは Elythia で、1 つの IP の待ちは直接つなぐときと同じ 10 秒。proxy は名前を引かないので、検査の後に DNS の応答を内部の IP へ切り替える DNS rebinding も届かない。**proxy から見た宛先はホスト名ではなく IP になる** — proxy で宛先のホスト名による制限 (許可・拒否の一覧) をかけているなら、IP で書き直すこと。**http:// の宛先 (proxy へ URL をそのまま渡す形) と `socks5` / `socks5h` の proxy では、proxy が宛先を自分で解決する**ので、`outgoingAddressFamily` は効かず、DNS rebinding の窓も残る。proxy 側でも private / loopback / link-local (`169.254.169.254` など) 宛てを拒否する設定にすること |
| `proxies` | []string | - | **Elythia独自**(#4291)。外向きHTTPのプロキシを複数書く。書いたら`proxy`の代わりにこちらを使う(両方あれば起動時に`both proxies and proxy are set`をWarnで出し、`proxy`は外向きのHTTPには使わない。`proxySmtp`には関係しない)。**ふだんは先頭を使い、プロキシへの接続に失敗したら、そのプロキシを30秒間止まったとみなして次を使う**。止まったかの判断は、プロキシへのTCPの接続の成否だけで行う。**`https://`のプロキシとのTLSの握手が失敗し続けても、止まったとはみなさない**(制限)。要求は毎回その握手の失敗を待ってから次のプロキシへ送り直し、WarnもInfoも出ない。30秒たったら1本の要求で試し直し、つながればまた一覧の順で使う。止まったとみなした後に始めた接続が通ったときだけ戻す。止まったとみなしたときにWarn(`forward proxy is unreachable`)、戻ったときにInfo(`forward proxy is reachable again`)を1行ずつ出す(プロキシは`host:port`で出し、認証情報は出さない)。**`proxy`だけの設定(プロキシが1つ)でも、このWarnとInfoを出す**(Warnの文面は、ほかのプロキシを使うのではなく、外向きの要求が失敗することを伝える)。30秒は固定で、設定のキーは無い。**プロキシへの接続の段階で失敗した要求(TCPの接続か、`https://`のプロキシとのTLSの握手の失敗)は、次のプロキシで送り直す**。プロキシへつながった後の失敗(CONNECTを断られた、エラーの応答、応答の途中で切れた)は、宛先へ届いたかもしれないので送り直さない。bodyを巻き戻せない要求も送り直さない。**全部のプロキシが止まっていても、直接はつながない**(送信元のIPが宛先に見えるため)。そのときは、期限前なら一番早く試し直す予定のプロキシへ1回だけつなぎに行き(期限前のほかのプロキシへは送り直さない)、要求は`proxy`が1つのときと同じく失敗する。試し直しの期限が来たものは、一覧の順に試す。宛先の検査(`proxy`の行)は、どのプロキシを選んでも同じく通す。`proxyBypassHosts`は全部のプロキシに共通。各要素に`proxy`と同じ検証をかけ、空の要素も起動を止める。`MK_PROXIES`は、設定ファイルに`proxies`があるときだけカンマ区切りで上書きできる(`proxyBypassHosts`と同じ。`bindEnvKeys()`には無い)。止まったとみなす状態は外向きのTransportごとに持ち(配送などの主な経路は1つを共有している。プラグイン、疎通の診断、OAuthのclientの取得、リモートの絵文字の情報、リモートの統計、バックアップのデーモンの通知は、それぞれ別に持つ)、ほかのプロセスとは共有しない。送り直しの仕組みは、外向きの共有のclient(配送、APの取得、WebFinger、メディアプロキシ、URLのプレビュー、webhookなど)、プラグインの`ctx.HTTP()`、疎通の診断、OAuthのclientの取得、リモートの絵文字の情報とリモートの統計の取得、バックアップの通知に重ねている(実際に要求の中で送り直せるかは、下のとおり要求の期限による)。**要求の期限がプロキシへの接続の待ち(10秒)以下の経路では、プロキシが接続を黙って捨てる(`i/o timeout`になる)型の停止のとき、要求の中では送り直されない**。止まったプロキシへの接続が期限内に失敗しないので、止まったと記録されるまでの要求は期限切れで失敗し、記録された後の要求からそのプロキシを避ける。同じ理由で、試し直しの期限が来るたびに、試し直しに当たった1本の要求が送り直されずに期限切れで失敗しうる。接続をすぐに断られる(`connection refused`)型の停止なら、どの経路でも要求の中で送り直す。期限が10秒以下の主な経路は、webhook(5秒、`DefaultWebhookTimeout`)、リモートの統計(5秒、`remoteStatsTimeout`)、添付の確認(3秒、`attachmentFetchTimeout`)、配送(10秒、`apDeliverTimeout`)、WebFinger(10秒)、OAuthのclientの取得(10秒)、リモートの絵文字の情報(10秒、`emojimeta`の`fetchTimeout`)、疎通の診断(10秒、`remoteCheckHTTPTimeout`)、URLのプレビュー(管理画面の設定で、既定は10秒)、captchaの検証(10秒)。期限が10秒より長く、要求の中で送り直せる主な経路は、APの取得(30秒、`apHTTPTimeout`)、メディアプロキシ(30秒)、Web Push(30秒)、プラグインの`ctx.HTTP()`(30秒)、バックアップの通知(15秒)。**ホストとportが同じプロキシは、最初の1つだけを使う**(#4509。1つのportでhttpとsocks5を話すプロキシを両方書いた場合など)。残りは起動時に`proxy with the same address as an earlier one is ignored`をWarnで出して捨て、`workers`の位置は捨てた後の並びで数える |
| `workersRelay` | object | - | **Elythia独自**(#4304)。中継Worker(Cloudflare Workersで動かす中継。置き方は`tools/workers-relay/README.md`)を外向きの経路の1つにする。`proxies`の要素に`workers`と書いた位置に入り、その順で試す(`preferFor`に挙げた用途を除く)。**`proxies`に`workers`が無ければ使わない**(起動時に`the relay worker is not used`をWarnで出し、`workersRelay`の中身は検査しない)。`workers`は1つまでで、プロキシのURLも1つ以上書く(中継を使えない要求の行き先が無くなり、直接つないでしまうため。書かないと起動を止める)。キーは`endpoint`(中継WorkerのURL。httpsで、認証情報・パス・クエリ・フラグメントを含まないもの。Workerは`/relay`と`/health`だけに答えるので、パスを付けると起動を止める)、`secrets`(共有シークレット。1つか2つ。2つ書くと、Workerに断られたときにもう1つで送り直し、以後はそちらを使う。入れ替えの途中で止めないため)、`purposes`(中継を使う用途。`deliver`と`fetch`から選ぶ。既定は`deliver`だけ。`media`と`other`は起動を止める。中継Workerは宛先へ送るヘッダーを絞り(`Authorization`などを落とす)、宛先を待つ時間(既定15秒)でbodyの読み出しも打ち切るので、webhookやWeb Push、大きなメディアは黙って壊れるため)、`preferFor`(#4413。中継を先に使う用途。`purposes`に挙げた用途から選ぶ。既定は空。挙げた用途の要求は、`proxies`の中継の位置にかかわらず中継を先に試し、中継が使えなければ`proxies`の並びのとおりにプロキシを試す。挙げていない用途は`proxies`の並びのとおり。たとえば`proxies`が`[プロキシ, workers]`で`purposes: [deliver, fetch]`、`preferFor: [deliver]`なら、配送は中継が先、取得はプロキシが先で中継が予備になる。`purposes`に無い用途を書くと起動を止める)、`dailyLimit`(1日の件数のしきい値。既定は90,000で、0以下は起動を止める)、`viaProxy`(Workerへの接続にプロキシを通すか。既定はfalse。trueにすると、プロキシが止まったときに中継も一緒に使えなくなる)。**中継を使うのは、用途が`purposes`にあり、宛先がhttpsの名前(IPアドレスと`localhost`を除く。URLに認証情報を含まない)で、GETか長さの分かるPOSTで、`proxyBypassHosts`に無く、署名した要求ならWorkerがURLを書き換えない(大文字のホスト、`:443`、`/../`などを含まない)要求だけ**。それ以外は中継を飛ばして次の経路へ回す。宛先はプロキシと同じく、送る前に名前解決して検査する(`proxy`の行)。`allowedPrivateNetworks`で許した内部の宛先は中継へ出さず、次の経路へ回す(内部の名前と要求の中身がCloudflareへ出るため)。**送り直すのは、宛先へ届いていないと分かる失敗だけ**: Workerへつながらなかった(要求を書く前の失敗)、Workerがシークレットを断った、Workerが取り決めに合わないと返した(パスかメソッドの不一致。endpointかWorkerの版の誤り)、Workerがその要求を断った(宛先の形、bodyの大きさ。Worker側の上限は既定4 MiB)、Cloudflareの1日の上限(Error 1027)、Workerが宛先へつながらなかったと返した(Cloudflareが`cf-error-type`を付けて返す521・522・523・525・526・530)。前の3つ(と、下のWorkerが返したと分からない応答)では中継を30秒止まったとみなし(Warn`relay worker is unavailable`、戻ったらInfo`relay worker is available again`)、1027ではUTCの0時まで使わない。Workerの例外(接続が切れた、時間切れ)と、目印の無い応答(1027以外)は、届いたか分からないので送り直さず、要求は失敗する(配送なら再試行に回る)。**当日の件数はRedisで数え**(キーは`workersRelay:count:<UTCの日付>`に`redis.prefix`と`:`を前に付けたもの。`redis.prefix`が空なら付けない。期限は3日)、`dailyLimit`を超えたらUTCの0時まで使わない(Warn`reached the daily limit`)。Redisで数えられないときは中継を使い続け、1分に1行Warnを出す。リダイレクトはWorkerが追わず、3xxをそのまま返す(行き先はElythiaがいつもどおり検査して追う)。応答の大きさとタイムアウトは、ほかの経路と同じくElythia側の上限も効く(Worker側でも、宛先を待つのは既定15秒まで)。宛先の検査は、経路を選ぶ前にも行う(どの経路でも断る宛先に、止まった経路の試し直しの番を使わせないため)。`endpoint`・`dailyLimit`・`viaProxy`は`MK_WORKERSRELAY_ENDPOINT`などで上書きできる。`secrets`・`purposes`・`preferFor`は、設定ファイルにキーがあるときだけ`MK_`で上書きできる(`proxies`と同じ)。設定の一覧の出力では、シークレットは伏せる |
| `proxySmtp` | string | - | SMTP 配送のプロキシ URL。`http://host:port` (HTTP CONNECT)、`https://host:port`、`socks5://[user:pass@]host:port` (#496)。**`proxy` と `proxySmtp` (と`proxies`の各要素) は、URL として読めない値や対応していない scheme (`socks4://` など) なら起動しない** (以前は proxy を使わない直結に黙って倒れ、送信元の IP が出ていた)。対応する scheme は `http` / `https` / `socks5` / `socks5h` |
| `proxyBypassHosts` | []string | - | プロキシを迂回するホスト (HTTP のみ。`proxies`を書いたときは全部のプロキシに共通)。リクエストの host を小文字化 + punycode にした形との完全一致で照合する (一覧側も同じ形に揃えるので、Unicode や大文字で書いてもよい) |
| `allowedPrivateNetworks` | []string | - | プライベート IP / loopback / metadata service へのアウトバウンド接続を許可する CIDR allowlist。AP fetch / URL preview / mediaproxy / `RemoteStatsFetcher` (#943) で共通に効く。`proxy` (`proxies`) 設定時も同じ判定を proxy へ渡す前の宛先検査に使うので、ここに入れた範囲は proxy 経由でも許可される (proxy 自体への接続はこの設定と無関係に常に許可)。開発時の self-loop 用途 (`127.0.0.0/8` 等)、本番では空のまま運用する |
| `libreTranslate.allowedPrivateNetworks` | []string | - | **Elythia独自**(#4505)。翻訳のエンジンにLibreTranslateを選んだとき(管理画面の外部サービス)、**翻訳の要求だけ**が直接つないでよい内部のネットワーク(CIDR)。自分で立てたLibreTranslateを`localhost`や内部のアドレスで使うときに書く(例: `127.0.0.1/32`、`10.0.0.5/32`)。**範囲は、LibreTranslateを置いたホストだけに狭く書く。** 接続先(`libreTranslateEndPoint`)は管理画面で管理者が決めるので、範囲の中なら、どのホストのどのportへもAPIキー入りの翻訳の要求が届く(同じホストで動く別のサービスを含む)。範囲を書くことは、そこへ届くことを許すことになる。接続先の名前が、解決したアドレスの全部がこの範囲に入るときだけ、`proxy`(`proxies`)を通さず、SSRFの検査もせずに直接つなぐ。つなぐ直前にも名前を解決し直し、範囲の外へ向いていればつながない(名前の差し替えで、ほかの内部の宛先や、プロキシを通さない公開の宛先へ出ないため)。範囲の外の接続先は、ほかの外向きの要求と同じ経路(SSRFの検査とプロキシ)を通るので、内部の宛先は断られる。`allowedPrivateNetworks`(外向きの全部に効く)は広げない。CIDRとして読めない値は起動を止める。`MK_`では作れない(設定ファイルに書く) |
| `outgoingAddress` | string | - | 外向き HTTP の送信元 IP として bind するアドレス。複数 NIC 環境で federation 配信の source IP を固定する用途 (#496)。不正値は警告のみで kernel auto-pick に fallback |
| `trustProxy` | []string / string / `false` | private + loopback (下記) | `X-Forwarded-For` を信頼する前段 proxy。詳細は下記 |
| `outgoingAddressFamily` | string | `dual` | DNS 解決後の IP family 制限。`"ipv4"` / `"ipv6"` 指定で該当 family のみで dial、`"dual"` または空で両方 (#496)。`http` / `https` の proxy を通す https の宛先にも効く (CONNECT の宛先を絞った後の IP にする、#4509)。http:// の宛先と `socks5` の proxy では、proxy が family を決めるので効かない。連合先のサーバーごとの設定 (下記) があれば、そちらが優先する |

#### 連合先のサーバーごとの経路とIPv4/IPv6 (#4510)

**Elythia独自。** 連合先のサーバー(`instance`の行)ごとに、外向きの接続の経路とaddress familyを持てる。設定はDBの`instance."outboundRoute"`と`instance."outboundAddressFamily"`にある。管理者は、サーバーの情報のページ(`/instance-info/<host>`)の「このサーバーへの接続」か、`admin/federation/update-instance`の`outboundRoute` / `outboundAddressFamily`で変えられる(#4511。モデレーターはAPIで値を見られるが、変えられない。画面の節は管理者にだけ出る)。DBの列を直接書き換えたときは、前の読み込みから1分を過ぎた後の最初の接続で、裏で読み直す。既定はどちらも`default`で、上の表の設定どおりに動く。

| 列 | 値 | 意味 |
|---|---|---|
| `outboundRoute` | `default` | サーバー全体の設定(`proxy` / `proxies` / `workersRelay` / `proxyBypassHosts`)どおり |
| | `direct` | プロキシも中継Workerも使わず、直接つなぐ(`proxyBypassHosts`に書いたのと同じ)。宛先の検査(`allowedPrivateNetworks`を含む)は直接の接続と同じく行う |
| | `proxy` | 中継Workerを使わず、プロキシだけを使う(プロキシが止まっていても中継へ回さない) |
| | `relay` | 中継Workerを、用途を問わず(`preferFor`に無い用途でも)プロキシより先に使う。中継が受け付けない要求(`purposes`に無い用途、http、GETとPOST以外、Workerが書き換えるURLへの署名した要求など)は今どおりプロキシで送る。中継を設定していないサーバーでは`default`と同じ |
| `outboundAddressFamily` | `default` | `outgoingAddressFamily`どおり |
| | `ipv4` / `ipv6` | そのfamilyのアドレスだけにつなぐ(無ければエラー)。`outgoingAddressFamily`より優先する |
| | `prefer-ipv4` / `prefer-ipv6` | そのfamilyのアドレスを先に試し、残りを後に試す(`outgoingAddressFamily`で絞らない) |

- 判定はホスト名(小文字、IDNはpunycode、末尾のドットは外す)で行う。`instance.host`がportを含むとき(`host:port`)は、portを外した名前で引く。portだけが違う行が複数あれば、portの無い行の設定を使う(どれもportを含むなら、`host`の文字列の小さい行)。ActivityPub以外の通信(メディアプロキシ、URLプレビューなど)も、同じホストへなら同じ設定に従う
- address familyは、直接つなぐときと、`http` / `https`のプロキシを通すhttpsの宛先(CONNECTの宛先をIPにする、#4509)に効く。**中継Workerを通すときは効かない**(Workerから先のfamilyはCloudflareが決める)。http://の宛先をプロキシへ渡す形と`socks5`のプロキシでも効かない(プロキシが名前を引く)
- `proxy` / `relay`は、プロキシの無いサーバーでは`default`と同じ(直接つなぐ)
- 設定はプロセスの中に持ち、接続のたびにDBを引かない。管理画面とAPIから変えたときは、変えたプロセスがその場で読み直し、他のプロセス(workerなど)は通知を受けて裏で読み直す。通知を取りこぼしても、前の読み込みから1分を過ぎた後の最初の接続で、裏で読み直す(その接続自身は前の設定で出る)。DBが読めない間は前の設定のまま動き、10秒おきに読み直しを試す
- 経路は要求ごとに選ぶので、変えた次の要求から効く。address familyは接続を張るときに選ぶので、新しく張る接続から効く。同じ宛先へ張ってある接続(keep-aliveやHTTP/2)は、閉じるまでそのまま使い回す(使われずに90秒たつと閉じる)
- 設定で経路を変えた要求は、ログに`safehttp: route chosen by the host's setting`(debug)が出る。経路ごとの数(管理画面)は経路の名前で数えるので、設定で選んだかは数には出ない

#### 前段 proxy の信頼 (`trustProxy`)

クライアント IP (rate limit・サインイン履歴・IP 履歴に使う) は `X-Forwarded-For` を右から左へ見て、**`trustProxy` に含まれない最初のアドレス**を採る。接続元が `trustProxy` に含まれなければ `X-Forwarded-For` は見ない。

| 書き方 | 意味 |
|---|---|
| 未設定 | 既定値 `10.0.0.0/8` / `172.16.0.0/12` / `192.168.0.0/16` / `127.0.0.1/32` / `::1/128` / `fc00::/7` (upstream と同じ) |
| CIDR / 素の IP のリスト | 書いたものだけを信頼する。素の IP は `/32` (`/128`) として扱う。`loopback` / `linklocal` / `uniquelocal` (upstream の proxy-addr の名前) も書ける |
| カンマ区切りの文字列 | リストと同じ (`MK_TRUSTPROXY=10.0.0.0/8,192.0.2.1` のように環境変数で渡すとき) |
| `false` / `[]` / `''` | どの proxy も信頼しない (`X-Forwarded-For` を無視して接続元アドレスを使う)。**UNIX ソケットで待ち受けているときは例外**で、接続元アドレスが無いので `X-Forwarded-For` (無ければ `X-Real-IP`) を読む (下記) |
| `true` / 数値 | **起動エラー** |

- **書いた範囲だけを信頼する。** 以前は Echo の既定で loopback / link-local / private が常に信頼されていたので、CDN の範囲だけを書いても private アドレスからの `X-Forwarded-For` が信頼され続けた。既定値 (未設定) のときの挙動は、`127.0.0.2`-`127.255.255.255` と link-local (`169.254.0.0/16` / `fe80::/10`) を信頼しなくなった点を除いて変わらない (どちらも upstream の既定にも入っていない)。必要なら `loopback` / `linklocal` を足す。
- **アップグレード時の注意: `trustProxy` を明示している構成は、前段 proxy のアドレスが入っているか確かめる。** 以前は上記の理由で、`trustProxy` に CDN の範囲だけを書き、nginx は同じホスト (`127.0.0.1`) や Docker の bridge network (`172.16.0.0/12` 等) から繋ぐ構成が**たまたま動いていた**。今はその nginx を信頼しないので、**全利用者のクライアント IP が nginx のアドレスになる** — rate limit のバケットを全員で共有して 429 が多発し、サインイン履歴と IP 履歴 (`user_ip`) が 1 アドレスに集まる。nginx のアドレス、または `uniquelocal` (private の範囲) / `loopback` を `trustProxy` に足す (例: `trustProxy: ['203.0.113.0/24', 'uniquelocal', 'loopback']`)。未設定のまま使っている構成は既定値に private と loopback が入っているので影響しない。
- **気付けるように 2 か所で警告を出す。** (a) 起動時に、`trustProxy` が loopback / private / unique-local のどの範囲も含まなければ (`false` / `[]` を含む) `trustProxy trusts no loopback or private address` を Warn で出す。前段を置かずに直接公開している構成ではそれが正しい設定なので、起動は止めない。UNIX ソケットで待ち受けているときは出さない (下記の理由でこの問題が起きない)。(b) 実行中に、信頼していない loopback / private アドレスから `X-Forwarded-For` 付きのリクエストが届いたら、`received X-Forwarded-For from a loopback or private address that trustProxy does not trust` を**プロセスごとに 1 回だけ** Warn で出す (`remoteAddr` にそのアドレスが載る)。(a) は設定だけを見るので、private の範囲を書いていても実際の proxy がその外にいる構成 (別の bridge network 等) は (b) でしか気付けない。
- **解釈できない値は起動エラーにする。** 以前は警告して捨てていたため、全部捨てると `X-Forwarded-For` の**最左を無条件に信頼する** Echo の既定に落ち、誰でも IP を詐称できた (`trustProxy: true` や `proxy.internal` のようなホスト名で実際にそうなる)。
- **`trustProxy: true` は受け付けない。** upstream (Fastify) では「全ての hop を信頼する」意味で、前段を経由せずに届いたリクエストが IP を自由に名乗れる。前段 proxy のアドレスを列挙すること。hop 数 (数値) も同じ理由で受け付けない。
- **`[]` は「信頼しない」。** 以前の Elythia は空リストを既定値として扱っていたが、upstream (`config.trustProxy ?? 既定`) では空リストがそのまま効くので揃えた。
- UNIX ソケットで待ち受けている場合は接続元アドレスが無いので、`X-Forwarded-For` を右から左へ見て `trustProxy` に含まれない最初の (解析できる) アドレスを採る。`X-Forwarded-For` が無ければ `X-Real-IP` を使う (接続できるのは同じホストの proxy だけという前提)。**`false` / `[]` でもこれらのヘッダは読む** — その場合は `X-Forwarded-For` の右端 (前段 proxy が追記した接続元) がそのまま採られる。

#### CDN (Cloudflare など) の後ろに置くとき

クライアント IP は、rate limit・サインイン履歴・IP 履歴 (`user_ip`) のほか、**連合の配送元の IP (#4339)** と、**受信を止める IP の照合 (#4340)** にも使う。配送元の IP は、受信 (inbox への POST) の送り元を、相手のサーバーと組にして記録し、管理画面のサーバーの情報に出す。**前段の設定を誤ると、どの利用者もどの配送も、前段のアドレスから来たように見える** (管理画面で、どのサーバーの配送元の IP も同じアドレスになる)。

CDN → nginx → Elythia の構成では、`X-Forwarded-For` は「元の送り元, CDN のエッジ」の順で届く (CDN が元の送り元を書き、nginx の `$proxy_add_x_forwarded_for` が接続元の CDN のエッジを足す)。Elythia は右から見て `trustProxy` に含まれない最初のアドレスを採るので、**CDN のエッジの範囲を信頼しないと、CDN のエッジのアドレスを採る**。次のどちらかで、元の送り元を採れるようにする。

- **`trustProxy` に CDN のエッジの範囲を足す。** Cloudflare は自社のエッジの IP の範囲を公開している。既定 (private と loopback) を残すなら、それも書く (例: `trustProxy: ['<Cloudflare の範囲>', ..., 'uniquelocal', 'loopback']`)。範囲は CDN の側で変わることがあるので、ときどき見直す
- **nginx で元の送り元に置き換える。** `ngx_http_realip_module` で CDN のエッジの範囲を `set_real_ip_from` に並べ、`real_ip_header CF-Connecting-IP;` にすると、`$remote_addr` が元の送り元になり、`X-Forwarded-For` に足されるのもそのアドレスになる。この場合は Elythia の `trustProxy` は既定のままでよい

**Cloudflare Tunnel (`cloudflared`) のように、同じホストやネットワークの中継が nginx へ繋ぐ構成では、既定のままでよい。** 中継は元の送り元を `X-Forwarded-For` に入れて渡し、nginx から見た接続元は中継の private のアドレスになるので、Elythia には「元の送り元, 中継のアドレス」の順で届き、既定の `trustProxy` (private を信頼する) が中継を飛ばして元の送り元を採る。確かめるには、公開の URL からサインインして、サインイン履歴に記録された IP が自分の送り元の IP と一致するかを見る。

`CF-Connecting-IP` を無条件に `X-Forwarded-For` へ写す形 (`proxy_set_header X-Forwarded-For $http_cf_connecting_ip;`) にはしない。CDN を通らずに nginx へ直接届いたリクエストが、任意の IP を名乗れるため。CDN を置かず nginx だけの構成では、既定のままで元の送り元を採る。

#### 外向きの通信の経路と件数を管理画面で見る (#4358)

管理画面の「外向きの通信」(`/admin/outbound`) に、外向きの経路 (`proxies` / `proxy` のフォワードプロキシ、中継 Worker、直接) の状態と、外向きのすべての要求の件数を出す。管理者だけが見られる。

- **件数は経路・用途・結果ごとに、UTC の日ごとに Redis に残る。** 用途は `deliver` / `fetch` / `media` / `other`、結果は `response` (応答あり) / `error` (エラー) / `retried` (その経路で届かず、次の経路で送り直した)。経路を選ぶ前に断った要求は「経路なし」に数える。プロキシを使う構成では、宛先の検査 (名前が引けない、内部の IP) がここに入る。プロキシの無い構成と `proxyBypassHosts` の宛先では、同じ検査が直接つなぐときに行われるので「直接」のエラーに数える。接続を使い回した要求も、その接続の経路で数える (HTTP/2 で使い回すときは経路を選び直さないが、接続が張られた経路で数える。#4360 より前は「経路なし」に数えていた)。各プロセスがメモリで数え、10 秒ごとに `outbound:count:<UTCの日付>` (`redis.prefix` が前に付く) のハッシュへ足す。最後に書いてから 9 日で消え、画面は当日と過去 7 日を出す。Redis に書けないときは、要求は止めず、数を捨てずに次に回して 1 分に 1 行 Warn を出す (書けたのに応答が失われたときは、その分を二重に足すことがある)。再起動や反映でも消えない。今の `/metrics` と 1 時間ごとのログ (`outbound: requests by purpose`) はそのまま
- **経路の状態は、各プロセスが 15 秒ごとに `outbound:routes` のハッシュへ書く。** 画面は 1 分以内に書いたプロセスの分を並べる。プロキシは `host:port` だけを出し、URL の認証情報は出さない
- **中継 Worker は、画面の「止める」で全部のプロセスから外せる。** 状態は DB (`meta.workersRelayDisabled`) に持つので、再起動しても止めたまま。操作は meta の更新の通知 (`metaUpdated`) で各プロセスがすぐ読み直す。通知が届かなかったプロセスも、写しが 5 秒より古くなった後の要求で読み直す (その要求自体は前の値で送る)。止めている間は、中継を飛ばして次の経路 (フォワードプロキシ) を使う。`proxies` に `workers` が無い構成では操作を出さない。中継を経路から恒久的に外すときは、これまでどおり `proxies` から `workers` を消す
- プロキシが 1 つ以上あれば、中継 Worker を使わない構成でも、止まったプロキシの記録を外向きの全部の Transport (共有のもの、プラグイン、診断、OAuth) で共有する (#4358 より前は、中継 Worker を使うときだけ共有していた)

#### 指定した IP からの受信を止める (#4340)

管理画面の「全般」の「連合」にある「受信を止めるIP」に、1 行に 1 つ、IP アドレスか CIDR の範囲を書くと、そこから届く配送 (inbox への POST) を 403 で断る。ドメインを変えて立て直してくる相手でも、同じマシンから送ってくる限り止まる。設定できるのは管理者だけで、DB の `meta."inboundBlockedIps"` に入る (設定ファイルや `MK_` の環境変数には無い)。

- **IPv4 で /16、IPv6 で /32 より広い範囲と、1000 を超える行は書けない。** 書いた行は正規の形に揃えて保存する (`203.0.113.77/24` は `203.0.113.0/24` になる)
- **止める前に、欄の下の「この一覧から送ってきたサーバーを見る」で、巻き添えになるサーバーを確かめる。** 配送を中継するサービスや大きなホスティングでは、多くのサーバーが同じ IP から送ってくる。出せるのは配送元の IP の記録 (#4339) にあるものだけで、記録は `enableIpLogging` が有効なときだけ取る
- 止めるのは受信だけ。こちらからの配送や、アカウント・投稿の取得 (GET) は止めない。止めた受信は、当たった行ごとに 1 分に 1 回まで `inbox: refused a delivery from a blocked IP` のログ (IP と、署名の鍵の申告上のホスト) に出る
- **照合に使う送り元の IP は、上の `trustProxy` に沿って求める。前段の設定を誤ると、どの配送も前段のアドレスから来たように見える。** そのままでは止めたい相手に当たらず、止まらない。そこで前段のアドレスを書くと、すべての受信が止まる。書く前に、管理画面のサーバーの情報の「配送元のIP」が、サーバーごとに違うアドレスになっていることを確かめる
- TS 版へ戻すと、この一覧は読まれず、止まらなくなる

### 検索

| キー | 型 | 説明 |
|---|---|---|
| `fulltextSearch.provider` | string | 検索プロバイダ名。`sqlLike` (デフォルト) / `sqlPgroonga` / `meilisearch`。**pg_bigm を使う場合も `sqlLike` のまま** — クエリ形が `lower(text) LIKE` (upstream と同じ) なので、拡張と GIN インデックスを作るだけで index が効く (#2514、手順は [deployment.md](deployment.md)) |
| `meilisearch.host` | string | Meilisearchホスト |
| `meilisearch.port` | int | Meilisearchポート |
| `meilisearch.apiKey` | string | APIキー |
| `meilisearch.ssl` | bool | SSL接続 |
| `meilisearch.index` | string | インデックス名 |
| `meilisearch.scope` | string | 検索スコープ |

provider 別の挙動:

- `sqlLike` (デフォルト) — `lower(text) LIKE '%q%'` で部分一致検索する。**ILIKE ではない** — pg_bigm の GIN index (`gin (lower(text) gin_bigm_ops)`) は LIKE しか加速せず、ILIKE だと拡張を入れても index が効かないため。追加の DB 拡張は不要だが、index が無ければ note 行数に対して線形スキャンになる。
- `sqlPgroonga` — PGroonga の `&@~` 演算子で全文検索する。日本語を含む高速な転置 index 検索が利用可能。**事前に PostgreSQL 側で pgroonga 拡張のインストールと note.text への index 作成が必要** (下記)。
- `meilisearch` — 別プロセスの Meilisearch にノートを index する。応答は 1 回の試行につき 10 秒まで待つ (#4557)。`meilisearch.host` 必須。未設定時は自動的に `sqlLike` にフォールバックする(起動時に警告する。`fulltextSearch.provider`が`sqlLike` / `sqlPgroonga` / `meilisearch` / `none`のどれでもない値のときも同じ。[効いていない設定の警告](#効いていない設定の警告-3056))。

#### PGroonga セットアップ

`sqlPgroonga` を使うには PostgreSQL に PGroonga 拡張が導入されている必要がある (公式 image には含まれていない)。インストール手順は [pgroonga.github.io](https://pgroonga.github.io/install/) を参照。導入後、各データベースで一度だけ拡張を有効化し、note.text に index を貼る:

```sql
-- DB ごとに 1 回だけ
CREATE EXTENSION IF NOT EXISTS pgroonga;

-- note.text 用の全文検索 index
CREATE INDEX IF NOT EXISTS pgroonga_note_text_idx ON note USING pgroonga (text);
```

Elythia 側のマイグレーションには含めていない。pgroonga 拡張の有無は運用環境依存のため、operator が明示的に install/index 作成する責務とする (upstream Misskey TS と同じ方針)。

### パフォーマンス

| キー | 型 | デフォルト | 説明 |
|---|---|---|---|
| `deactivateAntennaThreshold` | int | `604800000` (7 日) | この期間アクセスの無いアンテナを非活性化する閾値 (ミリ秒)。`clean` ジョブが使う |

以下の 2 つは **no-op**。Misskey YAML 互換のために受け付けて既定値も持つが、
`internal/config` の外から読まれていない。

| キー | 型 | デフォルト |
|---|---|---|
| `perChannelMaxNoteCacheCount` | int | `1000` |
| `perUserNotificationsMaxCount` | int | `500` |

### ロギング

| キー | 型 | 説明 |
|---|---|---|
| `logging.level` | string | 全体の閾値。`debug` / `info` / `warn` / `error` / `fatal` / `off`(何も書かない)。既定は`info`。`MK_LOGGING_LEVEL`で上書きできる (#3089) |
| `logging.format` | string | `pretty`(既定。1行の`key=value`のテキスト)か`json`(1行1件のJSON)。アクセスログにも掛かる。`MK_LOGGING_FORMAT`で上書きできる (#3089) |
| `logging.access.statusClasses` | []string | アクセスログに書くstatusの分類(`2xx` / `3xx` / `4xx` / `5xx`)。**`logging.access`を書かないときは全部書く**(本家は何も書かない。[docs/divergence/config.md](divergence/config.md))。書いたとき(`access: {}`や`access: ~`も含む)は本家と同じく、挙げた分類だけを書き、空なら何も書かない。`logging.level`は見ない。環境変数`MK_LOGGING_ACCESS_STATUSCLASSES`(カンマ区切り)は、設定ファイルに`statusClasses`を書いたときだけ効く (#3089) |
| `logging.domains` | map | ロガーの名前ごとの閾値。値は`logging.level`と同じ。名前が等しいか「名前.」で始まるロガーに効き、最も長く一致したものを使う(本家と同じ)。名前の決め方は下にある。環境変数では変えられない (#4371) |
| `logging.sql.disableQueryTruncation` | bool | SQLログのクエリ切り詰めを無効化 |
| `logging.sql.enableQueryParamLogging` | bool | SQLログにパラメータ値を含める |

`serve`・`dump-routes`・`migrate`・`backup take`・`backup daemon`が読む。値が不正なら起動しない(本家と同じ)。設定を読む前のログ(起動の1行目と、設定を読めなかったとき)は既定(`pretty`・`info`)で書く。本家にある`logging.access.bodies`(要求と応答の本文の採取)は効かず、書かれていれば起動時に警告を出す。本文にパスワードやトークンが入るため。ただし本家なら起動を止める値(範囲外の`bodies.maxBytes`、配列でない`statusClasses`)では、Elythiaも起動を止める。同じ設定ファイルをTSへ戻したときに初めて起動しない、ということを避けるため。

**`logging.domains`の名前は、ログを書いたGoのパッケージから決まる (#4371)。** Elythiaのロガーには名前が無いので、記録の呼び出し元のパッケージのimport pathを使う。このモジュールのパッケージは、モジュールのパスと`internal/`を外し、`/`を`.`に変える(`internal/activitypub` → `activitypub`、`internal/queue/processors` → `queue.processors`、`plugin` → `plugin`)。モジュールの外のパッケージは、import pathの`/`を`.`に変えた名前になる。`cmd/elythia`(mainパッケージ)から書いたログは`main`になる。プラグインは同梱のものも別のモジュールなので、たとえば`plugins/status`は`github.com.elythia-network.elythia-plugin-status`になる。

- **本家のドメイン名とは一致しない。** 本家の例の`core.boot`や`queue.deliver`は、Elythiaでは何にも当たらない。同じ設定ファイルを使い回すときは、Elythiaの名前で書き直す
- GORMのログ(遅いクエリとSQLのエラー)は`db`の名前になる。go-redisのログは`redislog`
- ログを書く補助関数を挟むと、補助関数のパッケージの名前になる
- 既定のロガー経由で標準のlogから流れる行(`serve`のnet/httpの`http: TLS handshake error`など)は名前が無く、全体の閾値で絞る。`slog.NewLogLogger`で受ける行(`backup daemon`のAPIのhttp.Serverのエラー)は、書いた側の`net.http`になる
- 値の検査は本家と同じ。名前が空・前後に空白がある(空白の範囲はJavaScriptの`trim()`と同じ)・`.`が続く、または値が不正か空(`queue:`だけの行)なら起動しない。`domains`が表でなくても起動しない
- 名前は書いたとおりに読む(大文字と小文字を区別する)。viperはキーの`.`を階層として読み、`queue: error`と`queue.deliver: debug`を並べるとどちらか一方を(実行ごとに違う方を)落とすので、`domains`だけは設定ファイルを直接読む。`logging`と`domains`のキー自体は、ほかのキーと同じく大文字と小文字を区別しない。別名(`*name`)とマージ(`<<:`)は、ほかのキーと同じく解く
- `domains`に全体より低い閾値があると、その閾値までの記録を組み立ててから名前で絞るので、その分の費用がかかる。書かないときは前と同じ処理になる

**JSONの形は本家と違う。** 一般のログは、Goの`log/slog`のJSONの形(`{"time":…,"level":"INFO","msg":…,<属性を平らに並べる>}`)で書く。本家は`{"timestamp":…,"level":"info","message":…,"loggerName":…,"attributes":{…},…}`で、キーの名前・levelの大文字小文字・属性の入れ子が違う。TSのMisskeyから移ったときは、収集のクエリを直す必要がある。アクセスログは`{"type":"access","timestamp":…,"method":…,"uri":…,"statusCode":…,"durationMs":…}`の形で、名前と時刻の形(UTCのミリ秒)は本家に合わせた。違いは、本家の`route`(ルートの型)の代わりに`uri`(テキストと同じく秘密のパラメータの値を伏せる)を書くことと、本家にある`responseSizeBytes`・`processId`・`isPrimary`・`workerId`が無いこと。

`logging.level`・`logging.format`・`logging.domains`のどれかを書いたときは、GORMのログ(遅いクエリとSQLのエラー)もslogを通して同じ形式と閾値で書く。書かないときは前と同じく、GORMの書式で標準出力へ書く。`backup take`・`backup daemon`も、書いたときだけ、保存先などの警告を同じ形式と閾値で書く(書かないときは前と同じく標準のlogの書式)。`serve`と`dump-routes`では、標準のlogにしか出ないエラー(net/httpの`http: TLS handshake error`など)を、閾値がinfoより上ならその閾値で書く(`warn`で消えないようにするため。`fatal`ではerrorとして流れるので書かない)。

### バックアップ (`backup.*`)

`elythia backup`(バックアップ用のimageの`backup`サービスと、定期実行の`backup-daemon`サービス)と、本体(管理画面。`backup.server.*`)が読む。取る・確かめる・定期実行の手順と保存先に置かれるもの、管理画面は[DBのバックアップ](backup.md)に、戻す手順は[デプロイ](deployment.md#バックアップから戻す-restore)にある。**保存先の認証情報はDBではなくここに置く。** DBが失われたときにも、バックアップを取り出せる必要があるため(ドライブのオブジェクトストレージの設定はDBの`meta`にあるので流用しない)。

| キー | 型 | 説明 |
|---|---|---|
| `backup.storage.type` | string | `s3`(S3互換)か`dir`(ディレクトリ)。必須 |
| `backup.storage.s3.endpoint` | string | 接続先のURL(`https://`。`http://`は経路を信頼できるときだけ)。空ならAWS S3 |
| `backup.storage.s3.region` | string | region。空なら`us-east-1` |
| `backup.storage.s3.bucket` | string | bucket。必須 |
| `backup.storage.s3.prefix` | string | 世代を置くkeyの接頭辞。前後の`/`は無視する |
| `backup.storage.s3.accessKey` / `secretKey` | string | 認証情報。どちらも必須 |
| `backup.storage.s3.forcePathStyle` | bool | path形式でbucketを指す(MinIOなど) |
| `backup.storage.dir.path` | string | 別の機器をmountしたディレクトリ。**既に存在し、根に目印のファイル`.elythia-backup`がある必要がある**(mountが外れているときに、同じホストのディスクへ黙って書き始めないよう、どちらも作らない。作り方は[DBのバックアップ](backup.md#ディレクトリ)) |
| `backup.encryption.enabled` | bool | dumpをageで暗号化する |
| `backup.encryption.recipients` | string[] | ageの公開鍵(`age1...`)。`enabled`のとき1つ以上必須。取るのに要るのはこれだけ |
| `backup.encryption.identityFile` | string | ageの秘密鍵のファイル。確かめる・戻すときに使う。リポジトリの外に置く |
| `backup.integrityKeyFile` | string | 世代の`meta.json`とRedisのリストアの記録に署名する鍵(HMAC-SHA256)のファイル。32バイト以上(前後の空白は無視)。設定すると、取るときに署名し、戻す・確かめるときに署名の無い・合わない世代を断る。空なら署名しない。バックアップ用のホストにだけ置き、保存先には置かない([DBのバックアップ](backup.md#署名)) |
| `backup.tools.pgDump` | string | `pg_dump`のパス。空ならPATHから探す |
| `backup.tools.pgRestore` / `initdb` / `pgCtl` | string | `pg_restore` / `initdb` / `pg_ctl`のパス。空ならPATHから探す。`pg_restore`は、`elythia backup restore`がDBへ戻すときと、`elythia backup verify`が使い捨てのPostgreSQLへ戻すときに使う。`initdb` / `pg_ctl`は`verify`だけが使う |
| `backup.schedule.interval` | string | `elythia backup daemon`が取る間隔(Goのduration。例: `24h`)。1分以上。空なら定期実行しない |
| `backup.schedule.at` | string | 取る時刻(`HH:MM`)。プロセスのタイムゾーン(`TZ`)で読む。省略可。付けるなら`interval`は24時間を割り切る値か24時間の倍数にする(それ以外は再起動で枠の位相が変わり、起動時に警告する) |
| `backup.schedule.keep` | int | 残す使える世代の数。古い世代は、使える新しい世代がこの数そろってから消す。`0`なら消さない |
| `backup.schedule.verify` | bool | 取った後に毎回確かめる。`true`を推奨する。暗号化しているなら`backup.encryption.identityFile`も要る(空なら起動しない) |
| `backup.schedule.delayAfter` | string | 最後の使える世代からこの時間を過ぎたら遅れを知らせる。空なら`interval`の1.5倍。`interval`より短くできない |
| `backup.schedule.listen` | string | daemonの制御API(平文のHTTP)の待ち受け。空なら持たない。composeでは`:3010`(`backup-daemon`はportを公開しない)、バイナリを直接実行するなら`127.0.0.1:3010`のように絞る |
| `backup.notify.webhookUrl` | string | 失敗・食い違い・遅れの通知先。空ならログにだけ残す |
| `backup.notify.format` | string | `generic` / `discord` / `slack`。空なら`generic` |
| `backup.server.storage.*` | object | 本体(管理画面)が読む保存先。`backup.storage`と同じ形。**`type`が空なら`backup.storage`を使う**。本体には一覧・読み取り・削除の権限があればよく、書き込みは要らない。バックアップ用のサービスとは別の鍵を本体に渡したいときに、ここに書く |
| `backup.server.pricePerGbMonth` | number | 1GBあたりの月額。0より大きいと、管理画面に月額の目安を出す(1GBは2^30バイト。S3・R2の課金の単位に合わせた) |
| `backup.server.serviceUrl` | string | `elythia backup daemon`の制御API(`backup.schedule.listen`)のURL(例: `http://backup-daemon:3010`)。空なら、管理画面から取る・確かめるができない(一覧・削除・ダウンロードはできる) |
| `backup.server.serviceToken` | string | 制御APIの認証。本体は`Authorization: Bearer <値>`で送り、daemonは同じ値で照合する。空なら、`serviceUrl`があっても本体は依頼を送らない(起動時に警告する)。daemonは、`schedule.listen`を書いたのにこれが空なら起動しない |

`backup:`の節は`MK_*`の環境変数では作れない(`bindEnvKeys()`に無い)。

### メンテナンスモード (`maintenance.*`)

`elythia maintenance`と、本体の各プロセスが読む。メンテナンスの使い方は[デプロイ](deployment.md#メンテナンスモード)にある。節ごと省略でき、どのキーにも既定がある。どちらも`bindEnvKeys()`にあるので、節が無くても`MK_MAINTENANCE_MAINTENANCEDB` / `MK_MAINTENANCE_DRAINTIMEOUT`で設定できる。

| キー | 型 | 説明 |
|---|---|---|
| `maintenance.maintenanceDb` | string | 判定役が`pg_stat_activity`を数えるときに繋ぐDB。既定は`postgres`。`db.db`と同じ名前にはできない(判定役の接続が数に入り、0にならない)。この節があれば設定を読む時点で拒む。節が無いまま`db.db`が`postgres`の構成では起動は止めず、判定役が判定を拒んで`elythia maintenance status`の`judge error`に出す(メンテナンスは`entering`から進まない)。DBのユーザーに`CONNECT`の権限が要る(`postgres`はPUBLICに許されている) |
| `maintenance.drainTimeout` | string | 判定役がプロセスの手放し始め(報告が`draining`か`drained`)を初めて見てからこの時間を過ぎても、そのプロセスの接続が残っていたら、判定役が、手放すと報告しているプロセス(報告が`drained`か、上限を過ぎても`draining`)のElythiaの接続(`application_name`の`<host>-<pid>-<乱数>`が報告と一致し、判定役と同じroleのもの)を`pg_terminate_backend`で切る(Goのduration)。既定は`30s`。0より大きい値にする。それ以外の接続(運営者の`psql`、報告の無いプロセスや`running`のプロセスの接続)は切らない |

## 環境変数オーバーライド

`MK_`プレフィックス付きの環境変数で設定値を上書きできる。ネストキーは`_`区切り。

| 環境変数 | 対応YAMLキー |
|---|---|
| `MK_URL` | `url` |
| `MK_PORT` | `port` |
| `MK_SOCKET` | `socket` |
| `MK_DB_HOST` | `db.host` |
| `MK_DB_PORT` | `db.port` |
| `MK_DB_DB` | `db.db` |
| `MK_DB_USER` | `db.user` |
| `MK_DB_PASS` | `db.pass` |
| `MK_DB_EXTRA_CONNECTIONTIMEOUTMILLIS` | `db.extra.connectionTimeoutMillis` |
| `MK_DB_JIT` | `db.jit` |
| `MK_REDIS_HOST` | `redis.host` |
| `MK_REDIS_PORT` | `redis.port` |
| `MK_REDIS_PASS` | `redis.pass` |
| `MK_REDIS_DB` | `redis.db` |
| `MK_REDIS_USERNAME` | `redis.username` |
| `MK_ID` | `id` |
| `MK_MAXFILESIZE` | `maxFileSize` |
| `MK_MEDIAPROXYSECRET` | `mediaProxySecret` |
| `MK_PLUGINSECRETKEY` | `pluginSecretKey` |
| `MK_TESTMODE` | `testMode` |
| `MK_DISABLEENDPOINTRATELIMITS` | `disableEndpointRateLimits` |
| `MK_BCRYPTCOST` | `bcryptCost` |
| `MK_CROSSORIGINOPENERPOLICY` | `crossOriginOpenerPolicy` |
| `MK_NOTEHOOKCONCURRENCY` | `noteHookConcurrency` |
| `MK_MEDIAPROXYCONCURRENCY` | `mediaProxyConcurrency` |
| `MK_QUEUEIDLEPOLLSECONDS` | `queueIdlePollSeconds` |
| `MK_QUEUESTUCKWORKERSECONDS` | `queueStuckWorkerSeconds` |
| `MK_QUEUEHANDLERDEADLINESECONDS` | `queueHandlerDeadlineSeconds` |
| `MK_EFFECTIVEPOLICYPROVIDERCACHEENTRIES` | `effectivePolicyProviderCacheEntries` |

用途別Redisも同様 (例: `MK_REDISFORPUBSUB_HOST`)。

**上表は一部。** `internal/config/config.go` の `bindEnvKeys()` は **100 キー**を
登録している (関数の中の文字列の数)。内訳は用途別 Redis 5 系統 (`redis` / `redisForPubsub` /
`redisForJobQueue` / `redisForTimelines` / `redisForReactions`) が各 9、`db.*` が 11、
`logging.*` が 4 (`level` / `format` / `sql.*` の 2)、`sentryForBackend.options.{dsn,environment}` が 2、
`maintenance.*` が 2、`workersRelay.*` が 3、残り 33 がトップレベル。全量はその関数を見ること。

**登録の有無で「作れるか」だけが変わる。** Viper は `AutomaticEnv` を有効にしている
ので、**設定ファイルにそのキーが書かれていれば `MK_` で上書きできる**。`bindEnvKeys()`
に登録されているキーは、ファイルに書かれていなくても `MK_` だけで設定できる。

| | `bindEnvKeys()` に登録あり | 登録なし |
|---|---|---|
| yml にキーがある | `MK_` で上書きできる | **`MK_` で上書きできる** |
| yml にキーが無い | `MK_` だけで設定できる | **効かない** (黙って無視される) |

引っかかるのは `.config/*.yml.example` が既定でコメントアウトしているものです。
`#meilisearch:` と `#<queue>JobConcurrency` / `#<queue>JobPerSec` は**コメントアウト
されたまま**なので、example をそのまま使う構成では `MK_MEILISEARCH_HOST` /
`MK_DELIVERJOBCONCURRENCY` を export しても効きません。使うならまず yml 側の
コメントを外してください。`db.extra.ssl` (example ではコメントアウト) も同じで、
`MK_DB_EXTRA_SSL` を効かせるには yml に `extra:` と `ssl:` の行が要ります。

キー単位の判定です。`meilisearch:` ブロックだけあって `apiKey:` 行が無ければ
`MK_MEILISEARCH_APIKEY` は効きません。

ファイルに書かずに環境変数だけで設定したいものは `bindEnvKeys()` への追加が要ります。

効かない`MK_*`は、起動時に警告します(次の節)。

### 効いていない設定の警告 (#3056)

起動はするが黙って効かない設定を、`serve`の起動時にWarnで出し、`admin/self-check`と`elythia doctor`の`config.consistency`にも出す。**起動は止めない**(開発の構成や、今動いている構成を起動できなくしないため)。`doctor`でも警告なので、終了コードは変えない。値は出さず、キーの名前だけを出す。環境変数はプロセスごとに見る。`admin/self-check`に出るのは応答したプロセスの分だけで、ロールを分けた構成のqueue側の分は、そのプロセスの起動ログで見る。`migrate`や`backup`のサブコマンドは警告を出さない。

| 警告 | 条件 |
|---|---|
| 効いていない`MK_*`(`key`は変数の名前) | `MK_`で始まる、空でない環境変数のうち、viperが読まないもの。読む名前は、viperが値を組み立てるときに使うキーの一覧(`AllKeys()`。設定ファイルにあるキーと`bindEnvKeys()`のキー)から作るので、上の表と同じ判定になる(ファイルに`host:`とだけ書いたnullのキーも、キーはあるので効く)。設定ではない変数(`MK_ONLY_SERVER` / `MK_ONLY_QUEUE`と、開発用の`MK_UPSTREAM_DIR` / `MK_UPSTREAM_REQUIRE`)は除く。名前は大文字だけを見る(viperが大文字の名前しか読まないため、小文字の`mk_db_host`は警告もしない)。本家だけが読む変数(`MK_DISABLE_CLUSTERING`など)も、Elythiaでは効かないので警告する。**制限**: 設定ファイルにキーはあるが、Elythiaが使わないキー(TS版から引き継いだ設定にある本家だけのキーなど)に当たる変数は、viperは読むので警告しない(値はどこにも使われない)。プラグインが自分で読む変数は`MK_`で始めない(`plugin.Config`のGoDoc) |
| `fulltextSearch.provider` | `sqlLike` / `sqlPgroonga` / `meilisearch` / `none`(大文字小文字は問わない)のどれでもない。`sqlLike`で検索する |
| `meilisearch.host` | `fulltextSearch.provider`が`meilisearch`なのに`meilisearch.host`が無い。`sqlLike`で検索する |
| `url` | `http`で、ホストがlocalhost(`*.localhost`を含む)でもループバックのアドレスでもない |

設定ではない`MK_*`の一覧(`internal/config/consistency.go`の`nonConfigEnv`)は、Goのコード(テストを除く)が文字列で読む`"MK_..."`のうち、設定のキーではないもの全部と一致するかをテスト(`TestNonConfigEnvMatchesSources`)が確かめる。

**`MK_*` は設定ファイルより優先されます。** 手元で export したまま
`internal/config` のテストを走らせると、ファイルの値を期待するケースが落ちます。

新しいオーバーライド対象を追加する場合は`internal/config/config.go`の`bindEnvKeys()`にキーを追加する。

## プロセスの役割 (Web / 配送の分離)

対応するYAMLキーは無く、**環境変数だけ**で指定する (upstream Misskey と同じ変数名)。
設定ファイルは両ノードで同一のものを使う。同じホストで複数のプロセスを動かすときは、
`MK_PORT` / `MK_SOCKET`でプロセスごとにlistenの先を分ける(listenできないと`elythia serve`は
終了コード1で終わる。#3633)。

| 環境変数 | 用途 |
|---|---|
| `MK_ONLY_SERVER` | HTTPのみ提供。ジョブは積むが処理しない |
| `MK_ONLY_QUEUE` | ジョブキューのみ処理。APIは生えず`/healthz`だけ応答する |

値は`1` / `true` / `yes` / `on`で有効、`0` / `false` / `no` / `off` / 空で無効。
未知の値と、両方を同時に有効化した場合は起動時エラーになる。

未指定なら1プロセスが両方を担う (既定・従来どおり)。運用手順は
[デプロイ](deployment.md#web-と配送を別ノードに分ける)を参照。

## フロントエンド関連環境変数

| 環境変数 | 用途 |
|---|---|
| `MISSKEY_FRONTEND_DIR` | ビルド済み SPA (vite 出力)。既定 `frontend/built/_frontend_vite_` |
| `MISSKEY_FRONTEND_DIST_DIR` | locales / fonts 等の dist。既定 `frontend/built/_frontend_dist_` |
| `MISSKEY_FRONTEND_EMBED_DIR` | embed 用の vite 出力。**既定値は `MISSKEY_FRONTEND_DIR` の sibling として解決される** — 別の変数を要求すると設定漏れに気付けないまま `/embed_vite/*` が 404 になるため (以前は dev server proxy へ落ちて 502 だった。dev モード以外では proxy しない) |
| `MISSKEY_SW_DIST_DIR` | service worker の出力。既定値の解決は embed と同じ |
| `MISSKEY_FLUENT_EMOJI_DIR` | fluent-emoji ディレクトリ (実績バッジ / 通知アイコン)。既定 `frontend/node_modules/@misskey-dev/emoji-assets/built/fluent-emoji` |
| `MISSKEY_TWEMOJI_DIR` | Twemojiアセットディレクトリ。既定 `frontend/node_modules/@misskey-dev/emoji-assets/built/twemoji` |
| `MISSKEY_CLIENT_ASSETS_DIR` | クライアントアセットディレクトリ。既定 `frontend/packages/frontend/assets` |
| `MISSKEY_STATIC_DIR` | 静的ファイルディレクトリ (favicon等。本家の `packages/backend/assets` に当たる)。既定 `frontend/assets` |
| `MISSKEY_REPO_ASSETS_DIR` | 本家のリポジトリ直下のアセット (ai.png, banner等)。既定 `frontend/repo-assets` |

## テスト用環境変数

CIでのテスト実行時に使用。Redis は testcontainers が立てるが、**PostgreSQL は自分で用意する**。既定は `localhost:5432` の `misskey_test` に `mk` / `mk` で、違う接続先を使うときだけ `.env.test` を置くか export する (→ [testing.md](testing.md))。

`TEST_REDIS_*` を読むのは `internal/core/chart` だけで、`SetupRedis` は環境変数を見ずに必ず testcontainers を立てる。

| 環境変数 | 用途 |
|---|---|
| `TEST_DB_HOST` | テスト用PostgreSQLホスト |
| `TEST_DB_PORT` | テスト用PostgreSQLポート |
| `TEST_DB_NAME` | テスト用データベース名 |
| `TEST_DB_USER` | テスト用ユーザー名 |
| `TEST_DB_PASS` | テスト用パスワード |
| `TEST_DB_SSLMODE` | テスト用SSLモード |
| `TEST_REDIS_HOST` | テスト用Redisホスト |
| `TEST_REDIS_PORT` | テスト用Redisポート |

## マイグレーションの接続先

`elythia migrate` は **`DATABASE_URL` を読まない**。`-config` (既定 `.config/default.yml`) を読み、`db.*` から DSN を組み立てる。TLS (`db.extra`) とパスワードのエスケープは本体と同じ規則に従う (以前は `db.extra.ssl` を見ずに常に平文で繋いでいた)。

```bash
make migrate-up                                    # .config/default.yml へ
go run ./cmd/elythia migrate -config .config/other.yml   # 別の設定ファイルへ
MK_DB_HOST=other-host make migrate-up              # 個別キーだけ環境変数で上書き
```

## 設定例

### 最小構成

```yaml
url: http://localhost:3000
port: 3000
db:
  host: localhost
  port: 5432
  db: misskey
  user: misskey
  pass: misskey
redis:
  host: localhost
  port: 6379
id: aidx
```

### 本番構成例

```yaml
url: https://misskey.example.com
port: 3000
db:
  host: db.internal
  port: 5432
  db: misskey
  user: misskey
  pass: strong-password
  extra:
    ssl: true
redis:
  host: redis.internal
  port: 6379
  pass: redis-password
redisForJobQueue:
  host: redis-jobs.internal
  port: 6379
  pass: redis-password
  db: 1
meilisearch:
  host: search.internal
  port: 7700
  apiKey: your-api-key
  index: misskey
id: aidx
maxFileSize: 524288000
```
