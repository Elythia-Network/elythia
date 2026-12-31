# 純正 Misskey との差分: 設定・streaming・job queue

[差分カタログの目次](../divergence.md) にある分類と基準 (Elythia と追従している本家の版) は、このファイルにも当てはまる。

## 4. 設定ファイル (YAML) の独自キー

| キー | 用途 |
|---|---|
| `jobQueueDriver` | queue 実装選択。**`mkq` (BullMQ wire 互換) のみ**。未知値は起動時 error。legacy の `asynq` は #2985 で削除し、明示すると「削除済み」と分かる文面で起動エラーにする (黙って mkq へ倒すと、予約投稿の可否やレート上限の効き方まで変わったことに気付けない) |
| `jobQueueAutoScale` / `maxWorkers` / `minWorkers` / `maxWorkersGlobal` / `autoScaleCooldownSeconds` | AIMD auto-scale controller |
| `deliverJobKeepFailed` / `inboxJobKeepFailed` / `deliverJobKeepCompleted` / `inboxJobKeepCompleted` | queue bucket の retention 件数 |
| `nsfwDetectorUrl` / `nsfwDetectorAuthHeader` / `nsfwDetectorTimeout` | Elythia 独自の汎用 NSFW detector 契約 (`POST` 生バイト → `{"score": float64}`)。**upstream 2026.7.0 の公式 sensitive-detector (meta 駆動) が未設定のときの fallback** |
| `videoThumbnailGeneratorMode` | `post` (既定、multipart POST) / `get` (Misskey TS 仕様互換) |
| `mediaProxySecret` | mediaproxy URL の HMAC 署名鍵 |
| `disableEndpointRateLimits` | bench 用。有効時に起動 warn |
| `testMode` / `enablePprof` / `enableMetrics` | 破壊的 endpoint / pprof / Prometheus の有効化。いずれも起動時 warn |
| `enableTimelineCache` / `timelineCacheTtlSeconds` | TL 1 ページ目の viewer 別短 TTL cache (opt-in) |
| `db.maxOpenConns` ほか pool tuning / `redis*.poolSize` | Go 固有 |
| `db.extra.sslmode` / `db.extra.sslrootcert` | DB 接続の TLS を libpq の語彙で指定する。upstream は `db.extra` を node-postgres の pool へ素通しするので `ssl` の object に任意の TLS オプション (PEM の `ca` など) を書けるが、pgx は CA をファイルパスでしか受けないため別キーにした (docs/configuration.md「DB 接続の TLS」) |
| `db.extra.connectionTimeoutMillis` の範囲と既定 | キーと単位は upstream (node-postgres の pool option) と同じ。**区切る範囲と既定が違う**。Elythia が区切るのは接続の確立だけで、upstream (pg-pool) が同じ値で区切る pool の空き待ちは区切らない。upstream は 1 回の接続全体をミリ秒で、Elythia はアドレスごとに秒へ切り上げた `connect_timeout` で区切る。既定は upstream が待ち続ける、Elythia は 10 秒 (#3632、docs/configuration.md「DB への接続を待つ上限」) |
| `db.jit` | **Elythia独自**。既定でElythiaの接続のJITを切る(接続の開始時に`options=-c jit=off`を送る)。upstreamは何も送らない。JITのコンパイルが問い合わせより長くかかるため(#4327、docs/configuration.md「PostgreSQLのJIT」)。PgBouncerなどを挟む構成では、TS版から上げると起動で止まりうる。`true`にすると送らない |
| `redis*.path` | ioredis 互換の UDS alias。同じ config を TS/mk で共有する drop-in 切替のため |
| `bcryptCost` | account password のハッシュ強度 (既定 10、範囲 4-31)。upstream は全経路 cost 8 固定で設定不可 |
| `crossOriginOpenerPolicy` | `Cross-Origin-Opener-Policy` の値 (既定 `off`)。upstream はテスト専用の cross-origin-isolation モードでしか出さない |
| `proxies` | 外向きHTTPのプロキシを複数書き、止まったものを30秒避けて次を使う (#4291)。upstreamの`proxy`は1つだけで、止まると外向きの通信がすべて止まる。`proxy`はupstreamと同じ意味のまま残し、両方あれば`proxies`を使う。全部止まっても直接はつながない (docs/configuration.md) |
| `workersRelay` | Cloudflare Workersで動かす中継を、`proxies`の経路の1つにする (#4304)。upstreamに無い。`proxies`に`workers`と書いたときだけ使い、既定では配送だけに使い、`proxies`の位置の順に試す。`preferFor`に挙げた用途は、中継を先に試す (#4413)。直接はつながない (docs/configuration.md) |
| `MK_*` 環境変数オーバーライド | upstream に同等機構なし |
| `logging.access` を書かないとき | **アクセスログを全部書く** (#3089)。upstream は書かないと何も書かない。Elythia は前から全部の要求を書いていたので、合わせると設定を書いていないインスタンスで急に消える。書いたときの `statusClasses` の意味は upstream と同じ |
| `logging.domains` の名前 | **ロガーの名前は、ログを書いた Go のパッケージから決まる** (#4371)。`activitypub`、`queue.processors`、`db` (GORM) のような名前で、upstream のドメイン名 (`core.boot`、`queue.deliver` など) とは一致しない。一致の規則 (最も長く一致した名前を使う) と値の検査は upstream と同じ。詳細は [configuration.md](../configuration.md#ロギング) |
| `logging.format: json` の形 | **キーと形が upstream と違う** (#3089)。一般のログは Go の `log/slog` の JSON (`time` / `level` は大文字 / `msg` / 属性は平ら)、upstream は `timestamp` / `level` は小文字 / `message` / `attributes` の入れ子。アクセスログは名前を upstream に合わせたが、`route` の代わりに秘密を伏せた `uri` を書き、`responseSizeBytes` などのプロセスの情報は書かない。詳細は [configuration.md](../configuration.md#ロギング) |

逆方向 (upstream にあって Elythia に無い): `threadPoolSize`、`logging.access.bodies` (2026.7.0 のログ基盤刷新分。`logging.level` / `logging.format` / `logging.access.statusClasses` は #3089 で、`logging.domains` は #4371 で足した。`bodies` は書かれていれば起動時に警告する)、`sentryForBackend.disabledIntegrations`。

## 4-1. WebSocket streaming チャンネル

| チャンネル | 内容 |
|---|---|
| `notifications` | **Elythia 独自**。upstream の 19 チャンネルに無い (upstream は `main` に通知を流す)。通知だけを購読したいクライアント向け。**これに依存するクライアントは Misskey TS では動かない**ので、Misskey TS でも動かしたいクライアントは `main` を使うこと |
| `bubbleVersus` | **Elythia 独自** (#3230)。バブルゲームの対戦の招待と、その返事 (受けた・断った・取り消した) を本人へ届ける。`read:account` |
| `bubbleVersusMatch` | **Elythia 独自** (#3230)。対戦 1 つ分 (`matchId` を渡す)。**参加者しかつなげない** (観戦は無い)。準備・攻撃・盤面の要約・切断の申告を受け、開始・攻撃・終局を流す。終局の報告は記録が大きいので API (`bubble-game/versus/report`) で送る。`read:account` |

Elythia 独自の 3 つを足して Elythia は 22 チャンネル。

**`connect` の `id` は 128 バイトまで。** upstream に長さの上限は無い。超えたものは、チャンネル数の上限を超えたときと同じく何も返さずに無視する (misskey-js の`id`は連番)。

upstream の 19 チャンネルは**すべて実装済み**で、名前も upstream に揃えてある (`clip` は 2026.10.1 で増えた、#3809)。
以下は wire 上のチャンネル名 (`connect` の `channel` に渡す値 = upstream の `chName`)。
**ソースのファイル名は kebab-case だが、チャンネル名は camelCase** なので取り違えないこと
(`chat-room.ts` の `chName` は `chatRoom`)。

```text
admin antenna channel chatRoom chatUser clip drive globalTimeline hashtag
homeTimeline hybridTimeline localTimeline main queueStats reversi
reversiGame roleTimeline serverStats userList
```

この一覧と上の表の合計が `internal/server` の登録名 (`builtinStreamChannels()` の一覧、#3692) と一致すること
は `TestDivergenceDoc_StreamChannelsMatchRegistry` が固定する。ただし固定できるのは
**Elythia 側だけ**で、「upstream は 19」「名前も upstream に揃えてある」の検証は入って
いない (`test-shards` は本家のソースを取得しない)。upstream が増減した場合は
本家の版を上げる PR で人が見る。

`clip` チャンネル (#3809) の振る舞いは本家と同じ (公開クリップは未ログインでも、非公開は持ち主だけが
購読でき、`updated` / `deleted` を body `null` で流す。`updated` はクリップごとに 3 秒の窓で先頭と末尾の
1 回ずつに間引く。窓はプロセスごと)。違いは 1 つで、**`deleted` はクリップを消せた後に流す**。本家は
DELETE の前に流すので、DELETE が失敗しても購読者には `deleted` が届く。

## 4-3. job queue の構成差分

**driver は mkq だけ (#2985)。** upstream は BullMQ 一択で driver という概念を持たない。
Elythia には一時期 asynq driver もあったが、既定を mkq にしてから 4 か月以上 asynq へ
戻す判断が要らなかったので削除した。**`jobQueueDriver: asynq` を書き残したままの設定は
起動しない** (`config.Load` を通る `elythia migrate` 等のサブコマンドも同じ) — 黙って mkq で起動すると
driver が入れ替わったことに気付けず、予約投稿の可否やレート上限の効き方まで変わる。
行を消すか `mkq` に直すと起動する。

**移行は片道。** asynq の未処理ジョブは Redis の `asynq:{<queue>}:*` に居り、mkq
(`bull:*`) からは見えないので、残したまま切り替えると未配送の AP activity と未処理の
inbox が黙って消える。**新ビルドは起動を拒むので後から捌けない** — 切り替え前に
**旧ビルドでそのキーが空になるまで回す**しかない。

**同時実行数 (`deliverJobConcurrency` / `inboxJobConcurrency` / `relationshipJobConcurrency`) が負の値なら起動しない (#4164)。** upstream 2026.11.0 (#18081) と同じく、書き間違いに気付けるよう止める。**0 は受ける** (upstream は 1 未満を全て拒む)。Elythia では 0 を「未設定」と同じく既定の数、自動調整 (`jobQueueAutoScale`) を有効にしていればその対象として扱ってきたので、0 を書いた設定を起動できなくしないため。

upstream は用途ごとに **10 queue** に分けるが、Elythia は **8 queue** に集約している (`internal/queue/driver/mkqdriver` の `QueueNames`)。処理する仕事は同じで、束ね方だけが違う。

| upstream の queue | Elythia の実体 |
|---|---|
| `deliver` | `deliver` |
| `inbox` | `inbox` |
| `system` | `maintenance` (cron 群: chart tick/resync/clean, checkExpiredMutings, archiveAnnouncements, clean, cleanRemoteNotes, checkModeratorsActivity, instanceRefresh, retentionAggregate, chunkedUploadGc, orphanUserCleanup, orphanAttachmentCleanup, resendQuoteRequests) |
| `endedPollNotification` | **queue ではなく常駐 goroutine** (`corepoll.ExpiryWorker`、60 秒間隔) |
| `postScheduledNote` | `deliver` の `note:postScheduled` |
| `db` | `export` の `export` / `import` / `importCustomEmojis`、`deliver` の `maintenance:deleteAccount` |
| `relationship` | `relationship` |
| `userWebhookDeliver` | `webhook` の `webhook:user` |
| `systemWebhookDeliver` | `webhook` の `webhook:system` |
| `objectStorage` | `objectStorage` |
| — | `push` (Web Push 配信、upstream は system queue 内で処理) |

`objectStorage` は `deleteFile` / `cleanRemoteFiles` とも upstream と同じ job 構成 (#2325)。振り分けも upstream に揃えてあり、ローカル FS 保存 (`storedInternal=true`) の実体は同期削除、object storage 上の実体だけを queue に逃がす。`clean-remote-files` は「job 1 本が内部でバッチ削除を回す」形も upstream と同じで、リモートキャッシュの件数ぶん job を積んで Redis を圧迫することはない。ただし Elythia はリモートメディアをキャッシュしないので、**Elythia が作った行に対しては対象が 0 件になる** (対象は `isLink=false` のリモート行で、それを作る経路が無い)。**TS 製の DB を引き継いだときだけ対象がある** (§5.5)。job 構成を upstream に揃えてあるのは drop-in 復路のため。

**お知らせの自動アーカイブ (#3809) は、本家と同じくお知らせごとの遅延ジョブで行う (#3994)。違うのは queue とジョブの中身。**
本家 2026.10.1 は `system` queue に `archiveAnnouncement` ジョブ (job ID `archiveAnnouncement-<id>-<期限のミリ秒>`) を
お知らせごとに予約し、期限・`isActive` の変更や削除で取り消して予約し直し、起動時に Redis から消えた分を
予約し直す。Elythia は作成と、期限か `isActive` を変えた更新のときに、`maintenance:archiveAnnouncements` を
期限の時刻 (1 秒遅らせる) に積む。古い予定のジョブは取り消さない。ジョブは payload のお知らせだけでなく、
そのときに `isActive` が true で期限を過ぎた行をまとめて `isActive = false` に落とし、`updatedAt` をその時刻にする
(本家のジョブと同じ更新)。期限はそのときに保存されている値と比べるので、期限を延ばした・消した・お知らせを消した後に
古いジョブが走っても、その行は落とさない (本家がジョブの予約時刻と保存値を照合するのと同じ意味)。起動時には
queue を回すプロセスが同じジョブを 1 つ積み、期限を過ぎた行を落としてから、まだ期限の来ていない行のジョブを積み直す。
加えて、プロセスが動いたままジョブだけが失われたとき (Redis のデータが消えた、管理画面から消した) の保険として、
1 日 1 回 (00:10、プロセスの TZ) の cron で同じ処理を流す。API (`announcements`・`admin/announcements/list`・
未読のお知らせ) は本家と同じく読むときに期限を見るので、見え方は本家と変わらない。違うのは、DB の `isActive` /
`updatedAt` が変わるのが期限から 1 秒ほど遅れる点と、ジョブが失われたとき・管理画面の promote で期限の前に走らされたとき (期限前なので何もせずに終わり、積み直さない) には保険の cron まで最大 1 日遅れる点
(`admin/announcements/list` の `updatedAt` に出る) だけ。#3994 より前は毎分の cron で、何もしない回の完了の
記録を 7 日ぶん Redis にためていた。TS の DB を引き継いだときに Redis に残っている本家の `archiveAnnouncement`
ジョブは処理しないが、同じ行を起動時のジョブが落とすか、まだ期限前なら積み直す。

`note:postScheduled` / `maintenance:deleteAccount` が task type の接頭辞と違う `deliver` に載っているのは意図的なもの。いずれも実行結果が連合配送につながるジョブで、worker 2 本の `maintenance` より 16 本の `deliver` の方が捌ける。task type と queue の対応は `internal/queue/routing_test.go` が表として固定しており、変えると落ちる (#2327)。

cron の多重実行防止は **job option ではなく mkq の job ID 設計**で担保している。mkq は発火 job に決定的な ID (`repeat:<scheduleID>:<nextMillis>`) を振り、`updateJobScheduler-12.lua` が `EXISTS` で重複を弾いて `duplicated` イベントを記録する。加えて `producerId == currentDelayedJobId` の判定で、直前の発火を処理した worker だけが次を積める。

そのため `Scheduler.Register` に渡す `WithUnique` / `WithMaxRetry` / `WithProcessIn` は mkq driver では drop されるが、**現状の呼び出し方では実害が無い** (#2405)。`WithMaxRetry` は Elythia の cron が全て 0 = リトライ無しを渡しており mkq の既定と同じ、`WithProcessIn` はどの cron も渡していない。この性質は `TestScheduler_RepeatedRegisterDoesNotDuplicate` で固定してある。

`relationship` は #2403 まで `deliver` に相乗りしていたが、専用 queue に分離した。大量 follow (アカウント移行 / import) が `deliver` の worker を占有して AP 配信そのものを詰まらせ、片方を絞るともう片方も絞られる状態だったため。worker 数は 4 で、upstream の 16 とは違う。relationship job は DB bound (following 行 + カウンタ + stream publish) で外向き HTTP は `deliver` へ再 enqueue されるだけなので、`db.maxOpenConns` (既定 25) を HTTP 経路と共有する以上 16 を割くと Web 側のテールレイテンシに響く。`relationshipJobConcurrency` / `relationshipJobPerSec` はこの分離で初めて実効を持つようになった (それ以前は config として読むだけの no-op)。

**フォロー・ブロック・ミュート・リストのインポートで DB にいないリモートの利用者は、`relationship` の `relationship:importResolve` を行ごとに積んで取り込む (#4426)。** 本家は、DB にいなければ `remoteUserResolveService.resolveUser` で取り込む。フォローとブロックは DB にいるかどうかに関係なく行ごとのジョブ (`importFollowingToDb` / `importBlockingToDb`、`db` queue) を積み、ミュートとリストは 1 つのジョブの中で行を順に処理する。Elythia は 1 つの `import` ジョブの中で全部の行を処理し (#1605)、DB にいる行はその場で適用して、外へ問い合わせる行 (WebFinger と actor の取得) だけをジョブにする。違いは次のとおり。

- **同じインポートの中で同じ相手が何度出てきても、ジョブは 1 つ** (種類・リスト・acct が同じもの)。本家は行の数だけ積む
- **取り込みの失敗を分ける。** 4xx (408 と 429 を除く)、ActivityPub の self link が無い WebFinger、連合しないホスト、actor として読めない応答などは、何度試しても変わらないので再試行しない。ネットワークの失敗・5xx・408・429 と、分類できない失敗は再試行する (最大 3 回。間隔は 5 分からの指数で、5・10・20 分)。判定は `internal/core/federation/remote_user_resolve_error.go`。本家は取り込みの失敗を警告のログに残すだけで、どの種類も再試行しない (相手が一時的に落ちていた行も失われる)
- 取り込めた後の適用 (フォローなど) の失敗は、DB にいた行と同じく再試行しない。既にフォロー・ブロック・ミュート・リストに入っているものは成功として扱う
- **問い合わせが時間切れになったドメイン (登録できるドメイン、eTLD+1) は、プロセスごとに 10 分覚え、その間は同じドメインの行を問い合わせずに、試行の回数を使わずに後へ回す。** 応答しないホストは 1 件ごとに WebFinger の timeout (10 秒) まで worker を握るので、同じドメインの acct を並べたファイル (サブドメインを 1 行ずつ変えたものを含む) で `relationship` の worker がふさがらないようにする (移行のフォローとリストのプロキシのフォローも同じキューに載る)。拒否や 5xx はすぐ返るので覚えない。後へ回り続けた行は、積んでから 24 時間で捨てる。同じドメインの別のサーバーの行も覚えている間は後へ回り、応答しない行が少なければ数十分遅れるだけだが、同じドメインで応答しない行が大量に積まれていると覚え直しが続き、24 時間で捨てられることがある。IP アドレスのホストは、そのアドレスだけを覚える
- ジョブは問い合わせる前に DB を引き、積んだ後に別の経路で相手が DB に入っていれば、問い合わせずに適用する (本家の `resolveUser` も DB を先に引く)
- **リストのインポートは、本家の `UserListService.addMember` と同じくメンバーにリストの持ち主と `withReplies` を記録し、リモートのメンバーをプロキシのアカウントでフォローし、持ち主のポリシー `userEachUserListsLimit` に達したリストには足さない** (#1704)。上限は DB にいた行を先に (ファイルの順に)、取り込みのジョブの行を後に数える。取り込みのジョブは並行して走るので、数えてから足すまでの間に、上限を worker の数 - 1 人まで超えることがある (本家は 1 つのジョブの中で順に足すので超えない)。#4426 より前は、DB にいたメンバーもこの 4 つを抜かしていた。足したメンバーは、本家と同じく stream の `userAdded` で知らせ、開いているリストのタイムラインに `withReplies` も反映する (#4664。それより前は流していなかった)
- 上の段落のとおり `relationship` の job は外向きの HTTP を持たない前提だったが、このジョブだけは WebFinger と actor の取得を持つ。同時に問い合わせる数は `relationship` の worker の数 (既定は 4。`jobQueueAutoScale` を有効にして `relationshipJobConcurrency` を書かなければ、負荷に応じて増える) で絞られる。インポートの完了の通知を出さないのは本家と同じ (#2106)
- ブロックとミュートの行は、本家と同じく最初の欄だけを acct として読む (Mastodon のミュートの書き出しは 2 欄)。#4426 より前は行全体を acct として読み、2 欄の行を取り込めなかった

`objectStorage` の worker 数だけは upstream の 16 に対し Elythia は 4。実体削除は S3 への I/O 待ちが主で 1 worker あたりの効率が良く、一括削除の並列度を job 数で稼ぐ設計でもないため、`deliver` と同じ理由 (全 worker が忙しいときの Redis 接続数が worker 数に比例する) で抑えている。

**流量の上限 (`<queue>JobPerSec`) は、設定しなければ設けない (#4141)。** 本家は設定が無くても上限を設ける (2026.10.1 の `QueueProcessorService.ts`)。

| queue | 本家の既定 | Elythia の既定 |
|---|---|---|
| `deliver` | 128 件/秒 (`deliverJobPerSec ?? 128`) | 上限なし |
| `inbox` | 32 件/秒 (`inboxJobPerSec ?? 32`) | 上限なし |
| `relationship` | 64 件/秒 (`relationshipJobPerSec ?? 64`) | 上限なし |

Elythia は、値が設定されて 0 より大きいときだけ上限を設ける (`internal/server/queue_factory.go` の `perQueueRatesFromConfig`)。これらの設定は #495 (deliver)・#534 (inbox)・#2403 (relationship) で効くようにしたが、どれも未設定は上限なしのままにした (#495 を閉じた PR #531 は「config 未設定時の挙動は従来どおり」としている)。本家の既定に揃えるかどうかを決めた記録は無い。

本家から移る運営者は、`*JobPerSec` を書いていない設定ファイルのままだと流量が変わる。たとえば受信が一度に多く届くと、本家は 32 件/秒に抑えて処理するが、Elythia は inbox の worker (既定は 16) が空く限りすぐに処理するので、DB にかかる負荷の形が変わる。本家と同じ流量にしたいなら、上の値を設定ファイルに明示して書く (yml にキーが無いと `MK_*` の環境変数だけでは効かない。[configuration.md](../configuration.md#環境変数オーバーライド))。値は queue ごとに 1 本の Redis キーで数えるので、worker 数やプロセス数で割らずにそのまま書く ([configuration.md](../configuration.md))。キューのベンチ ([queue-bench.md](../queue-bench.md)) は、エンジンどうしを比べるために本家の上限を外して測っている (#4140)。

**webhook の配送は、本家と流量の決まり方が違う (#4148)。** 本家 2026.10.1 は、ユーザーの webhook (`userWebhookDeliver`) とシステムの webhook (`systemWebhookDeliver`) を別の queue に分け、それぞれに worker の数と同じ値の流量の上限を、設定では変えられない定数で設ける (`QueueProcessorService.ts`)。

| | 本家 | Elythia |
|---|---|---|
| ユーザーの webhook | `userWebhookDeliver` queue。worker 64、64 件/秒 | `webhook` queue の `webhook:user`。上限なし |
| システムの webhook | `systemWebhookDeliver` queue。worker 16、16 件/秒 | `webhook` queue の `webhook:system`。上限なし |
| worker の数 (プロセスごと) | 上の 64 と 16 (変えられない)。件数の上限は queue 単位なので、プロセスを増やしても 64 件/秒と 16 件/秒のまま | 2 つで合わせて 4 (`defaultQueueConcurrency`)。設定のキーは無く、`jobQueueAutoScale` を有効にしたときだけ伸縮する |
| 流量の上限の設定 | 無い (定数) | 無い (`<queue>JobPerSec` は deliver / inbox / relationship だけ) |

- **流量は、件数の上限ではなく worker の数で決まる。** 4 は、#1375 で hot な queue (inbox / deliver) を厚く、低頻度の queue を薄く配る既定にしたときの値 (それ以前の mkq の既定は 16 ÷ 6 queue で 2)。#1375 は本家の値を基準にしつつ、deliver を本家の 128 ではなく 16 に抑えた理由として「worker の数がおおむね Redis の接続の数になる」ことを挙げているが、webhook を本家の 64 にしなかった個別の理由の記録は無い。`jobQueueAutoScale` が無効 (既定) でプロセスが 1 つのとき、Elythia の流量はおおむね「4 ÷ 1 件あたりの処理時間」件/秒で、1 件あたりの時間には送り先の応答の待ちが入る (タイムアウトは本家と同じ 5 秒、#3263)。そのため、ユーザーの webhook は 1 件の平均が 62.5ms 未満、システムの webhook は 250ms 未満のときだけ本家の上限を超え、ふつうのインターネット越しの送り先では本家より流量が小さい。送り先がすべてタイムアウトすると、Elythia は 0.8 件/秒、本家 (これもプロセスが 1 つのとき) はユーザーの webhook で 12.8 件/秒 (64 ÷ 5) になる。queue を回すプロセス (役割を指定しないプロセスと `MK_ONLY_QUEUE` のプロセス。`MK_ONLY_SERVER` のプロセスは数えない) が N 個あると、Elythia の流量も閾値も N 倍になる
- **2 つの種類が同じ worker を取り合う。** 本家は別々に数えるが、Elythia では、ユーザーの webhook がたくさん積まれると、通報などのシステムの webhook が後回しになる。1 つの queue にまとめた理由の記録は見つからなかった (webhook の配送を最初に実装した時点、asynq を直接使っていた頃からこの形)

再試行は **Elythia の方が手厚い**。upstream は `attempts` を設定しないので単発試行で終わり、失敗した実体は failed job として残るだけで自動復旧しない。Elythia は指数バックオフ付きで 4 回まで再試行する (object storage の一時的な 5xx / タイムアウトは待てば回復するため)。queue 自体が使えないときは同期削除にフォールバックし、実体を取りこぼさない。

**job の data の形は Elythia 固有** (BullMQ の HASH の field の構成・job 名・opts は upstream と同じ)。#3614 より前の data は `{"type": <task type>, "body": <payload の base64>}` で、配送 (`ap:deliver`) と受信 (`ap:inbox`) の payload の中の本文 (activity) もさらに base64 なので、Redis に本文の約 1.86 倍で載っていた (2.8KB の配送で data が 5,231 バイト)。#3614 で base64 にしない形を足し、**2 段に分けて出した**。2.1.0 は**読む側だけ**で、積む job は以前の形のまま。**2.1.0 の次の版から新しい形で積む。**

- **読む側 (2.1.0 から)**: 以前の形に加えて、data の `{"type": …, "bodyJson": <payload の JSON>}` と、本文の 3 つの形 — オブジェクトの `body` (そのまま埋め込んだもの)、`bodyEscaped` (`<` などをエスケープしたオブジェクト。読むときに戻す)、文字列の `bodyText` — を読む (`internal/queue/driver/mkqdriver/payload.go`、`internal/queue/activity_body.go`)。遅延を付けて積んだ job の data には `"delayed": true` も付く (#4578)。待ち時間の集計から外すためだけの印で、知らない版は無視する
- **書く側 (2.1.0 の次の版から)**: `internal/queue/driver/job_payload_format.go` の定数 `CompactJobPayloads` が `true` なので、新しい形で積む (`false` に戻すと以前の形で積む)。payload は、オブジェクトか配列で、詰まっていて (トークンの間に空白が無い)、HTML の文字 (`<` `>` `&`、U+2028 / U+2029) を生で含まず、入れ子が 72 段以内で、正しい UTF-8 の JSON のときだけ `bodyJson` に埋め込み、それ以外は以前の base64 の形で包む。本文は、上の条件 (入れ子は 64 段以内) を満たせば `body`、生の HTML の文字を含むがエスケープすれば戻せれば `bodyEscaped`、どちらでもなく正しい UTF-8 なら `bodyText`、それ以外 (不正な UTF-8 など) は以前の base64 の `body`。`bodyEscaped` と `bodyText` は base64 より大きくなるなら使わない。data の大きさは、配送で本文の約 1.07 倍、受信で約 1.27〜1.35 倍 (署名のヘッダーを含む。HTML ばかりの本文では約 1.64 倍) になる (2.8KB の本文で測った値。#3614 の測定)
- **積むときと読むときに本文を検査し直さない (#4274)**: 配送と受信の payload は、mkq (v1.6.0 から) が `json.Marshal` を通さずに data へ継ぎ足す (`framedPayload.MarshalJobData`。書くバイト列は `json.Marshal` と同じ)。読むときは、data の `bodyJson` と、payload の本文 (`body` か `bodyEscaped` のオブジェクト) がどちらも最後の欄にあるので、引用符と括弧の対応だけを見て切り出し、それ以外の欄だけを encoding/json で読む (`driver.SplitTrailingField`)。本文は積む前に投稿ごとに 1 度検査している。途中で切れた payload や本文の後ろに別の欄が続く payload は、今までどおり encoding/json で読む (切れたものは decode の失敗になり、配送しない)。対応が取れていて文法だけが壊れた本文は、検査されずにそのまま送られる。Redis に書ける者は正しい形のジョブも積めるので、守りの範囲は変わらない。受信の本文は `NormalizeActivity` が必ず読むので、壊れていればそこで落ちる。data そのものが読めないジョブ (途中で切れたものなど) は、worker が handler に渡さずに、再試行せずに 1 回で失敗にし (何度読んでも読めないため。#4407 より前は attempts を使い切るまで再試行していた。`failedReason` は `mkqdriver: rebuild job <id>: unmarshal data: …: mkq: unrecoverable error (skip retry)`)、管理画面の一覧では、その 1 件のためにページ全体を落とさず、中身を出さずに `unreadable job data (<バイト数> bytes)` と出す (以前は mkq の一覧がページごと失敗した。中身を出さないのは、伏せる処理が payload の一番上の欄しか見ず、中の秘密の欄が出うるため)
- 読む側を先に出したのは、**書く側を有効にした版から 1 つ前の版 (2.1.0) へは戻せる**ようにするため。#3614 より前の版は新しい形を読めない
- **upstream の worker とは元から job を共有できない**。upstream の deliver の data は `{user, content, to, isSharedInbox, …}`、inbox は `{activity, signature}` で、Elythia の `{type, body}` とは別物 (#3614 の前から)。drop-in で TS 版から引き継いだ Redis に残った job は Elythia の task type を持たないので、Elythia は処理者の無い job として再試行せずに failed にする (これも #3614 の前から同じ)

**書く側を有効にした版 (2.1.0 の次の版) へ上げるときの注意 (#3614)**: **#3614 より前の版 (2.0.x 以前) から上げるときは、読む側を持つ版 (2.1.0) を経由する。** 飛ばして直接上げると、Web と配送を別ノードに分ける構成 ([deployment.md](../deployment.md#web-と配送を別ノードに分ける)。`MK_ONLY_SERVER` / `MK_ONLY_QUEUE`) や複数のプロセスで動かす構成では、更新の途中でまだ古い worker が新しい形の job を取り、下と同じく落とす。経由できないなら、全プロセスを止めてから同時に入れ替える。

書く側を有効にした版から**#3614 より前の版**へ戻すと、新しい形の job は処理されない。古い版は `bodyJson` を知らない key として無視し (job の組み立て自体は失敗しないので、管理画面の一覧は読める)、本文の無い job として扱う。2.1.0 (読む側を持つ版) へ戻すぶんには問題ない。

- 配送・受信・follow・webhook などは payload の decode に失敗して**再試行せずに failed** に入る
- **予約投稿 (`note:postScheduled`)** は予約時刻まで遅延 job として残るので、戻す前に queue を空にすることができない。古い版は予約時刻に decode に失敗して failed にし、**予約投稿は投稿されない** (下書きの行は残る)
- 同じく、**アカウント移行で 24 時間後に積む unfollow** (`EnqueueUnfollowBulkDelayed`) と、**プラグインの cron の次の 1 回** (template は古い版が起動時に登録し直すが、すでに作られた次の 1 回は新しい形のまま残る) も、戻す前に空にできない
- **アカウント削除 (`maintenance:deleteAccount`)** は、利用者は DB の上では削除済みになるが、消去の処理が failed に入る
- **プラグインが登録した job** は、ハンドラに空の payload が渡る。どうなるかはプラグイン次第
- `objectStorage` の job は decode の失敗をログに出して**成功で終わる** (S3 の実体が消されずに残る)
- payload を持たない job (本体の cron など) は影響を受けない
- 戻すなら、#3614 より前の版ではなく読む側を持つ版 (2.1.0) へ戻す。どうしても前の版へ戻すときは、戻した後に failed に入った job を、新しい版に上げ直してから管理画面で再実行する (`objectStorage` の分は取り戻せない)

**管理画面のタブはこの構成に合わせて fork 側で書き換えている** (`misskey-js` の `queueTypes`、`2026.7.0-mk.8`)。upstream のタブは API 応答ではなくこの定数から生成されるため、書き換えないと Elythia に存在しないタブが常時ゼロ表示になり、実在する `push` / `export` / `webhook` / `maintenance` / `objectStorage` が画面から見えなくなる (#2323)。**Elythia の queue を増減したら fork の `queueTypes` も合わせること。**

**プラグイン専用の `plugin:<名前>` キュー (#2818) は意図的にこの規則の外**。名前が構成で変わるので静的な定数には載せられず、**タブとしては出ない**。概要タブのカード (`admin/queue/queues` = 実際に worker が見ているキュー) から辿る。一時停止・再開は API 側が接頭辞で受け付けるので動く。
