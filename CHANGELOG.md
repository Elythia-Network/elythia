# Changelog

記法は Misskey 本家の `CHANGELOG.md` に準拠する (`General` / `Client` / `Server` の区分、`Feat` / `Enhance` / `Fix` の接頭辞)。
本家の新バージョンを取り込んだ分は「Misskey 202X.Y.Z を取り込み」の 1 行にまとめ、以降は Elythia 独自の変更のみを記載する。
`Client` は Elythia が同梱するフロントエンド (2.0.0 からは本体の `frontend/`、それより前は `third_party/misskey` fork) の変更を指す。
1.5.0 までは mk-go という名前で出していた。

## 2.4.0

### Note

- **Misskey 2026.11.1 と 2026.12.0 を取り込み。** 取り込んだことで変わるものは次のとおり
  - 受けた Follow の id を残し、リモートのフォロワーを外すときの Reject で同じ Follow を参照するようにした (`000148`)。この版より前に受けたフォローは id を持たないので、これまでどおり id の無い Follow を包む
  - 利用者の名前・自己紹介・補足情報に使った絵文字の名前の一覧を、128 件に切り詰めた (`000196`。切り捨てた名前は戻らない)
- **ロールと基本のポリシーの `uploadableFileTypes` を空の一覧にしていると、モデレーター以外はどの種類のファイルも上げられなくなった (本家と同じ)。** 以前は空の一覧を既定の許可に戻していた。データの書き出しと、プラグインが管理するアカウントのアバターの取り込みも止まる。上げる前に管理画面の「ロール」で欄が空になっていないかを見ること (`docs/deployment.md`)
- **ノートを編集できるようにした (Elythia 独自)。** ロールのポリシー `canEditNote` の既定は true で、上げるとすべての利用者が自分のノートを編集できる。止めたいなら、上げる前に基本のポリシーで false にする。編集は連合先へ `Update(Note)` で配り、stream の `noteUpdated` は type `edited` で流す (本家の beta の `updated` とは名前と本文を変えた)
- **UDS 構成の同梱の nginx の設定 (`deploy/uds/nginx/mkgo.conf`) のアクセスログに、`cf_ip` を足した。** 設定は単一のファイルの bind mount なので、reload や restart では古い中身のまま。`make uds-update` の後に `docker compose -f compose.uds.yaml up -d --force-recreate --no-deps nginx` で作り直す
- **外向きの通信の設定を足した (いずれも任意で、書かなければ以前と同じ)。** フォワードプロキシを複数並べる `proxies` と、Cloudflare Workers の中継 `workersRelay`。置き方は `docs/deployment.md` と `tools/workers-relay`
- **ログの設定を足した。** レベルと形式、パッケージごとの閾値 (`logging.domains`)、アクセスログの status の分類を変えられる。起動のときに、効いていない `MK_` の環境変数と設定を警告するようになった
- **PostgreSQL の JIT を、Elythia の接続では切るようにした。** DB の設定は変えない
- **データを読めないジョブは、再試行せずに 1 回で failed に入るようになった (mkq v1.8.0)。** failed の理由の末尾に `mkq: unrecoverable error (skip retry)` が付く
- **CherryPick の DB から移す手順を足した (`elythia cherrypick check` / `convert` / `cleanup`)。** CherryPick の DB で要対応が残っていると、`migrate up` が止まる。手順は `docs/migration-from-cherrypick.md`
- **ソースからビルドしているなら、Go を 1.27.5 に上げ、`make plugins` で `go.work` を作り直すこと**
- **migration が 51 本ある (`000148`〜`000198`)。** 索引の作り直しと、ハッシュタグの利用者の一覧を別の表 `hashtag_user` へ移すもの (`000192`) を含む。2.3.0 へ戻すときは、2.4.0 のまま `elythia migrate -direction down -steps 51 -track core` で `000147` まで戻してから切り替える。`000149` / `000152` / `000196` / `000197` の down は何もせず、`000148` / `000151` / `000192` / `000193` / `000194` / `000195` / `000198` の down はデータを失う (`-- data loss:`)

### General

- Feat: Misskey 2026.11.1 を取り込み
- Feat: Misskey 2026.12.0 を取り込み
- Feat: ノートを編集できるようにした (Elythia 独自)
- Feat: 連合の失敗を記録し、コントロールパネルから相手ごとに見られるようにした (Elythia 独自)
- Feat: 外向きの通信を、複数のフォワードプロキシと Cloudflare Workers の中継に分けられるようにした (Elythia 独自)
- Feat: CherryPick の DB から移せるようにした
- Enhance: DB の索引とタイムラインの引き方を見直し、使わない索引を落とした
- Enhance: Go を 1.27.5 に、mkq を v1.8.0 に上げた
- Fix: 退会したローカルの利用者のノート・ページ・ギャラリーの投稿を、モデレーター以外に見せないようにした
- Fix: 監査と本家の修正で見つかったセキュリティ上の問題を修正 (連合の署名、外から来る HTML と RSS、ドライブ、ページ、チャット、ストリーミング)

### Client

- Feat: ノートを画面から編集できるようにした
- Feat: コントロールパネルに「連合のエラー」の画面を足し、利用者とサーバーの画面から開けるようにした
- Feat: 管理画面に外向きの通信のページを足した
- Feat: 管理画面で、受信を止める IP を設定できるようにした
- Feat: 管理画面に、アクセストークンの棚卸しを足した
- Feat: 管理画面のリレーの一覧に、受信の記録と止まったリレーの警告を出すようにした
- Feat: 連合の配送のタブに、activity の種別ごとの配送の表を足した
- Feat: ジョブキューの画面に、定期処理の表を足した
- Feat: 管理画面の利用者のページに、調査用の投稿のタブを足した
- Feat: サーバープラグインが、ノートのヘッダーのバッジ、投稿フォームの表示、通報のカードの枠を出せるようにした
- Enhance: 起動の HTML でアイコンの CSS を先読みするようにした
- Enhance: バブルゲームの対戦で、攻撃の量を減らした
- Fix: 本番向けのビルドで、Service Worker が開発用の動きのまま配られていた問題を修正
- Fix: Elythia の語を変えても、Service Worker が古い語を使い続ける問題を修正
- Fix: サーバープラグインの画面のアイコンが、ビルドで間引かれて出ない問題を修正

### Server

- Feat: `notes/update` とロールのポリシー `canEditNote` を足した (Elythia 独自)
- Feat: 連合の失敗の記録を読む `admin/federation/errors` と `admin/federation/errors/summary` を足した (Elythia 独自)
- Feat: 外向きの要求を経路と用途ごとに数え、管理 API と `/metrics` に出すようにした
- Feat: 指定した IP からの受信を止められるようにし、配送元の IP を記録するようにした
- Feat: リレーごとの受信を数え、止まったリレーを self-check と管理 API で見られるようにした
- Feat: 配送の結果を、activity の種別ごとに数えるようにした
- Feat: 定期処理が最後に走った日時を、self-check と管理 API で見られるようにした
- Feat: アプリごとのトークンの数と、管理の権限を持つトークンの一覧を返す管理 API を足した
- Feat: モデレーターが、ブロックされていても利用者の公開・ホームの投稿を調べられるようにした (`admin/show-user-notes`)
- Feat: `admin/show-user` で、退会したかを返すようにした
- Feat: 鍵アカウントでも、新しいアカウントからのフォローリクエストを通知しないようにできるようにした
- Feat: ログのレベルと形式、パッケージごとの閾値、アクセスログの分類を設定で変えられるようにした
- Feat: 効いていない `MK_` の環境変数と設定を、起動のときのログと self-check・doctor で警告するようにした
- Feat: サーバープラグインが、通報の作成と解決をイベントとして受け取れるようにした
- Feat: プラグイン向けに、JSON の値を 1 つだけ受け付ける `BindStrict` と、呼んだプラグインの名前を確かめる仕組みを足した
- Feat: 同梱の nginx のアクセスログに、Cloudflare の後ろでの送信元の IP を残すようにした
- Enhance: ホームとリストのタイムラインの引き方を変え、使わない索引と重なっている索引を落とした
- Enhance: ハッシュタグを使った利用者の一覧を別の表へ移し、タグの書き込みを軽くした
- Enhance: Elythia の接続で、PostgreSQL の JIT を切った
- Enhance: 通知の一覧、既読、リモートの利用者の取り直し、受信の受付、メディアプロキシの無駄な問い合わせを減らした
- Enhance: 同じキューの worker 同士で、ジョブを待つ接続を共有するようにした
- Enhance: 2.2.0 と 2.3.0 が起動のたびに 15 分間計算していた、使われない形の再投函の鍵を計算しないようにした
- Enhance: 消した利用者の、利用者別のチャートの行を毎日の掃除で消すようにした
- Enhance: リモートの画像を取れなかったとき、ホストと種類をログに残すようにした
- Fix: データを読めないジョブを、再試行の回数を使い切るまで失敗させていた問題を修正
- Fix: 退会で `canPurgeAccount` が false のとき、ノート・ページ・ドライブを消していた問題を修正
- Fix: アプリのアクセストークンの最終使用日時が、記録されていなかった問題を修正
- Fix: アカウントの移行で、移行先を取り直さずに照合していた問題を修正
- Fix: リレーの Announce が、既に知っている投稿を流し直していた問題を修正
- Fix: 送り手から見えないローカルのノートへの返信を、取り込んでいた問題を修正
- Fix: `ap/show` と `ap/get` が、他のホストの URL をローカルのオブジェクトとして引いていた問題を修正
- Fix: チャンネルの未読の行を書き続け、`hasUnreadChannel` が false に戻らなかった問題を修正 (本家と同じく常に false)
- Fix: チャンネルのピン留めに、件数の上限が無く重複も受け付けていた問題を修正
- Fix: 受信の再投函の記録が、再試行の待ちより先に消えていた問題を修正
- Fix: Redis が購読の確認に応答しなくなった直後、後の購読も上限まで待つことがあった問題を修正
- Fix: 外向きの通信の件数で、HTTP/2 で使い回した接続の要求が「経路なし」に数えられていた問題を修正

## 2.3.0

### Note

- **UDS 構成の同梱の nginx を 1.30 に上げた。** `compose.uds.yaml` は gitignore されていて自動では入らないので、nginx の `image:` の行を `compose.uds.yaml.example` と同じに手で直すこと。`make uds-update` の前に直しておけば、その中で nginx も作り直される
- **alpine の image で base のパッケージを上げるようにした。** `deploy/postgres-bigm` の image が変わるので、更新で PostgreSQL のコンテナが一度作り直され、DB が短く止まる
- **ローカルのドライブのファイルを、管理画面からオブジェクトストレージへ移せるようにした (Elythia 独自)。** ローカルを消す (`purge-local`) と取り戻せない。消した後にオブジェクトストレージの設定を変えると、移したファイルが 404 になる。手順と注意は `docs/deployment.md`
- **待機中の worker がジョブを待つ間隔 (`queueIdlePollSeconds`) の既定を 120 秒にした。** mkq を v1.5.3 に、go-redis を上げたので、Redis への接続が最大で約 70 本増えうる
- **サーバープラグインがノートの配送先を絞れるようにした (`plugin.Definition.NoteDelivery`)。** `plugin.APIVersion` は 1 のまま。frontend の `PluginHost.postForm` に `registerNoteOption` が増えたので、`PluginHost` を手で組み立てているプラグインは足すこと
- **echo を v5 に上げた。** API の応答とプラグインの公開面は変えていない。ソースからビルドしているなら `make plugins` で `go.work` を作り直すこと
- **本家と違う挙動**: `/flush` を別のサイトから開くと、消さずに確かめるページを出す。`/api/clear-browser-cache` は別のサイトからの要求に `Clear-Site-Data` を付けない。リバーシの始まる前の変更を 1 分に 300 回までにした (`reversi/ready` は 429 を返しうる)
- **複数のプロセスで動かしているなら、全プロセスを同時に入れ替えること。** 受信の重複の検知の印を、前の版は処理済みと読む
- **migration が 4 本ある (`000144`〜`000147`)。** 2.2.0 へ戻すときは `elythia migrate -direction down -steps 4 -track core` を流してから切り替える (移行の記録が消える)

### General

- Feat: ローカルに置いたドライブのファイルを、オブジェクトストレージへ移せるようにした (Elythia 独自)
- Feat: サーバープラグインが、ノートの配送先のサーバーを絞れるようにした (Elythia 独自)
- Feat: プラグインから、センシティブなメディアを本体と同じ規則で隠して表示できるようにした
- Enhance: Web のフレームワークの echo を v5 に上げた
- Enhance: ジョブキューの空振りと、ジョブを積む・処理する側の無駄を減らした (mkq v1.5.3)
- Fix: 同梱の UDS 構成の nginx を 1.30 に上げ、alpine の image で base のパッケージを上げるようにした

### Client

- Feat: 管理画面のオブジェクトストレージの設定から、ローカルのファイルの移行を操作できるようにした
- Feat: 投稿フォームから、サーバープラグインへノートごとの指定を送れるようにした
- Feat: 「公開範囲を記憶する」がオンなら、プラグインの指定も次に開いたフォームで使うようにした
- Fix: ログイントークンを再生成すると、設定の自動バックアップを有効にしている端末が読み込み中のまま止まる問題を修正
- Fix: 複数のアカウントを登録した端末で、別のアカウントのトークンも無効だと「トークンが無効です」から抜けられない問題を修正
- Fix: 再認証のダイアログを×で閉じると、DB のバックアップの画面を操作できなくなる問題を修正

### Server

- Feat: 端末の保存データを消す回復のページ `/flush` を足した
- Feat: `/api/meta` に、ノートの配送先を絞るプラグインの名前 `noteDeliveryPlugins` を足した (Elythia 独自)
- Enhance: 待機中の worker がジョブを待つ間隔の既定を 120 秒にした
- Enhance: リアクションとノートの削除の配送を、API の応答を待たせずに積むようにした
- Enhance: ノートの削除で、リモートのフォロワーのホームタイムラインまで掃除しないようにした
- Enhance: Web Push の購読や Webhook の無い利用者には、通知や Webhook の本文を組み立てないようにした
- Enhance: 1 つの activity の配送先を並べて積み、配送 1 件の中の重複した計算と問い合わせを減らした
- Enhance: 落ちたホスト宛てに保留したジョブを、ブレーカーが長く開いている間は起こさないようにした
- Enhance: メンションや返信の相手に、shared inbox で送ったホストへ重ねて送らないようにした (本家と同じ)
- Enhance: キューの統計の読み出しで、Redis への往復を減らした
- Fix: キューの統計の「直近に処理した数」が、30 件を処理した後は 0 のままになる問題を修正
- Fix: 認証の途中で DB が一時的に失敗すると、エラーにならずに匿名として処理される問題を修正
- Fix: 削除したアカウントのトークンに、`AUTHENTICATION_FAILED` ではなく `CREDENTIAL_REQUIRED` を返していた問題を修正
- Fix: 連合の判定で、IPv6 の zone ID の付いたホストを別のホストとして扱っていた問題を修正
- Fix: `ap/show` の連合の判定で、許可の一覧が同じホスト名の別のポートにも当たっていた問題を修正
- Fix: 登録の申請の処理の警告が、ログに出ていなかった問題を修正
- Fix: アカウントの削除で、ドライブのファイルの実体が残っていた問題を修正
- Fix: 監査で見つかったセキュリティ上の問題を修正 (連合、HTTP の配信、ドライブ、受信、リバーシ)

## 2.2.0

### Note

- **Misskey 2026.11.0 を取り込み。** 取り込んだことで変わるものは次のとおり
  - Web Push の送り先が 404 を返したら、410 と同じく購読を消すようにした (本家と同じ)
  - ジョブキューの同時実行数 (`deliverJobConcurrency` / `inboxJobConcurrency` / `relationshipJobConcurrency`) に負の値を書いていると、起動しなくなった。0 はこれまでどおり既定の数として受ける (本家は 0 も止める)
  - ローカルタイムラインのストリーミングを `withReplies: false` で購読すると、他人への返信が流れなくなった (未ログインの閲覧者にも効く。本家と同じ)
  - 引用を付けたリモートのノート (Mastodon など) の本文の先頭の「RE: <URL>」を除いて保存するようにした。引用を付けられなかったとき (引用先がフォロワー限定など) は残す
  - `i/2fa/register` の応答から本家は `qr` を消したが、Elythia は返し続ける (REST API は追加だけの方針)。`/api.json` には載らない
  - ソースから frontend をビルドするなら、Node を本家の最低版の 26.13.1 以上にすること (`frontend/.node-version`)
- **配送・受信などのジョブを、新しい形 (本文を二重に base64 にしない) で積むようにした。** 2.1.0 で読む側だけを入れておいた形を、この版から書く側でも使う
  - **2.0.x 以前から上げるときは、2.1.0 を経由すること。** 経由せずに上げると、Web と配送を別のノードに分ける構成 (`MK_ONLY_SERVER` / `MK_ONLY_QUEUE`) や複数のプロセスで動かす構成では、入れ替えの途中で古い worker が新しい形のジョブを取り、処理できずに落とす。経由できないなら、全プロセスを止めてから同時に入れ替えること
  - **この版から 2.1.0 より前の版 (2.0.x 以前) へ戻すと、新しい形で積まれたジョブは種類を問わず処理されない。** 配送・受信だけでなく、follow・webhook なども再試行されずに failed に入る。予約投稿は予約時刻まで queue に残るので戻す前に空にできず、**予約投稿は投稿されない** (下書きの行は残る)。アカウント移行で 24 時間後に積む unfollow とプラグインの cron の次の 1 回も同じく残る。アカウント削除は DB の上では削除済みになるが消去の処理が failed に入り、プラグインが登録したジョブにはハンドラへ空の payload が渡る。`objectStorage` のジョブは成功で終わるが S3 の実体が消されずに残る (取り戻せない)
  - 戻すなら 2.1.0 へ戻すこと。2.1.0 は新しい形を読める。どうしても 2.0.x 以前へ戻したときは、戻した後に failed に入ったジョブを、新しい版に上げ直してから管理画面で再実行する (`docs/divergence/config.md` の §4-3)
- **2.1.0 で既定で有効にした、引数の検証の結果を数えてログに出す計測を消した。** 設定の `disableParamShadow` / `paramShadowLogSeconds` と、環境変数の `MK_DISABLEPARAMSHADOW` / `MK_PARAMSHADOWLOGSECONDS` も消した (2.1.0 の Note で「計測をまとめた後に消す」と書いたもの)。設定ファイルに残っていても、知らないキーとして読み飛ばして起動する。宣言から外れる値を `400 INVALID_PARAM` で拒否する検証はそのまま
- **API の挙動の変更 (いずれも本家に揃えたもの)**
  - `/api` への POST で、`application/json`・`text/plain`・`multipart/form-data` 以外の Content-Type (`application/x-www-form-urlencoded` など) を `415` で拒否するようにした。GET の query は、宣言と大文字小文字まで一致するキーだけを読む (`?Limit=` は `limit` として読まない)
  - `sinceDate` / `untilDate` の `0` を指定なしとして扱う。本家が ID と日付のカーソルをまとめて扱うエンドポイントでは、`sinceId` / `untilId` があれば日付のカーソルを無視する (`sinceId` と `untilDate` を一緒に送ったときの結果が変わる)
  - `users/followers`・`users/following`・`users/get-frequently-replied-users` の `NO_SUCH_USER` を 404 から 400 にした
  - 新規登録 (`admin/accounts/create` を含む) で、ユーザー名の前後の空白を削らずに `INVALID_USERNAME` にする
  - `chat/messages/create-to-user` は `toRoomId` を読まない (以前は付けるとルームへ投稿していた)。`reversi/cancel-match` を `userId` 無しで呼ぶと、待機列から外すだけで、受けた招待は取り消さない
  - DB が断る入力 (長すぎる文字列、範囲を超える数や日時など) で 500 を返していたエンドポイントは、`400 INVALID_PARAM` を返す (本家は 500 のまま)
  - `pages/update` と `flash/update` は、本家と同じく本文の無い 204 を返す
  - GET のルートが HEAD にも応える (以前は 405)。**プラグインが `r.GET` で登録したルートも HEAD で最後まで動く** (本文は捨てる) ので、状態を変える処理を GET に置いているプラグインは POST に移すこと
  - Elythia 独自の API が返す日時を、本家と同じミリ秒・UTC (`Z`) の書式にした。`following/silent/list` の時刻の分からない `createdAt` は空文字でなく `null` で返す。独自のクライアントで日時を読んでいれば確かめること
- **利用者から見える挙動の変更**
  - アバターを設定していない利用者の `avatarUrl` を、本家と同じ絶対 URL の identicon (`<url>/identicon/<username>@<host>`) にした。種の文字列が変わるので、アバターの無いローカルの利用者の identicon の絵が変わる
  - リモートの利用者の `isCat` と `discoverable` を取り込むようにした。リモートの猫が猫として表示され、`discoverable: false` の人は「みつける」に出なくなる。既存のリモートの利用者は、次に取り直したときに反映される
  - チャンネルの「利用者数」(`usersCount`) を、フォローの数でなく本家と同じく「そのチャンネルに投稿した人の数」で数えるようにした。既存の値は以前の数え方のまま残るので、揃えるなら `elythia backfill channel-users-count` を流す (`-dry-run` で書き込まずに確かめられる)
  - リモートの投稿にも、投稿者のロールの「パブリック投稿の許可」(`canPublicNote`) が無いときに公開範囲を「ホーム」へ落とす処理を掛けるようにした (本家と同じ)
  - 署名付きで取りに来たリモートの人が見てよい投稿なら、フォロワー限定・指名の投稿も返すようにした (Elythia 独自)。見せないときは 404
  - リモートの利用者の投稿数 (`notesCount`) を、投稿を取り込むたびに数えるようにした (本家と同じく、取り込んだ投稿の数で、元のサーバーの総数ではない)。この版より前に取り込んだ分は数えていないので、揃えるなら下の `elythia fsck -fix` を流す
  - モデレーターでない人には、`roles/users` が凍結中の利用者とローカルの削除済みの利用者を返さず、`roles/list` / `roles/show` の `usersCount` もその人数にした (本家は全員を返す。`docs/divergence/api.md`)
- **運営者の設定や手順に影響するもの**
  - **サーバープラグインのジョブ名の規則を、登録の時点で検査するようにした (破壊的変更)。** `plugin.Jobs` の `Handle` / `Schedule` に `^[A-Za-z0-9][A-Za-z0-9_-]*$` に合わない名前 (`daily.sync` など) や `_` で始まる予約名を渡すか、同じ名前を 2 回 `Handle` に渡すと、プラグインの設定の失敗として起動が失敗する。以前は積むときだけ失敗していた。自作のプラグインがあれば、上げる前にジョブ名を確かめること
  - **ロールの `rateLimitFactor` が 0 以下の利用者には、利用者ごとのレート制限を掛けなくなった (本家と同じ)。** これまでは 0 以下を 1 として扱っていた。認証済みの利用者にも掛ける IP ごとの制限は残る。基本ロールの `rateLimitFactor` の小数 (0.5 など) も、整数に切り捨てずにそのまま効く。0 や 1 未満の小数を入れているロールがあれば見直すこと
  - `redisForPubsub` のユーザーに Redis の ACL を設定しているなら、チャネルを接頭辞の単位で許すこと (`&stream:*` と `&internal:*`、または `allchannels`)。購読者のいるチャネルだけをチャネルごとに `SUBSCRIBE` するようにしたので、一部だけを許す設定では受信が遅れる (`docs/configuration.md`)
  - 本家と違い、`deliverJobPerSec` / `inboxJobPerSec` / `relationshipJobPerSec` を書かなければキューの流量の上限を設けない (以前からの挙動で、`docs/divergence/config.md` に記録した)。本家から移って本家と同じ流量にしたいなら、本家の既定値 (128 / 32 / 64) を設定ファイルに書くこと
  - `elythia fsck` の数え方を本家に合わせた。`user.notesCount` と `note.renoteCount` は、記録が実件数より小さいときだけを報告し、`-fix` で下げない (2.1.0 の `fsck -fix` は、投稿を消したことのある人の `notesCount` を下げていた)。種類ごとのずれの総数を出し、`-fix` が集める上限 (既定 1000 件) を超えて残りがあれば、その件数を出して終了コード 1 を返す。残りが無くなるまで繰り返すこと
  - `pg_stat_statements` を、PostgreSQL の `shared_preload_libraries` に足して再起動するだけで使えるようにした。読み込まれていれば Elythia が DB に繋ぐときに拡張を作る (DB の利用者が superuser でなければ、作る SQL を警告に出す)。`elythia doctor` が読み込みと拡張の食い違いを警告し、DB のバックアップには拡張を入れない。手順は `docs/deployment.md` の「pg_stat_statements」
  - バックアップの image と `deploy/postgres-bigm` の base image を PostgreSQL 18.7 にした。バックアップの image は DB のサーバーと同じか新しい版にすること。古いと、確かめる処理や戻す処理で dump を戻せないことがある (`docs/backup.md`)
  - UDS 構成の同梱の nginx で Elythia への接続を使い回し、同梱の valkey で使わない RDB の定期的な書き出しを止めた。**どちらも設定ファイルを起動時にだけ読み、`make uds-update` は nginx と valkey を作り直さないので、反映するには nginx と valkey を作り直すこと** (`docs/docker-uds.md`)。逆プロキシの例 (`docs/deployment.md`) も接続を使い回す形に直した。自前の nginx を置いているなら見直すとよい
  - UDS 構成の `mkgo` の image の base を、サポートの終わった Alpine 3.21 から 3.24 にした
  - Go を 1.27.4 に上げた。ソースからビルドしてプラグインを置いているなら、`make plugins` で `go.work` を作り直すこと
- **マイグレーションが 5 本ある (`000139`〜`000143`)**
  - `000139` は、どの drive file も指していない `page.eyeCatchingImageId` と空文字を NULL にしてから、本家と同じ外部キー (`ON DELETE SET NULL`) を張る。TS 版から引き継いだ DB で古い `ON DELETE CASCADE` の制約が残っていれば張り直す。down は外部キーを外すだけで、NULL にした値は戻らない (表示には使われていなかった値)
  - `000140` は `note` に、`000141` は `following` に、`000142` は `drive_file` に、`CREATE INDEX CONCURRENTLY` で index を足す。終わるまでサーバーは起動しない。作る時間は行数しだい (`docs/deployment.md` の「大きな表に index を足す migration」)。`000142` は本家と同じ index で、TS 版から移した DB には元からあるので何もしない
  - `000143` は meta の `proxyRemoteFiles` / `signToActivityPubGet` / `allowExternalApRedirect` の列の既定値を `true` にする (本家と同じ)。既存の行の値は変えない。down は何もしない
  - **2.1.0 へ戻すときは**、2.2.0 のまま `elythia migrate -direction down -steps 5 -track core` で `000138` まで戻してから切り替える

### General

- Feat: Misskey 2026.11.0 を取り込み
- Feat: プラグインから標準のメディアビューア・URL プレビュー・貼り付けの処理を使えるようにした
- Feat: サーバープラグインがリバーシの通知を受け取れるようにした
- Enhance: Elythia で足した locale の語を `frontend/locales-elythia/` に分けた
- Enhance: 同梱の UDS 構成の nginx と valkey の設定を見直した
- Fix: 依存の既知の脆弱性に対応した (Go 1.27.4、`echo/v4` 4.16.3、`brotli` 1.2.7、`compress` 1.20.2、frontend の `fastify` / `fast-uri`)

### Client

- Enhance: タイムラインと通知の一覧を軽くした
- Enhance: 画像とアバターのぼかし表示を軽くした
- Enhance: 起動画面と入口の画面の表示を速くした
- Enhance: 埋め込みページの表示を速くした
- Enhance: アイコンだけのボタンなどに読み上げ用の名前を付けた
- Enhance: ドライブの編集モードに、選んでいる件数と「選択を解除」を出すようにした
- Fix: ユーザーのアイコンが拡大されて表示される問題を修正
- Fix: 登録フォームで、無効なユーザー名を入れた後に確認が止まる問題を修正
- Fix: 相手を指定したリバーシの招待が受けられても、招待した人の画面が進まない問題を修正
- Fix: 管理画面のカスタム絵文字の一覧で、変更した行とエラーの行に色が付かない問題を修正
- Fix: 「キャッシュを消す」でブラウザのキャッシュが消えない問題を修正
- Fix: 同梱の trustlevel プラグインの管理画面で、読み込みの失敗がエラーの見た目にならない問題を修正
- Fix: Elythia で足した画面の文言が、UI の言語と違う言語で出ていた問題を修正
- Fix: ドライブの編集モードで、移動・削除したファイルが選択に残る問題を修正
- Fix: ライトボックスで再生できないメディアを開くと、読み込み中のまま止まる問題を修正
- Fix: モデレーションのログの絞り込みが効かない問題を修正
- Fix: 一覧の条件を続けて変えると、前の条件の結果が混ざることがある問題を修正
- Fix: 承認制の登録が無効なサーバーで、登録の申請の画面がエラーになる問題を修正
- Fix: コントロールパネルの「ActivityPub の取得に署名する」を、効かないので操作できないようにした

### Server

- Feat: 見てよいリモートの利用者に、フォロワー限定・指名の投稿を返すようにした (Elythia 独自)
- Feat: `ap/show` と受信したリノートで、取れなかったフォロワー限定の投稿をローカルの利用者の鍵で取り直すようにした
- Feat: リバーシの対局の操作を REST でも受けるようにした (Elythia 独自)
- Feat: `pg_stat_statements` の拡張を自動で作るようにした
- Feat: チャンネルの利用者数を数え直す `elythia backfill channel-users-count` を足した
- Enhance: 配送・受信などのジョブを小さい形で積むようにした
- Enhance: Elythia 独自の API の宣言を `/api.json` に載せた
- Enhance: 性能を改善した
- Enhance: お知らせの自動アーカイブと引用の承認の依頼の送り直しを、遅延ジョブにした
- Enhance: `elythia fsck` の数え方を本家に揃えた
- Enhance: GET のルートが HEAD にも応えるようにした
- Enhance: DB が断る入力で 500 を返していたエンドポイントを、400 にした
- Enhance: 引数の検証の結果を数えるだけの計測と、その設定を消した
- Fix: 投票した本人にも、アンケートを未投票で返していた問題を修正
- Fix: `meUpdated` で管理者・モデレーターのメニューからコントロールパネルが消えることがある問題を修正
- Fix: 引越し元を設定した直後の応答で、`alsoKnownAs` / `movedTo` が解決されていない問題を修正
- Fix: 「常にセンシティブにする」「自動でセンシティブにする」がアップロードに効かない問題を修正
- Fix: 受け取らない設定にした通知の一部が届いていた問題を修正
- Fix: TS 版から移したサーバーで、休眠していた利用者が戻ってもホームタイムラインが流れない問題を修正
- Fix: リモートの利用者の `isCat` と `discoverable` を取り込んでいなかった問題を修正
- Fix: ロールのメンバー一覧と人数に、削除済みの利用者が出ていた問題を修正
- Fix: リモートの利用者をアカウント削除すると、凍結を解除できなくなる問題を修正
- Fix: ロールの `rateLimitFactor` の 0 と小数が効かない問題を修正
- Fix: アバターの無い利用者の `avatarUrl` が、本家と違う相対 URL になっていた問題を修正
- Fix: HTML に埋め込むインスタンス情報に、有効な広告が入っていない問題を修正
- Fix: いくつかのエンドポイントの応答の形・status・エラーを本家に揃えた
- Fix: Elythia 独自の API が返す日時の書式を、本家に揃えた
- Fix: DB のバックアップで、PostgreSQL のマイナー版の違いで戻せなかった世代を欠陥として記録していた問題を修正
- Fix: フォローの処理の途中で失敗すると、フォローの状態とカウントが食い違う問題を修正
- Fix: リモートの投稿を取り込んでも、投稿者の投稿数が増えない問題を修正
- Fix: `elythia fsck -fix` が正しい投稿数・リノート数を書き換えていた問題を修正
- Fix: チャンネルの利用者数を、投稿した人の数で数えるようにした (本家と同じ)
- Fix: 曜日を指定した広告が、他の曜日にも出ていた問題を修正
- Fix: リバーシの招待と連合の対局が、取り消しや掃除で食い違う問題を修正
- Fix: ローカル専用アカウントがリモートの人のいるチャットルームに入ると、配送が止まる問題を修正
- Fix: 管理画面でロールの色とアイコンを消せない問題と、条件とポリシーを保存できないことがある問題を修正
- Fix: `/api/clear-browser-cache` が 404 になっていた問題を修正
- Fix: 翻訳で、地域付きの言語をそのまま DeepL へ送っていた問題を修正
- Fix: 未読のお知らせに、出すべきでないお知らせが含まれていた問題を修正
- Fix: チャットルームとドライブのフォルダの名前を空にしたときの扱いを修正
- Fix: `federation/users` の並び順を修正
- Fix: リモートの投稿の本文の前後の空白を、本家と同じく削るようにした
- Fix: Page のアイキャッチ画像に、本家と同じ外部キーを張った
- Fix: API の引数の扱いと応答・エラーを、さらに本家に揃えた
- Fix: 監査と fuzz で見つかったセキュリティ上の問題を修正 (連合の受信、ドライブ、メディアプロキシ、URL のプレビュー、API の入力の検証)

## 2.1.0

### Note

- **Misskey 2026.10.1 に追従した。** 本家のセキュリティ修正のうち Elythia に残っていたものも同じ形で直してある
- **API の引数を本家の `paramDef` で検証するようにした。** `reset-db` を除く全エンドポイントで、宣言から外れる値を本家と同じ `400 INVALID_PARAM` (`info` 付き) で拒否する。Elythia 独自のエンドポイントと、本家のエンドポイントに足した独自の引数も、本家と同じ形の宣言で検証する。以前は型の違う値を無視したり丸めたりしていたので、独自のクライアントや bot が型の違う値を送っていると 400 になる
  - 以前に範囲外の値を保存していたサーバーでは、`admin/update-meta` の保存が、その値を直すまで 400 になる (`relayOrphanUserGraceDays` は 7〜3650、`ephemeralRelayNoteTtlMinutes` は 1〜525600 など)。`i/update` も、保存済みの値が宣言から外れていると保存が 400 になりうる
  - MiAuth の URL の `permission` に重複を含める外部アプリは、承認で失敗する (本家と同じ)
  - 検証の結果を応答を変えずに数えてログに出す計測を、既定で有効にした。止めるには `disableParamShadow: true`、要約の間隔は `paramShadowLogSeconds` (既定 600 秒)。この 2 つの設定は計測をまとめた後に消す予定
- **利用者から見える挙動の変更**
  - ハードミュート・ワードミュートの判定を本家に揃えた。純粋なリノートはリノート元で判定し、返信先と引用先も見る。語の大文字と小文字を区別する (区別せずに隠すなら `/foo/i` の形で登録する)。`/.../` の形でない文字列の要素は `000133` で `"foo"` → `["foo"]` に書き換える (down では戻らない)
  - JavaScript と Go で結果が変わりうる構文を含むハードミュートの正規表現は、サーバーでは判定せず画面の側だけで判定する。自分でハードミュートを判定しないクライアントでは、その規則で隠れなくなる
  - リモートの利用者へのフォローは、相手の Accept が届くまで申請中になる (本家と同じ)
  - 鍵アカウントを外したとき、たまっていたフォローリクエストを承認する (本家と同じ)
  - Page の公開範囲を公開 / 非公開の 2 値にした。`000121` が `page_visibility_enum` を作り替え、TS 版から引き継いだ `followers` / `specified` の Page は非公開 (作者だけ) になる
  - nodeinfo と `/api/stats` の利用者数から、システムアカウント・プラグインが管理するアカウント・削除済みの利用者を外した。サーバーの一覧サイトなどに出る利用者数が減る
- **運営者の設定や手順に影響するもの**
  - **`elythia migrate` の `-direction down` と `-direction up -steps N` に `-track core|local` が必須になった (破壊的変更)。** 付けないと DB に触れずに終了コード 2 で止まる。down や `-steps` を使う手順やスクリプトは書き換えること。`make migrate-down` は `-track core` を付けて呼ぶ。dirty になった管理表を戻す `-force <番号> -track core|local` も足した (`docs/deployment.md`)
  - **`proxy` / `proxySmtp` に使えない scheme (`socks4` など) を書いていると起動しなくなった**
  - **起動の途中で失敗したら (listen できないなど)、終了コード 1 で終わるようになった。** これまではログを出して待ち続けていた。同じホストで同じ設定ファイルのまま複数のプロセスを動かしているなら、上げる前に `MK_PORT` / `MK_SOCKET` と `MK_PIDFILE` をプロセスごとに分けること。コンテナごとに network が分かれる通常の compose 構成は影響しない
  - DB への接続の確立を、既定で 10 秒で打ち切るようにした (本家は待ち続ける)。`db.extra.connectionTimeoutMillis` で変えられ、`0` で以前と同じく待ち続ける
  - ロールの `maxFileSizeMb` / `driveCapacityMb` の 0 以下を本家と同じ扱いにした。0 を入れているロールの利用者はアップロードできなくなる。上限なしにしたいなら値を外すこと
  - 配送停止中のソフトウェアの判定を本家の semver に揃えた。`2.6.3` の行が `2.6.3-beta1` に当たらなくなり、範囲の空の行は全バージョンに当たる。設定を見直すこと
  - 管理画面向けの API は、外部サービスの秘密の設定値を伏せて返し、設定済みかどうかを `has<欄名>` で返す。`admin/meta` の秘密の値を読むスクリプトがあれば直すこと
  - 新しい設定: `pluginSecretKey` (プラグインの秘密の値を暗号化する鍵。形の誤った値は起動エラー)、DB バックアップの `backup:` の節 (`backup.integrityKeyFile` を含む)、メンテナンスモードの `maintenance:` の節、`db.extra.connectionTimeoutMillis`、`disableParamShadow` / `paramShadowLogSeconds`。どれも書かなくても起動する
  - DB バックアップを使うなら `docs/backup.md` を読むこと。compose に既定では動かない `backup` / `backup-daemon` サービス (profiles) を足した。UDS 構成の `compose.uds.yaml` は pull では変わらないので、`compose.uds.yaml.example` との差を手で当てること。**この版を取り込む回の `make uds-update` は古い手順で走るので、その回だけ `make uds-backup-refresh` を手で流すこと**
  - UDS 構成の `make uds-build` / `uds-up` は、`mkgo` のイメージを dockerd の外の専用ビルダー (`elythia-builder`) でビルドする。`make uds-update` は最後に配信する JS・CSS の事前圧縮 (`make frontend-precompress`) を流す
  - `deploy/postgres-bigm` の base image を digest (PostgreSQL 18.6) で固定した。postgres の image を作り直すと base が変わる
  - Go を 1.27.3 に上げた。ソースからビルドしてプラグインを置いているなら、`make plugins` で `go.work` を作り直すこと
- **マイグレーションが 22 本ある (`000117`〜`000138`)**
  - `000123`〜`000132` は `note` などの大きな表に `CREATE INDEX CONCURRENTLY` で index を足す。終わるまでサーバーは起動しない。作る時間は行数しだい。`000126` だけは作っている間 `user` への書き込みが止まる。上げる前に `docs/deployment.md` の「大きな表に index を足す migration」を読むこと
  - `000137` は既存のローカルアカウントの全行を UPDATE する。`000138` は `__chart__instance` / `__chart_day__instance` を書き換える
  - **2.0.0 へ戻すときは**、2.1.0 のまま `elythia migrate -direction down -steps 22 -track core` で `000116` まで戻してから切り替える。`000133` / `000135` / `000137` の down は何もせず、`000117` / `000119` / `000120` / `000122` / `000134` / `000138` の down はデータを失う (`-- data loss:`)
- **配送・受信のジョブの新しい形 (本文を二重に base64 にしない) を、この版は読めるようにした。積むのは今までどおり以前の形。** 次の版で新しい形で積み始めるので、次の版へ上げるときは 2.1.0 を経由すること。経由せずに上げてから 2.0.0 以前へ戻すと、積まれていた配送・受信のジョブを読めずに落とす
- 移行したサーバーで DM が未読のまま残っているなら、`elythia backfill chat-reads -before <移行日時>` を流すと既読になる (`docs/migration-from-ts.md`)。ハッシュタグの利用者の記録を新しい数え方に揃えるバッチ `elythia backfill hashtag-mentions` も足した (任意)

### General

- Feat: Misskey 2026.10.1 に追従した
- Feat: プラグインが、ログインできない bot のアカウントを作成・更新・削除できるようにした (`Context.Accounts()`)。そのアカウントへの通知 (メンション・返信・引用・フォロー・リアクション・1 対 1 のチャットなど) をプラグインの handler へ届ける
- Feat: プラグインの API キーなどの秘密の値を管理画面から入れ、`pluginSecretKey` で暗号化して保存できるようにした。保存した値は画面にも API にも返さない
- Feat: サーバープラグインが URL のプレビューを差し込める拡張点 (`host.preview.register`) を足した。今はノートの中の URL にだけ効く
- Enhance: fork が独自の migration を、本体と衝突しない別の系列 (`migration/local/`) として足せるようにした (`docs/fork-migrations.md`)
- Enhance: プラグインの Peer の受信で、相手の payload の誤りを 400 で返せるようにした (`plugin.ErrBadPeerPayload`)
- Enhance: MFM の解析を自前の `github.com/elythia-network/mfm` (Go) / `@elythia-network/mfm` (TypeScript) に切り替えた
- Enhance: mkq を v1.5.1 に上げた。落ちた worker が残したジョブが戻るまでの時間が短くなった
- Fix: 依存の既知の脆弱性に対応した (Go 1.27.3、`golang.org/x/net` 0.62.0、`github.com/labstack/echo/v4` 4.16.1、frontend の `source-map-js` / `uuid` / `http-cache-semantics`)

### Client

- Feat: ローカル専用アカウントの初回の設定、設定画面の連合の切り替え、プロフィールの表示を足した
- Feat: コントロールパネルに、DB のバックアップの一覧・使用量と、取る・確かめる・消す・ダウンロード・戻す操作を足した (管理者のみ、操作のたびに再認証)
- Feat: コントロールパネルのサーバープラグインの一覧から、プラグインの秘密の値を入れられるようにした
- Feat: プライバシーの設定に、作られてから日の浅いアカウントからのフォローをリクエストにする設定と、その止め方 (リクエストにする / 通知を出さずにリクエストにする / 通知を出さずにフォローを成立させる) を足した
- Feat: Page のエディタで公開範囲 (公開 / 非公開) を選べるようにした
- Feat: プロフィールの登録日に、リモートの人のアカウントの作成日時が分かればそれを出すようにした
- Feat: 夜 (20 時〜翌 4 時) にダークテーマで表示しているとき、画面に流れ星を流す設定「夜空の流れ星」を足した (既定はオフ)
- Enhance: 起動を速くした。モジュールを先読みし、手元に絵文字の一覧があれば取得を待たずに画面を出し、投稿フォームは起動の後に読み込む
- Enhance: 裏に回ったタイムラインと通知の一覧で、新着を描かずにためておくようにした。タイムラインの定期の取得と新着の通知が重なったときの取得を 1 本にまとめた
- Enhance: チャットのホームの一覧に「もっと見る」を出し、新しい 10 会話より古い会話も読めるようにした
- Enhance: 連合の健全性 (Deliver / Inbox) の画面で、ホストとブレーカーを折りたたんで少しずつ出すようにした。カスタム絵文字の一括更新・削除の反映を軽くした
- Enhance: 未読の点滅を、アニメーションの設定を切ったときと「動きを減らす」設定のときは止めるようにした
- Enhance: 埋め込みページが、埋め込み元の親ウィンドウから届いた iframeId だけを受けるようにした
- Fix: モデレーターが、ノートの画像のメニューや管理画面のファイルの詳細から、他人のファイルにセンシティブを付けたり削除したりできなかった問題を修正
- Fix: 期限を付けた招待コードを作れなかった問題を修正
- Fix: プロフィールの自己紹介・場所・フォローされたときのメッセージ・言語を空欄にして保存しても消えなかった問題を修正
- Fix: ページのアイキャッチ画像と概要、アンテナのリスト、チャンネルのバナー、ギャラリーの投稿の説明、プロキシアカウントの説明を外して保存しても戻っていた問題を修正
- Fix: コントロールパネルのジョブキューで、配送と受信のジョブの Data を開くと画面が数秒固まる問題を修正
- Fix: プライバシーの設定ページの項目が、設定の検索に出なかった問題を修正
- Fix: 二要素認証まわりの一部の操作で、失敗しても何も表示されなかった問題を修正

### Server

- Feat: ローカル専用アカウントを足した。アカウント単位で ActivityPub の連合を無効にでき、外部から参照される前なら連合なしに切り替えられる。本人用の `i/federation` / `i/update-federation` を足した (`000136` / `000137`)
- Feat: DB のバックアップを足した。`elythia backup take` / `list` / `verify` / `restore` / `daemon` で、取ってホストの外 (S3 互換かディレクトリ) へ送る、使い捨ての PostgreSQL へ戻して確かめる、定期実行と世代の整理と失敗の通知、同じサーバーでの入れ替えや空の DB への復元ができる (`docs/backup.md`)
- Feat: メンテナンスモードを足した (`elythia maintenance enter|exit|status|wait`)。入ると全プロセスが DB への接続を手放し、API・inbox・画面に 503 を返す
- Feat: ソフトウェア名とバージョンを条件に、ActivityPub の受信を拒否できるようにした (`meta.inboxSuspendedSoftware`、Elythia 独自、`000122`)。配送停止と受信の拒否のバージョンに、`/.../` で正規表現を書けるようにした
- Feat: 作られてから日の浅いアカウントからのフォローを自動でリクエストにする設定を足した (本家と同じ API)。日数はリモートの人のアカウントの作成日時で数え、通知を出さない止め方と、それを確かめる `following/silent/list` を足した (`000120`)
- Feat: リモートの人のアカウントの作成日時を、actor の `published` (無ければ Misskey 系の相手の `users/show`) から読んで保存し、UserDetailed の `accountCreatedAt` で返すようにした。Elythia からも actor に `published` を載せる (`000117`)
- Feat: Page に公開範囲 (公開 / 非公開) を足した。非公開の Page は作者だけが見られる (`000121`)
- Feat: プラグインが管理するアカウント (`000118`) と、プラグインの秘密の値 (`000119`) を足した
- Feat: 本家と同じ `/api-doc` を足し、`/api.json` に本家互換のエンドポイントの引数・応答・エラーの定義を載せた
- Feat: お知らせを指定した日時で自動でアーカイブできるようにした (`000134`)。ストリームに本家と同じ `clip` チャンネルを足した
- Feat: Misskey・CherryPick から移行したサーバーで、DM の既読を移行元の Redis の記録から埋める `elythia backfill chat-reads` を足した
- Enhance: API の引数を本家の `paramDef` (Elythia 独自のエンドポイントは Elythia の宣言) で検証し、宣言から外れる値を本家と同じ `400 INVALID_PARAM` で拒否するようにした
- Enhance: ハードミュート・ワードミュートの判定を本家に揃えた (`000133`)
- Enhance: 配送停止中のソフトウェアの設定を再起動なしで効かせ、バージョンの範囲を本家と同じ semver で判定するようにした
- Enhance: 管理画面で変えた DeepL のキー、リアクションのバッファの有無、`/nodeinfo` の応答が、再起動なしに効くようにした
- Enhance: 相手の nodeinfo が 24 時間より古ければ、受信と配送のときに裏で取り直すようにした (本家と同じ)
- Enhance: 本家の app 認証 (`auth/session/*`) で作ったアクセストークンを、本家と同じ形で受け付けるようにした
- Enhance: リモートの利用者へのフォローを、相手の Accept が届くまで申請中にするようにした (本家と同じ)。Follow の id だけを返す Accept / Reject も処理する
- Enhance: 削除済みのリモートの actor からの activity を処理しないようにした。取得した actor の `id` が既知なら、その行を使うようにした。リモートの投稿本文を本家と同じ長さで切って保存するようにした (いずれも本家と同じ)
- Enhance: リモートのメディアの URL の形を、取り込むときと返すときに確かめるようにした。形の崩れたものは保存せず、アイコンは identicon にする
- Enhance: 公開範囲が「ホーム」のノートのリンクにも、本家と同じくノートの内容の OGP を出すようにした
- Enhance: センシティブと印を付けた画像を、本家と同じくアイコンとバナーに指定できないようにした
- Enhance: 下書きの入力の長さの検査を本家に揃えた。予約投稿で上限を超える下書きは、投稿の失敗として通知する
- Enhance: `notes/featured` の絞り込みを本家に揃えた
- Enhance: 本家で GET を受け付けるエンドポイントのうちキャッシュの秒数を持つものに、本家と同じ条件で `Cache-Control` を付けるようにした。配信する JS・CSS に `immutable` を付け、事前圧縮した `.br` / `.gz` があればそれを返す
- Enhance: 性能を改善した。DB の index の不足を埋め (`000123`〜`000132`)、外向きの HTTP で接続を使い回し、待機中の定期処理と Redis への往復を減らした。連合の受信で同じ処理を繰り返さない、フォロワーへの配信の Redis への送信をまとめる、タイムラインのたびに閲覧者のミュート・ブロック・フォローの一覧を引き直さない、画像のアップロードで同じ画像を 1 回だけデコードする、`/api/stats` の重い集計をキャッシュする、などを含む
- Enhance: リモートのノートの掃除のジョブが、実行の記録をジョブのログに書くようにした
- Enhance: 配送と受信のジョブの新しい形 (本文を二重に base64 にしない) を読めるようにした (積むのは次の版から)
- Enhance: DB への接続の確立に上限 (既定 10 秒) を設け、起動の途中で失敗したら終了コード 1 で終わるようにした
- Fix: ホームなどのタイムラインを遡ると、1 ページ分が全部落ちたところでそれより前に遡れなくなる問題と、ソーシャルタイムラインで一部の期間の投稿が抜ける問題を修正
- Fix: Mastodon のフォロワー限定の投稿が、受信の途中で署名の検証に失敗して捨てられていた問題を修正
- Fix: リモートの人が自分のフォロワー限定のノートをリノートしても、取り込まれなかった問題を修正
- Fix: リモートの人のプロフィールのバナーが表示されなかった問題を修正
- Fix: Misskey・CherryPick から移行したサーバーで、読んだはずの DM が未読のまま残り、チャットの未読バッジが消えなかった問題を修正
- Fix: 管理画面で隠したタグと、センシティブな語に当たるタグがトレンドに出ていた問題を修正
- Fix: `users/featured-notes` で、ミュートした相手の注目ノートが全部消えていた問題を修正。`clips/notes` で、リノート先の返信先とリノート元の作者にミュートとブロックの絞り込みが掛かっていなかった問題を修正
- Fix: chat の応答・stream・Web Push の形を本家に揃えた。長い chat の Web Push が届かなかった問題と、移行済みのアカウントがメッセージを送れた問題を修正
- Fix: インスタンスごとのチャートのリクエスト数が、32767 で頭打ちになっていた問題を修正 (`000138`)
- Fix: 複数プロセスの構成で、利用者・デコレーション・インスタンスの停止判定・リレー・認証のキャッシュの更新が、他のプロセスに伝わらなかった問題を修正
- Fix: 連合の相手の停止の状態を書き戻すときに、管理者の手動の停止が外れたり、自動の停止で上書きされたりすることがあった問題を修正
- Fix: 停止やメンテナンスモードでの作り直しのときに、終わり際のバッファやチャートへの書き込みが消えることがあった問題を修正
- Fix: 初回セットアップの判定で、システムアカウントを利用者として数えていた問題を修正
- Fix: `admin/roles/update-default-policies` に空の値を送ると、既定のポリシーが消えた問題を修正
- Fix: 基本ポリシーの `maxFileSizeMb` / `driveCapacityMb` に入れた小数が、整数に切り捨てられていた問題を修正
- Fix: `admin/queue/clear` と `admin/queue/promote-jobs` が先頭の 100 件しか見ていなかった問題を修正
- Fix: 投票の `expiredAfter` に大きすぎる値を渡すと、締め切りが狂う問題を修正
- Fix: 形式が正しくない入力で 500 を返していたエンドポイント (`notes/mentions`、`reversi/match` など) を、400 / 404 にした
- Fix: 監査で見つかったセキュリティ上の問題を多数修正 (認証・認可、連合、ストリーム、ドライブ、ノートの公開範囲、入力の検査、回数や大きさの上限、管理画面の設定値とログ、DB バックアップ、リアクション・ハッシュタグ・禁止語の判定、チャット)

## 2.0.0

### Note

- **名前を mk-go から Elythia に変えた。** リポジトリは `Elythia-Network/elythia` へ、配布イメージは `ghcr.io/elythia-network/elythia` へ移った (旧 URL は GitHub が転送するが、旧イメージは更新が止まっている)。nodeinfo の `software.name` は `elythia`、外向きの User-Agent は `Elythia/<版> (<url>)` になる。`/api/meta` の `mkGoVersion` / `mkGoCommit` と環境変数の接頭辞 `MK_` は据え置く
- **実行バイナリを `elythia` 1 つにまとめた。** `elythia serve` / `elythia migrate` / `elythia backfill <名前>` のようにサブコマンドで呼び分ける
- **フロントエンドを本体の `frontend/` へ取り込んだ。** fork (`shiroha-a/misskey-ts`) と submodule は使わない。本家の新しい版は `make upstream-sync` で当てる
- **見た目を Elythia のものにした。** 起動画面を夜空にし、既定のアイコン、ログインしていない人の画面、既定のテーマ (Elythia Light / Elythia Dark) を Elythia のものにした。テーマを自分で選んでいない人は、次に開いたときから Elythia のテーマになる
- **Misskey TS へ戻すこと (復路) の保証をやめた。** TS 版からの移行 (往路) は今までどおり保証する
- **プラグインどうしの連合 (Peer) は、相手が 1.5.0 以前のあいだ止まる。** nodeinfo の宣言の名前が `mkGoPlugins` から `elythiaPlugins` に変わったため。経路は変わらないので、相手が 2.0.0 に上げれば戻る
- **運営者の作業が要るもの**: 上げる手順は構成ごとに `docs/upgrade/2.0.0.md` にまとめた。主なものは次のとおり
  - **配布イメージを指定しているなら、新しい置き場所に書き換えること。** `.env` の `MK_IMAGE` などに `ghcr.io/shiroha-a/mk` を書いたままだと、エラーにならないまま古いイメージで動き続ける
  - **バイナリを直接動かしている (systemd など) なら、起動のコマンドを書き換えること。** `misskey` は `elythia serve`、`migrate` は `elythia migrate`、`backfill-<名前>` は `elythia backfill <名前>` になる
  - **UDS 構成は、compose が `frontend/built` を mount するように向け直すこと。** `third_party/misskey` を mount したままだと `make uds-*` が止まる
  - **ソースからビルドしている構成は、フロントエンドを `frontend/` からビルドし直して Elythia を再起動すること。** バイナリを直接動かしているなら、`MISSKEY_FRONTEND_DIR` などの置き場所の指定も `frontend/` の下へ書き換える。以前の場所を指したままだと、1.5.0 のフロントエンドを黙って配り続ける
  - **docker ブランチの構成で `docker-compose.override.yml` を使っているなら、2.0.0 の呼び方 (`elythia serve` など) に直すこと**
  - **プラグインは 2.0.0 に追従した版が要る。** モジュールパスが `github.com/elythia-network/elythia/plugin` に、マニフェストが `elythia-plugin.yml` に変わった (`docs/plugins/compatibility.md`)。同梱プラグインと `Elythia-Network/elythia-plugin-*` の 4 つは追従済み
  - mkq / mkqd を自分のプログラムに組み込んでいるなら、`github.com/elythia-network/mkq` v1.5.0 / `github.com/elythia-network/mkqd` v0.3.0 へ移すこと (旧パスの mkq の型とは混ぜられない)
  - マイグレーションが 8 本ある (`000109`〜`000116`)。`000109`〜`000115` は画像プロキシのための index を `CONCURRENTLY` で作る。どれも 1.5.0 のまま先に流してよいが、**先に流したら 1.5.0 を起動し直さないこと** (1.5.0 の `migrate` は知らない版の DB で止まる)
  - サイト名を設定していないサーバーでは、ページのタイトルやメールなどに出る既定の名前が Misskey から Elythia になる

### General

- Feat: 名前を Elythia に変えた。Go のモジュールパスを `github.com/elythia-network/elythia` に、nodeinfo の `software.name` を `elythia` に、User-Agent を `Elythia/<版> (<url>)` にした
- Feat: プラグインのマニフェストを `elythia-plugin.yml` に、nodeinfo のプラグインの宣言を `metadata.elythiaPlugins` にした
- Enhance: mkq を `github.com/elythia-network/mkq` v1.5.0 に移した

### Client

- Feat: 起動画面をスピナーから夜空にした。星のまたたきと流れ星の中にサーバーのアイコンが浮かぶ。アニメーションの設定や「動きを減らす」設定では止める
- Feat: 既定のアイコン (favicon、ホーム画面のアイコン、起動画面のアイコン) を Elythia のアイコンにした
- Feat: 既定のテーマを Elythia Light / Elythia Dark にした。本家のテーマも選べる
- Feat: ログインしていない人のエントランスを夜空にし、「Powered by」を Elythia にした。トップ以外のページの左のパネルと、狭い画面の上の帯も夜空にした
- Feat: 画面に出る Misskey の名前のうち、このソフトウェアを指すもの (チュートリアル、設定の説明、実績、起動失敗の画面など、32 言語) を Elythia にした。ナビの「Misskey Games」は「Elythia Games」になる
- Feat: 「Elythiaについて」のページを整理した。フロントエンドの版の行とコントリビューターの一覧を外し、Elythia-Network への案内を置いた。サーバー情報は Elythia の版だけを出す
- Feat: フロントエンドを本体の `frontend/` へ取り込み、本家の新しい版を当てる `make upstream-sync` を足した
- Feat: サーバープラグインから、標準の UI の部品 (`MkSelect` / `MkSwitch` / `MkAvatar` など) と、利用者の公開情報を引く `getUsers` を使えるようにした
- Enhance: 本家への寄付のお願いのダイアログを出さないようにした
- Fix: アクセントカラーの背景に白い文字を直書きしていた箇所 (通知の申請アイコン、入力補完の選択行など 5 か所) が、アクセントカラーの淡いテーマで読めなかった問題を修正
- Fix: 依存の既知の脆弱性に対応した (`@xmldom/xmldom` 0.9.12 ほか開発用の依存、`postcss-selector-parser` 7.1.6)

### Server

- Feat: 実行バイナリを `elythia` にまとめ、`serve` / `migrate` / `backfill` などのサブコマンドで呼び分けるようにした
- Feat: サイト名が未設定のときの既定の名前 (ページのタイトル、`og:site_name`、opensearch、RSS、パスキーの表示名、2 段階認証の発行者名、メール) を Elythia にした。テーマカラーが未設定のときの HTML の `theme-color` と、manifest の `background_color` は夜空の色にした (`/api/meta` の `themeColor` は変えない)
- Enhance: `meta.repositoryUrl` / `meta.feedbackUrl` が以前の既定値のままなら、移管後の URL に書き換える (`000116`)
- Enhance: `/api/meta` の Elythia 独自の値 `mkGoFrontendVersion` を廃止した。フロントエンドは独自の版を持たなくなった
- Fix: 画像プロキシの許可確認が引く URL 列に index が無く、署名の無いリクエストのたびに全件走査になっていた問題を修正 (`000109`〜`000115`)
- Fix: タイムラインの絵文字の情報を、リクエストのたびに引き直していた問題を修正
- Fix: 画像プロキシが 500 を返したときに、原因がログに残らなかった問題を修正

## 1.5.0

### Note

- **Misskey 2026.10.0 に追従した。** 本家のセキュリティ修正も同じ形で取り込んである
- **REST API と連合の振る舞いを本家に揃えた。** API のリクエスト body と token の読み方、メンションの解決、フォロー・ブロックのイベント、利用者を返す一覧の中身、受信したノートとリモートの利用者の解決、instance の集計列とチャートが対象。instance のフォロー数は向きを逆に数えていた
- **MFM の読み方を mfm-js 0.26.0 に、HTML への変換を本家に揃えた。** URL・メンション・ハッシュタグ・絵文字・閉じていない装飾・検索構文などで、投稿から取り出すハッシュタグやメンションと、連合先へ送る HTML が変わる
- **Mastodon の引用の承認 (FEP-044f) に対応した。** Mastodon 4.5 以降から mk-go の投稿を引用でき、mk-go からの引用も Mastodon で承認済みの引用として表示される。承認の取り消しも双方向で効く
- **運営者向けの機能を足した。** 連合のルール、落ちた配送先へのブレーカー、連合先との疎通の診断、消えたインスタンスとのフォロー関係の片付け、DB の健全性の表示、新規登録をどの経路からも受け付けない設定、アカウント削除のロールポリシー。いずれも mk-go 独自機能
- バブルゲームに 1:1 の対戦 (記録・履歴・リプレイ付き。実験的機能) と途中からの再開を足した。通報と Webhook まわりを本家に揃え、監査で見つかったセキュリティ上の問題も多数修正した
- **運営者の作業が要るもの**:
  - **1.5.0 へ上げた後に同梱バッチ `backfill-instance-counts` を流すこと。** instance の `notesCount` / `usersCount` はこれまで更新しておらず、既存の行は実件数と合っていない。mk-go の再起動とは重ねない (手順は `docs/deployment.md`)
  - **1.5.0 へ上げた後に同梱バッチ `backfill-remote-host` をもう一度流すこと。** ホスト名の正規化を強めたので、古い形のまま保存された行を畳み直す (手順は `docs/deployment.md`)
  - instance の `followingCount` / `followersCount` は、これまで逆向きに数えていた。1.5.0 で一度起動すれば再計算で正しい向きに戻るので作業は要らないが、`federation/instances` の値と並び順が変わる。instance チャートの following / followers の過去の行は入れ替わったまま残る
  - **`db.extra.ssl: true` は、本家と同じくサーバー証明書を検証するようになった。** 以前は YAML の `ssl: true` で平文のまま繋いでいた。自己署名や私設 CA の DB では起動に失敗するので、`db.extra.sslrootcert` に CA を指定するか、`ssl: { rejectUnauthorized: false }` で検証を明示的に外す (`docs/configuration.md`)
  - **`trustProxy` を明示している場合は、前段の proxy (nginx など) のアドレスが入っているか確かめること。** 書いた範囲だけを信頼するようになったので、CDN の範囲だけを書いていると全利用者の IP が nginx のアドレスになる (`uniquelocal` / `loopback` を足せばよい)。`trustProxy: true`・数値・解釈できない値は起動エラーになる。未設定なら影響しない
  - `proxy` を設定している場合は、proxy 側でも private / loopback / link-local 宛ての接続を拒否するように設定すること (`docs/configuration.md`)
  - マイグレーションが 11 本ある (`000098`〜`000108`)。`user.uri` への index (`000108`) は `CONCURRENTLY` で作るので書き込みは止めないが、大きな DB では時間がかかる (TS 版から移行した DB には既にあるので何も起きない)。`000106` / `000107` は共有テーブルの値に触るので、Misskey 本家へ戻す場合は `docs/migration-from-ts.md` を先に読むこと
  - 複数のプロセスで動かしている場合は、ジョブを処理する側 (queue worker) を先に上げること。古い worker はアカウント削除のジョブに足した項目を無視し、行を残すはずのアカウントまで消す (`docs/design/account-deletion-policies.md`)
  - API は本家と同じく、JSON のキーを大文字小文字まで一致させて読み、object でない body と body の無い POST を 400 にし、POST の URL の `?i=` を認証に使わなくなった。本家のクライアントには影響しないが、独自のクライアントやスクリプトが以前の挙動に頼っていると 400 や匿名扱いになる
  - フロントエンドを更新したので、再ビルドのうえ mk-go を再起動すること (`make uds-update` / `make docker-update`)

### General

- Misskey 2026.10.0 に追従
- Feat: バブルゲームに 1:1 の対戦 (実験的機能)。このサーバーの利用者どうしの招待制で、連鎖すると相手の盤面におじゃま石が降る。対戦の記録は 30 日残り、履歴とリプレイを見られる
- Feat: アカウント削除のロールポリシー。本人の退会を許すか (`canDeleteAccount`) と、退会後にアカウントの行を消すか残すか (`canPurgeAccount`) をロールで決める。行を残すときも資格情報は消す
- Feat: プラグインが有効な手動ロールの割り当てを受け取り、そのロールのポリシーの寄与を置き換えられるように
- Enhance: mkq 1.4.0 に更新
- Enhance: 配る Dockerfile の base image と GitHub Actions の action を digest / commit SHA で固定

### Client

- Feat: バブルゲームの 1:1 対戦の画面 (実験的機能)。タイトル画面からの招待と返事、対戦の履歴 (対局ごとに公開を切り替えられる)、両者の盤面を並べたリプレイ
- Feat: バブルゲームを途中から再開できるように。物理 (DEFAULT / BOUNCY / FRICTION) をモードと別に選べるようにし、SPACE をメニューに戻した
- Feat: 連合ページに「ルール」タブ、配送を止めている相手と再開のボタン、連合先との疎通の診断、消えたインスタンスとのフォロー関係の片付けを追加
- Feat: データベースのページに「健全性」タブを追加
- Feat: 新規登録の受け付け方を「誰でも / 招待制 / 承認制 / 受け付けない」の 4 択に
- Feat: ロールの編集画面にアカウント削除のポリシーを追加
- Feat: リモート絵文字を取り込んだあと、そのままリアクションできるように。本文中のリモート絵文字から、同名のローカル絵文字でリアクションできるように
- Feat: フォローされた通知からフォローを返せるように
- Feat: 通報の通知に未対応の件数と、未対応の通報の一覧へのボタンを追加
- Feat: コントロールパネルの設定の警告を閉じられるように。お一人様モードでは出さない
- Enhance: 管理画面の利用者ページを開いただけでは IP を照会しないように (欄を開いたときに取得する)。照会の監査記録はモデレーションログと同じ画面で見る
- Fix: iPhone の PWA で、復帰直後の再接続でタイムラインの穴埋めが捨てられ、リロードするまで古いまま残っていた問題を修正
- Fix: バブルゲームで、玉が上部の判定領域に一瞬触れただけで終わっていた問題を修正 (2 秒の猶予を持たせる)
- Fix: アバターデコレーションの設定中に、プレビューがスクロールで隠れる問題を修正

### Server

- Feat: Mastodon の引用の承認 (FEP-044f)。引用してよい範囲を配って承認を返し、mk-go からの引用では承認を取りに行って配る。承認の取り消しを送受信し、返事が無いまま残った依頼は保留中かを確かめてから送り直す
- Feat: 落ちた配送先へのブレーカーと、429 を返した相手への間隔。止めている間の配送は捨てず、試行回数も消費しない。`admin/federation/close-delivery-breaker` で手動で再開できる
- Feat: 連合のルール。ホスト単位の設定に重ねて、受信した activity / 投稿に条件と動作の組を当てる (Akkoma / Pleroma の MRF と同じ考え方)
- Feat: `admin/federation/check-host` で、指定したホストとの疎通を 1 回だけ診断できるように
- Feat: goneSuspended になったインスタンスとのフォロー関係を、管理者が候補を見て片付けられるように
- Feat: `admin/database-health` と self-check の `database-health` で、使われていないインデックス・dead tuple・VACUUM の状況を見られるように
- Feat: 新規登録をどの経路 (招待コード・承認済みの申請・メール確認待ち) からも受け付けない設定
- Feat: 同梱バッチ `backfill-instance-counts` (instance の `notesCount` / `usersCount` を実件数へ数え直す)
- Enhance: 取り消したリアクション / リノートの通知を消すように (本家は残す)
- Enhance: `admin/show-user` に `withSignins` を追加し、サインイン履歴を引かずに返せるように
- Fix: 通報を連打されるとモデレーターの通知欄が埋まっていた問題を修正 (通報の通知だけを重ねる)
- Fix: 通報を受けても、メール方式の通知先へメールを送っていなかった問題を修正
- Fix: ActivityPub の `Flag` で受けた通報で、admin stream と `abuseReport` の System Webhook が出ていなかった問題を修正
- Fix: 通報の管理 API (`admin/resolve-abuse-user-report` / `admin/forward-abuse-user-report`) が、存在しない通報や更新の失敗を成功として扱い、モデレーションログも残していなかった問題を修正。モデレーションログの `report` の中身も本家に揃えた
- Fix: 通報の通知先の外部キーが `SET NULL` で、利用者や System Webhook を消すと宛先の無い通知先が残っていた問題を修正 (本家と同じ `CASCADE` にする)
- Fix: System Webhook の本文 (通報・モデレーター不在の警告)・管理 API・配送 (タイムアウトを 5 秒に、応答の読み捨てに上限) と、利用者の Webhook の本文とテスト送信を本家に揃えた
- Fix: メールの本文を折り返さず 8bit のまま送っており、長い行が規格の上限を超えていた問題を修正
- Fix: API のリクエスト body と token の読み方を本家に揃えた。JSON のキーを大文字小文字まで一致させて読み、object でない body と body の無い POST を 400 にし、POST の URL の `?i=` を認証に使わない。body を読めないのに成功を返していた handler も 400 にした
- Fix: API のエラーの形 (multipart のファイル欠落・GET の query の変換・`INVALID_PARAM` の id・`signin-flow`・`signin-with-passkey`) を本家に揃えた
- Fix: 利用者を返す一覧と単体の応答を本家の `packMany` に揃えた (閲覧者の扱い・ピン留めと移行先・関係・モデレーター向けの項目・`users/followers` / `users/following` の要素)
- Fix: 自分のプロフィールに非公開ロールが表示されていた問題を修正
- Fix: 同一インスタンス内の移行先がプロフィールに表示されなかった問題を修正
- Fix: ノートのメンションを正規表現で取り出していたため、メールアドレスやコードの中の `@` がメンションになり、末尾に `.` の付いた宛先が落ちていた問題を修正 (MFM のパーサで取り出す)
- Fix: メンションの解決を本家に揃えた。未知のリモートの利用者へのメンションを WebFinger で解決し、受信したノートのメンションは `Mention` の tag だけから取る
- Fix: MFM の読み方を mfm-js 0.26.0 に揃えた (URL・メンション・ハッシュタグ・カスタム絵文字の区切り・キーキャップの絵文字・ゼロ幅接合子・Unicode 絵文字の判定・`<center>`・閉じていない装飾・2 行目以降の検索構文・CR・空の構文・引用の全角空白・数式ブロック・コードブロックの言語名)。投稿から取り出すハッシュタグや絵文字が変わることがある
- Fix: MFM を HTML にした出力 (連合先へ送る本文) を本家に揃えた (検索構文のリンク・リモートのメンションの href・エスケープ)
- Fix: リモートのノートの HTML を MFM に直すとき、`!` を含む URL を `<>` で囲んでいた問題を修正
- Fix: ブロックに伴うフォロー解除が通常の解除と別の処理で、`Undo(Follow)` / `Reject(Follow)` の配送やカウントが本家と違っていた問題を修正。ブロックされた側のリストからも外すように
- Fix: フォロー・ブロック・フォロー申請で流すストリームのイベントと利用者の形、TS 版から引き継いだ relationship キューのジョブの扱いを本家に揃えた
- Fix: instance の `followingCount` / `followersCount` を逆向きに数えていた問題を修正 (起動時の再計算で直る)。`notesCount` / `usersCount` を更新していなかった問題も直し、集計列と instance チャートが `enableStatsForFederatedInstances` / `enableChartsForFederatedInstances` を見るようにした
- Fix: 起動時の instance のフォロー数の再計算が、全行を書き換えて全行のロックを握っていた問題を修正
- Fix: 受信したノートの公開範囲・メンション数の上限・ローカルの利用者の URI の読み方と、受信した `Flag` / `Follow` / `Block` の対象の引き方を本家に揃えた
- Fix: リモートの利用者の解決を本家に揃えた (24 時間ごとの取り直し、WebFinger の self が自ホストを指すときの扱い、受信したノートのメンション先・宛先にいる未知の actor の取得)
- Fix: 同じリモートの actor を 2 つの経路から同時に取り込むと、片方が失敗して inbox の activity が捨てられていた問題を修正
- Fix: ローカルの利用者が名前やプロフィールに使ったカスタム絵文字が、連合先へ送る Person に載らなかった問題を修正
- Fix: リモートの添付の形式と名前を AP の申告だけで決めており、画像として表示されなかったり、名前が UUID や API のパスになっていた問題を修正
- Fix: メディアサイレンスのホストの投稿で、添付がセンシティブにならず、カスタム絵文字も表示されていた問題を修正
- Fix: ページに埋め込んだリモートのノートが、リモートノートの掃除で消えうる問題を修正 (`pageCount` を維持し、既存のページの分は migration で埋める)
- Fix: fsck が `clippedCount` / `pageCount` を検査していなかった問題と、ノートのカウンタが負になりうる問題を修正
- Fix: `notes/unrenote` が自分のリノート・引用を 1 件しか消さなかった問題を修正
- Fix: リアクションの付け替えが競合すると、古いカウントや通知・連合の副作用が二重になる問題を修正
- Fix: ピン留め中の公開ノートの扱いが、作者の公開範囲の設定に対して REST・Web・ActivityPub で食い違っていた問題を修正
- Fix: WebP を再エンコードすると明部が暗くなる問題を修正
- Fix: リモート絵文字のインポートで、連合で入っていたライセンスを空で上書きしていた問題を修正
- Fix: `db.extra.ssl` が効いておらず、YAML の `ssl: true` で平文のまま繋いでいた問題を修正 (本家と同じく証明書を検証する。`cmd/migrate` も本体と同じ接続設定を使う)
- Fix: `trustProxy` に書いていない private アドレスまで信頼し、解釈できない値を黙って捨てていた問題を修正
- Fix: 監査で見つかったセキュリティ上の問題を多数修正 (認可・連合・画像処理・MFM のパース・WebSocket の資格情報の失効・パスワード照合の上限・外向きの proxy など)

## 1.4.0

### Note

- **Misskey 2026.9.1 に追従した。** 本家のセキュリティ修正のほか、リモートノートの自動削除が一歩も進まなくなる問題 (本家 #17957 相当) とチャートの値が列の範囲を超えて記録ごと落ちる問題も同じ形で直してある
- **カスタム絵文字の登録申請を追加した。** 一般の利用者が画像やリモートの絵文字を申請し、モデレーターが審査する。ロール別の期間上限・審査待ちの上限・過去の申請の表示・枠の手動リセットを持つ。mk-go 独自機能
- **IP アドレスから関連アカウントを調べられるようにした。** IP からの検索とユーザー単位の関連候補、照会の監査記録を持つ。既定では管理者だけが使え、モデレーターに開くかはロールポリシー `canSearchIpHistory` で決める
- **画像の撮影情報 (位置情報を含む) が他人に見える URL で配られていた問題を修正した。** 投稿の添付・アイコン・バナーが原本を指しており、PNG / WebP / TIFF はメタデータの検出からも漏れていた。あわせて動画のサムネイルが 1 枚も作られていなかった問題も直した
- **legacy の asynq driver を削除した。** mkq が唯一のジョブキュー driver になり、mkq 1.2.0 (BullMQ 6 互換) へ更新した。定期ジョブの完了・失敗の記録が溜まり続ける問題と、使われなくなった定期ジョブが失敗を積み続ける問題も直した
- 連合・メディアプロキシ・ドライブ・権限判定まわりの硬化と、セキュリティ上の問題の修正を多数含む
- **運営者の作業が要るもの**:
  - **1.4.0 へ上げる前に同梱バッチ `backfill-remote-host` を流すこと。** 非正規化のまま保存されたホスト名を読むための互換経路を撤去したので、流していないとその行が DB から引けなくなる (手順は `docs/deployment.md`)
  - 既に設定されているアイコン / バナーは自動では直らない。同梱バッチ `backfill-avatar-public-url` で公開用の URL へ寄せ直す (手順は `docs/deployment.md`)
  - `jobQueueDriver: asynq` を明示している設定は**起動エラーになる**。旧ビルドで asynq の未処理ジョブを捌ききってから、`mkq` にするか行を消す (新ビルドからは asynq のジョブを読めない)
  - マイグレーションが 14 本ある (`000084`〜`000097`)。`note` への index 2 本は `CONCURRENTLY` で作るので書き込みは止めないが、大きな DB では時間がかかる。`000084` / `000085` / `000094` は既存の値を書き換えるので、Misskey 本家へ戻す場合は `docs/migration-from-ts.md` を先に読むこと
  - `admin/show-user` のログイン IP と `admin/drive/show-file` のアップロード元 IP / ヘッダは、`canSearchIpHistory` を持たないモデレーターには伏せるようになった。モデレーターに見せたい場合はロールで付与する
  - 同梱の nginx 参照設定を変更した (アクセスログからクエリ文字列を落とす / `/metrics` を塞ぐ / Origin を記録する)。参照設定を写して使っている場合は差分を取り込むこと。error_log にはトークンが残りうるので、設定内の注意書きを確認すること
  - 定期ジョブ (maintenance キュー) に溜まった**失敗**の記録は自動では消えない。コントロールパネルのジョブキューから消す (完了の記録は定期ジョブが完了するたびに 7 日より古いものから少しずつ消える)
  - フロントエンドを更新したので、再ビルドのうえ mk-go を再起動すること (`make uds-update` / `make docker-update`)
  - ソースからビルドする場合は Go 1.27 が要る。プラグインを組み込んでいる場合は `make plugins` で `go.work` を作り直す (古いままだとビルドが落ちる)

### General

- Misskey 2026.9.1 に追従
- Feat: カスタム絵文字の登録申請。リモート絵文字の取り込みの申請、ロール別の期間上限と審査待ちの上限、関連する過去の申請の表示、申請枠の手動リセット、受付時の審査者への通知
- Feat: IP アドレスからローカルアカウントを検索する機能と、ユーザー単位の関連アカウント候補。照会は監査記録に残る
- Feat: 通報をモデレーターの通知欄に残し、対処状況を反映するように
- Feat: ロール単位で通知の種類を受け取らないようにできるポリシー
- Feat: カスタム絵文字をアバターデコレーションとして使えるように
- Feat: リモートのリアクションに、ローカルの同名絵文字で相乗りできるように
- Feat: インスタンス全体のドライブ使用量と内訳を管理画面で見られるように
- Feat: 配送の健全性を管理画面から見られるように
- Feat: 利用者名の最小文字数を設定できるように
- Feat: 運営者のプラグイン構成で image をビルドする reusable workflow を追加
- Feat: `make pull` / `make uds-update` / `make docker-update` で本番の更新を一括化し、フロントエンドの配信 entry が生きているかを検証するように
- Fix: `Dockerfile.bundled` が `plugins/` に置いたプラグインを組み込んでいなかった問題を修正
- Fix: `.dockerignore` が設定ファイルと `drive-files` をビルドコンテキストから除外していなかった問題を修正
- Fix: フロントエンドのビルドが submodule の宣言と違う Node / pnpm の版で行われていた問題を修正
- Enhance: Go 1.27.1 / mkq 1.2.0 に更新

### Client

- Feat: カスタム絵文字の登録申請ページと審査画面。絵文字一覧とインスタンスメニューからも申請できる。画像のドラッグ&ドロップに対応
- Feat: リモート絵文字を右クリック / 長押しからインポート (権限が無い人は申請) できるように。そのままでは使えない名前の絵文字も名前を直して取り込める
- Feat: IP アドレスからの検索・関連アカウント候補・照会の監査記録の画面
- Feat: ユーザーのモデレーション画面に絵文字申請のタブと、プラグインの描画スロットを追加
- Feat: 通報の通知と、ロール編集画面の通知 opt-out の設定
- Feat: 管理画面のファイル一覧に使用量のタブ、連合ページに配送の健全性のタブを追加
- Feat: `/about-mkgo` を追加し、ソースコードの案内をそこへ集約。エントランスの GitHub リボンもそちらへ向ける
- Feat: プロフィールのアイコンを押すと拡大表示するように
- Fix: mk-go を更新しても更新ダイアログが出なかった問題を修正 (mk-go の版で判定する)
- Fix: エントランスの「他のサーバーを探す」を削除 (mk-go は行き先の一覧に載らず機能しないため)
- Fix: モバイルでバックグラウンドから復帰したとき、ストリーミングが無言で止まったままになる問題を修正
- Fix: 再接続したとき、切断していた間の通知とノートを取りこぼしていた問題を修正
- Fix: プロフィールページの pull to refresh が何も再取得していなかった問題を修正
- Fix: レート制限を受けても無限スクロールが再試行を続け、制限が解けなくなる問題を修正
- Fix: 「アニメーション画像を静止画で表示」の設定でアバターや mention のアイコンが壊れる問題を修正
- Fix: カスタム絵文字管理 (beta) のリモート一覧が 1 件も表示されなかった問題を修正
- Fix: iOS でリアクションを長押ししてもメニューが出ない問題を修正
- Fix: 分割アップロードのロールポリシーが編集画面から設定できなかった問題を修正
- Fix: 申請フォームが有効な captcha のうち 1 つのトークンしか送っていなかった問題を修正
- Fix: モバイル幅でモデレーションノートの追加ボタンの位置がずれる問題を修正

### Server

- Feat: トランザクションメールを受信者の言語 (日本語 / 英語) で送るように
- Feat: リモート actor の凍結 (`toot:suspended`) を取り込むように。モデレーターが解除した判断はリモートに巻き戻させない
- Feat: 削除したノートを renote / reply したリモートユーザーにも `Delete` を配送するように
- Feat: `mediaProxyConcurrency` でメディアプロキシの画像処理の同時実行数を設定できるように。過負荷時は 503 を返す
- Feat: 連合先の情報ページ (`/instance-info/:host`) を noindex に
- Enhance: フォロー一覧の一括取得にレート制限を設け、越境のブラウザに CORS を出さないように
- Fix: 定期ジョブの完了・失敗の記録が無期限に溜まっていた問題を修正 (7 日で消えるように)
- Fix: 専用キューへ移した旧い定期ジョブが残り、失敗を積み続け、一部のプラグインのジョブが二重に実行されていた問題を修正 (起動時に撤去する)
- Fix: 一時停止したキューの worker をオートスケーラが増やしていた問題を修正
- Fix: コントロールパネルのジョブ一覧が古い順で 30 件しか返さず、失敗したジョブが見えなかった問題を修正
- Fix: リモートノートの自動削除が同じ範囲を繰り返し見て進まなくなる問題と、配下のツリーの扱いを修正
- Fix: チャートの値が列の範囲を超えると同じ行の他の記録まで落ちていた問題を修正
- Fix: 予約投稿が一時的な失敗で再試行されずに失敗していた問題を修正
- Fix: inbox の処理が DB 障害を成功として扱い、activity を取りこぼしていた問題を修正
- Fix: 1 対 1 の配送が共有 inbox へ送られていた問題を修正
- Fix: 投稿の添付・アイコン・バナーで、他人に見せる URL が撮影情報付きの原本を指していた問題を修正。PNG / WebP / TIFF のメタデータも検出するように
- Fix: 動画のサムネイルが 1 枚も作られていなかった問題を修正
- Fix: アニメーション画像が公開用の画像やメディアプロキシで静止画に潰される問題を修正
- Fix: インターレース PNG が真っ黒で配られる問題と、プッシュ通知のバッジ画像が本家と違う問題を修正
- Fix: メディアプロキシが取得失敗・遮断・過負荷を区別せず、一時的な失敗を長期キャッシュさせていた問題を修正
- Fix: 「アニメーション画像を静止画で表示」の設定が絵文字に効いていなかった問題を修正
- Fix: リモートファイルのキャッシュ削除が行ごと消し、過去の投稿の添付が消えていた問題を修正
- Fix: 管理者が登録・差し替えたカスタム絵文字が、操作者の drive ファイルの削除で表示できなくなる問題を修正
- Fix: カスタム絵文字の操作で、列に入らない値を渡すと 500 になったり既存の絵文字を失う問題を修正
- Fix: パラメータに特定の文字を含めると 500 になる経路を塞いだ
- Fix: ブロックしても保留中のフォローリクエストが残る問題を修正
- Fix: サイレンスしたホストからのフォローが承認なしで通っていた問題を修正
- Fix: `blockedHosts` のノートが一部の一覧 (ユーザーのノート・チャンネル・リストなど 6 経路) に残っていた問題を修正
- Fix: チャットルームを配送元のホストごとに区別するように
- Fix: 管理画面で変えた `ugcVisibilityForVisitor` / `enableRemoteNotesCleaning` / `proxyRemoteFiles` / `enableIpLogging` が再起動するまで反映されなかった問題を修正
- Fix: ロールの剥奪が他のプロセスに最大 5 分反映されなかった問題を修正
- Fix: 複数プロセス構成で投票終了の通知が台数ぶん送られていた問題を修正
- Fix: IP の記録がサインイン時にしか行われていなかった問題を修正 (本家と同じく認証済みリクエストごとに記録する)
- Fix: `feedbackUrl` / `repositoryUrl` の既定値が入らず、改変版のソースの案内が空になっていた問題を修正
- Fix: `/about-misskey` の謝辞の画像が CSP で表示されなかった問題を修正
- Fix: `logging.sql.disableQueryTruncation` が効いておらず、SQL ログにバインド値が出ていた問題を修正
- Fix: `migrate` の全段 down が最後に必ず失敗していた問題を修正
- Fix: 2FA を解除してもパスキーでのパスワード無しログインが残っていた問題を修正 (該当行はマイグレーションで直す)
- Fix: nodeinfo・フィード・WebFinger など、未認証で届く経路の負荷と可視性の判定を修正
- Fix: 監査で見つかったセキュリティ上の問題を多数修正 (認可・連合・画像処理・リクエストの上限・ログへの資格情報の出力など)

## 1.3.0

### Note

- **Misskey 2026.9.0 に追従した。** あわせてカスタム絵文字の ZIP インポートが管理者限定になった (本家の破壊的変更。`canManageCustomEmojis` を持つモデレーターは使えなくなる)
- **承認制の新規登録を追加した。** 申請 → 審査 → 登録の流れを持ち、申請フォームの項目は運営者が定義できる。mk-go 独自機能で、Misskey 本家へ戻しても未知のテーブルが残るだけで壊れない
- **連合の受信経路をまとめて硬化した。** LD-Signature の検証が常に失敗して受信 activity を捨てていた不具合、相手が送ってきた長い値で取り込みごと落ちる経路、AP の型ゆらぎで特定の実装と一切連合できなくなる不具合、ピン留めの取り込みで受信処理が永久に止まる不具合など
- **ジョブキューの負荷と詰まりに対処した。** アイドル時の Redis コマンドが毎秒 774 から実質ゼロになり、handler から戻らなくなった worker を検出・回収するようになった
- プラグイン機構を拡張した (プラグイン間の連合・専用ジョブキュー・実効ロールポリシーの提供)。外部からの指摘を含むセキュリティ上の問題にも一通り対応した
- **運営者の作業が要るもの**: チャートの集計不具合を直したためグラフの値が変わる (従来が過小。既存データの遡及修正はしない)。相手インスタンスのホスト名の punycode 正規化は、既存行については同梱バッチ (`backfill-remote-host`) を手動で流す必要がある (手順は `docs/deployment.md`)

### General

- Misskey 2026.9.0 に追従
- Feat: 承認制の新規登録。申請フォームの項目は管理画面から定義でき、承認・却下は専用 bot が DM で知らせる
- Feat: プラグイン間の連合。同じプラグインを入れた mk-go 同士が専用経路でデータをやりとりできる
- Feat: プラグインに専用ジョブキューと `plugin/peercache` を開放
- Feat: プラグインが実効ロールポリシーに値を提供できるように
- Enhance: 同梱プラグインに `trustlevel` を追加 (既定では無効)
- Fix: 配布する compose 3 つがコンテナログのローテーションを設定しておらず、放置するとディスクが埋まる状態だったのを修正。**既存の環境にはコンテナを作り直すまで反映されない**
- Enhance: 依存ライブラリの既知脆弱性を解消
- Enhance: 起動時に配線し忘れの依存 64 件を検査し、欠けていたら起動を止めるように

### Client

- Feat: 起動時のスプラッシュを mk-go 独自のものに
- Feat: 承認制の登録の申請ページ・審査画面・申請フォームの編集 UI
- Feat: プラグインの描画スロットを連合ページとインスタンス情報ページに追加
- Feat: 通報画面を 5W1H の定型フォームにする。カテゴリ・該当 URL・発生日時・詳細・補足を 1 つの本文に組み立てて送る
- Fix: ジョブキューの job 詳細で、再試行が架空の時刻で並んでいた問題を修正
- Fix: WebSocket 再接続時に未読通知の件数をサーバー値へ揃えるように
- Fix: 承認制を切るとき、アカウント作成を閉じるかどうかを確認するように
- Fix: 起動に失敗したときのリロードボタンが CSP 下で反応しない問題を修正

### Server

- Feat: Webhook の本文に HMAC-SHA256 の署名ヘッダを付けるように
- Feat: 処理済みの ActivityPub activity の再投函を落とすように
- Feat: `roles/assignment-show` / `admin/roles/assignment-show` を追加
- Feat: CherryPick 由来の Argon2id パスワードを受理し、成功時に bcrypt へ段階移行するように
- Feat: 持ち主のいないリモート添付を掃除する日次ジョブ
- Feat: `bcryptCost` でパスワードハッシュの強度を設定できるように
- Feat: `crossOriginOpenerPolicy` を設定で選べるように (既定 off)
- Feat: 詰まり検出とハンドラ実行期限を設定で調整できるように
- Feat: captcha を 1 つも設定していない構成向けに、申請の入口へ署名付きフォームトークンを要求する仕組みを追加 (captcha の代替ではない)
- Fix: アイドルのジョブキューが Redis を絶えず叩き続けていた問題を修正。あわせて再起動を短縮
- Fix: handler から戻らなくなった worker がキューの処理能力を無言で削っていた問題を修正
- Enhance: `/api/meta` の応答をキャッシュ、reactions のデコードを削減、投稿後フックの同時実行数を制限
- Fix: リモートユーザーのプロフィールの場所・誕生日・追加情報が取り込まれず空だった問題を修正
- Fix: リモートユーザーのピン留め投稿が、観測を始める前の分は取り込まれない問題を修正
- Fix: リモートの投稿がアンテナに載らない問題を修正 (リレー経由を除く)
- Fix: リモートノートの `url` (HTML の permalink) が応答から落ちていた問題を修正
- Fix: 相手インスタンスのホスト名が非正規化のまま保存され、同じホストが別扱いになる問題を修正 (既存行は同梱バッチ `backfill-remote-host` で書き換える)
- Enhance: 受信した activity を捨てたときに相手をログに残すように (これまで送信元が分からなかった)
- Enhance: go-redis の内部ログを構造化ログへ流すように
- Fix: DB 障害を「対象が存在しない」という 4xx に潰していた 100 箇所超を 500 に分離。接続断が監視で 5xx として立つように
- Enhance: セキュリティヘッダを整備 (`X-Content-Type-Options` / `Permissions-Policy` / CSP の hash 方式化 / `/embed/`)
- Fix: リンクのプレビューとクローラ向け meta が本家と揃っていなかったのを修正
- Fix: LD-Signature の検証が常に失敗し、受信 activity が破棄されていた問題を修正
- Fix: AP ドキュメントの型のゆらぎを読めず、相手インスタンスと連合できなくなる問題を修正
- Fix: リモートから来た長い値が DB の列に収まらず、取り込みごと落ちていた問題を修正
- Fix: ピン留め投稿の取り込みが自己デッドロックし、受信処理の worker が永久に止まる問題を修正
- Fix: ピン留めされている投稿が inbox に直接届くと、メンション・返信の通知が出ない問題を修正
- Fix: リアクションとその取り消しが、作者が反応者をフォローしている場合に二重配送されていた問題を修正
- Fix: `Delete(Note)` とモデレーション活動が二重配送されていた問題を修正
- Fix: 再配送された `Create(Note)` で通知が二重に出る問題を修正
- Fix: リモートの添付が黙って落ちる問題を修正
- Fix: IDN ホストのリモートユーザーを投稿中のメンションから開くとエラーになる問題を修正
- Fix: リモートの投稿やリノートがリロードすると消える問題を修正
- Fix: アンテナに解決できない ID が溜まり、ページが空で返る問題を修正
- Fix: `sinceId` だけを指定したページングが「最新の N 件」を返していた問題を修正
- Fix: フォロー / フォロワー一覧が 1 ページ目で止まる問題を修正
- Fix: 通知まわりの不具合をまとめて修正 (500・添付の欠落・既読位置の飛び・バッジ・畳み込み)
- Fix: アプリが `notifications/create` で作った通知がリアルタイムでは出ない問題を修正
- Fix: Web Push の不具合を修正 (本文が空・payload 超過・チャットの新着)
- Fix: 凍結したユーザーの投稿がリアルタイム配信では流れ続ける問題を修正
- Fix: リノート元を削除するとリノート側の `renoteId` まで NULL になる問題を修正
- Fix: 運用実績のある Misskey 本家の DB を引き継ぐとマイグレーションが止まる問題を修正
- Fix: チャートの集計の不具合をまとめて修正。**この修正でグラフの値が変わる**
- Fix: ストリーミングのチャンネル単位の権限チェックが効いていなかった問題を修正 (1.1.1 の記述の訂正)
- Fix: チャットの認可漏れを修正 (ルーム操作・メッセージの参照と既読・所有権の譲渡・退出の連合配信・レート制限)
- Fix: 2FA のバックアップコードがパスワードの打ち間違えで消費される問題を修正
- Fix: パスキーを登録している利用者がパスワード検証の輻輳でログインできなくなる問題を修正
- Fix: パスワードリセットの経路だけ bcrypt の強度が下がっていた問題を修正
- Fix: ネイティブのアクセストークンを本家と同じ 62 文字集合から採るように
- Fix: 利用者キャッシュが古い行を返す経路を塞いだ
- Fix: コントロールパネルのジョブキューで job 詳細が保存値を返していなかった問題を修正
- Fix: `/api/meta` のデフォルトテーマが JSON5 のまま返される問題を修正
- Fix: メディアプロキシで一部の画像が表示できない問題を修正
- Fix: ロールポリシーの数値に小数を設定すると上限そのものが消える問題を修正
- Fix: ロールポリシーの極端な数値がオーバーフローする経路を飽和演算で塞いだ
- Fix: `signup` の応答が実効ポリシーではなく素の既定値を返していた問題を修正
- Fix: `meta.enableFanoutTimelineDbFallback` が読み取り経路で参照されていなかった問題を修正
- Fix: 承認制の登録まわりの不具合を修正 (期限切れからの確認メール・複数アカウント作成・招待枠の消費・ゲートの取り残し)
- Fix: `invite/delete` にモデレーターの迂回が無かったのを本家に揃えた
- Fix: 相手インスタンスの情報取得を本家に揃えた
- Fix: 管理画面の `@system` ファイル一覧にリモート由来のファイルが混ざる問題を修正
- Fix: スプラッシュの CSS / JS がキャッシュに固定される問題を修正
- Fix: 絵文字の配信で一時的な 500 応答にキャッシュ指示が付く問題を修正
- Fix: `config.url` に大文字が混ざる構成でリモートユーザーがピン留め一覧から消える問題を修正
- Fix: `-config-dump` がレート制限の実効値を worker 数倍で誤表示していた問題を修正
- Fix: 参照 nginx 構成で `enablePprof` 有効時に `/debug` が外から読める状態だったのを塞いだ
- Fix: 外部からの指摘を含むセキュリティ上の問題を複数修正。あわせて HSTS を実際に出すように

## 1.2.1

### Note

- 1.2.0 の pg_bigm 入り PostgreSQL イメージが、最新の `postgres:18-alpine` を pull する環境 (新規構築など) でビルドできない問題の修正のみを含むパッチリリース。

### General

- Fix: `deploy/postgres-bigm/` イメージが最新の `postgres:18-alpine` ベースでビルドできない問題を修正。base の Alpine 更新で `clang19` パッケージが消えたため、JIT 用 bitcode の生成 (`with_llvm=no`) をやめて clang/llvm への依存自体を無くした。pg_bigm の検索性能には影響しない

## 1.2.0

### Note

- **プラグイン機構を追加した。** 運営者が自分のインスタンスにバックエンド・フロントエンドの両方へ独自機能をビルド時に組み込める。公開パッケージ `plugin/` と `plugin-api.ts` が「壊さないと約束する範囲」で、サンドボックスではない (信頼できる作者のものだけを組み込む前提)。ドキュメントは `docs/plugins/`
- **アカウント移行の引き継ぎを本家同等にした。** 移行の検知、ローカルフォロワー・ブロック・ミュート・ロール・リストの引き継ぎ、アンテナへの移行先追記、24時間後の旧アカウントフォロー解除まで
- **PostgreSQL を 18 に統一し、pg_bigm による日本語部分一致検索の高速化に対応した。** あわせて検索クエリの LIKE メタ文字が素通しになっていた不具合も修正した
- 運用ツールを拡充した: データ整合性チェック (`-fsck`)、連合セルフ診断 (`-doctor`)、実効設定のダンプ (`-config-dump`)、配送・受信の健全性テレメトリ、プロセス統計のダッシュボード表示

### General

- Feat: プラグイン機構。`plugins/` に置いた独立 Go module をビルド時に組み込む。プラグインごとの PostgreSQL schema・独自 API (`/api/plugin/<name>/`)・定期ジョブ・設定と有効/無効トグル・独自ページとナビ項目・管理画面・プロフィール/設定画面への描画・バイナリ応答 (画像プロキシ) に対応。テスト補助 (`plugin/plugintest`)・開発ループ (`make plugin-dev`)・同梱サンプル (`plugins/status/`、既定無効) 付き。公開面は golden で drift gate する
- Feat: Web とジョブ処理のプロセス分離。upstream と同じ `MK_ONLY_SERVER` / `MK_ONLY_QUEUE` で役割を分けられる
- Enhance: PostgreSQL を 18 に統一 (compose 全構成 / CI / testcontainers)。`postgres:18` イメージの data layout 変更 (旧マウント先のままだと新規デプロイのデータが消える) に対応済み。既存 16 環境の移行手順は `docs/deployment.md`
- Enhance: pg_bigm 対応。検索クエリを upstream と同じ `lower(text) LIKE` 形にし、拡張入りイメージ (`deploy/postgres-bigm/`) を同梱。拡張と GIN インデックスを作るだけで検索がインデックスを使う (provider は `sqlLike` のまま)
- Enhance: DB を使うテストをパッケージ専用の PostgreSQL schema に隔離し、CI shard 間の干渉を解消
- Enhance: Playwright の UI 検証 spec を大幅拡充 (管理画面・設定画面・チャット・MiAuth・ギャラリー等 30 ページ超)
- Enhance: 依存と Go 本体の既知脆弱性を解消 (Go 1.26.6 / `golang.org/x/image` v0.45.0)

### Client

- Feat: ダッシュボードに mk-go のプロセス統計 (CPU・メモリ・GC・goroutine 等) を表示
- Feat: コントロールパネルにサーバープラグインの一覧ページを追加。構成・有効/無効・設定キー・残存データが確認できる
- Feat: 連合サーバー一覧に相手の署名方式 (Ed25519 対応状況) のラベルを表示
- Feat: プラグインの frontend (独自ページ・管理画面・スロット描画・Misskey コンポーネント再公開) を受け入れる

### Server

- Feat: データ整合性チェッカー `-fsck`。非正規化カウンタのずれと孤児行を検査し、`-fix` でカウンタを修正できる
- Feat: 連合セルフ診断 `-doctor` / `admin/self-check`。公開 URL 経由で WebFinger・nodeinfo・actor・DB・Redis・TLS 期限を一括検査する
- Feat: 実効設定のダンプ `-config-dump`。worker 数やレート上限など「設定ファイルを読むだけでは分からない実効値」を出す
- Feat: 配送先ホストの健全性テレメトリ (`admin/federation/delivery-health`) と受信側の集計 (`admin/federation/inbox-health`)
- Feat: プロセス統計 API `admin/server-metrics`
- Feat: 相手サーバーの署名方式 (RSA / Ed25519) を観測して記録し、`federation/instances` 応答に `signatureCapability` を追加
- Feat: relationship (follow / unfollow / block / unblock) を専用キューに分離 (`relationshipJob*` 設定)。あわせてフォロー関係の変更をストリーミング接続へ live で反映するように
- Feat: リバーシのランダムマッチが成立するように (ローカルユーザー同士)
- Feat: 新しい端末からのログインを upstream と同じ通知メールで知らせるように
- Feat: frontend HTML の Content-Security-Policy (既定 off、`report-only` / `enforce` を設定で選択)。object storage・外部メディアプロキシ・captcha 業者の origin は構成に応じて自動許可する。`Referrer-Policy` とアセット系の CSP も upstream に揃えた
- Fix: **検索クエリの `%` / `_` がワイルドカードとして解釈されていた問題を修正** (ノート検索・チャンネル検索。upstream はエスケープ済み)
- Fix: リモートの投稿・ユーザーを他サーバーが mk-go の URL 経由で照会すると 404 になり解決が失敗する問題を修正 (原本 URI へリダイレクト)。あわせて広告済みの activity id (`/notes/:id/activity`) を解決可能にした
- Fix: localOnly (連合しない) ノートが ActivityPub で取得できてしまう問題を修正
- Fix: Announce activity に `published` が無い・Create 内に余分な `@context` が残る shape を upstream に揃えた
- Fix: CSP の enforce 運用でリモート添付動画・URL プレビューの埋め込みプレイヤー・通知音が遮断されていた問題を修正
- Fix: アンテナのページ送りでノートが欠ける問題と、タイムライン閲覧後もアンテナの未読が消えない問題を修正
- Fix: リレー経由の投稿で、引用先が「削除されたノート」になる問題と、複数リレー購読時に同じ投稿が重複する問題を修正
- Fix: 期限付きミュートの自然失効が、接続中のストリーミングに反映されない問題を修正
- Fix: 移行済みアカウントのフォロー解除でフォローカウントが二重に減る問題を修正
- Fix: アバター・絵文字のリダイレクトでリモート URL をそのまま返していた経路を修正

## 1.1.2

### Note

- mk-go で開設したインスタンスから Misskey 本家へ戻す経路を実際に検証したところ、**送信側の連合が全滅する不具合**が見つかったため修正した。mk-go が発行していた RSA 秘密鍵の形式を本家が読めず、受信は動くので片方向だけ静かに壊れる。1.1.1 以前で mk-go が作成したユーザーの鍵は起動時に自動で変換される。
- 外部のセキュリティ監査で指摘された項目に一通り対応した。あわせて依存ライブラリと Go 本体の既知脆弱性を解消し、以降は CI で継続的に検出する。

### General

- Enhance: 依存ライブラリと Go 本体の既知脆弱性を CI で検出するように。到達可能なものだけを対象にするので、無視リストを育てずに運用できる
- Enhance: mk-go で作成したデータベースを Misskey 本家に引き渡せるかを CI で検証するように。「mk-go で始めても本家に戻れる」ことを毎回確かめる

### Server

- Feat: 投稿・ユーザータイムライン・クリップの埋め込み (`/embed/*`) を実装。これまでは埋め込もうとすると iframe の中に通常のアプリ画面が表示されていた
- Enhance: HTTP サーバーに読み込みと接続保持の上限時間を設定。低速な接続を大量に張られても資源を占有されにくくなった
- Enhance: クリックジャッキング対策のヘッダ (`X-Frame-Options`) を付与するように。埋め込み用の経路は対象外
- Fix: **mk-go が発行する RSA 秘密鍵の形式が Misskey 本家と異なり、本家に切り替えると連合の送信が全て失敗する問題を修正**。既存の鍵は起動時に変換する
- Fix: 未認証のリクエストでも巨大なファイルアップロードの解析が始まり、ディスクとメモリを消費できた問題を修正
- Fix: 依存ライブラリと Go 本体の既知脆弱性 11 件を解消 (画像デコードの異常終了・過大なメモリ確保、文字列正規化の無限ループなど)
- Fix: アクセスログとエラー報告 (Sentry) に認証トークンが平文で残る問題を修正
- Fix: メディアプロキシの署名鍵が未設定のとき、公開情報から誰でも計算できる値を使っていた問題を修正。未設定時は起動時に乱数を生成して保存する

## 1.1.1

### Note

- Misskey 本家の backend e2e (1245 テスト) を mk-go に向けて回せるようにし、そこで検出した互換性の差分をまとめて解消した。以降は PR ごとに CI で実行する。

### General

- Enhance: Misskey 本家の backend e2e をテスト本体に手を入れずに mk-go へ向けて実行する基盤を追加。意図的な差異は根拠付きで一覧化し、解消したら気付けるようにしている
- Enhance: `docker pull` して起動するだけの構成を、compose と設定のひな形だけを置いた `docker` ブランチとして配布するように。ソース一式を clone する必要がなくなった

### Server

- Feat: ユーザーフィード (`/@user.rss` / `.atom` / `.json`) を実装。これまでフィードリーダーには HTML を返す壊れたフィードとして見えていた
- Feat: 投稿・ユーザー・クリップ・ページ・ギャラリーの各 URL に OGP 用の meta タグをサーバー側で出すように。リンクを貼ったときのプレビューが機能するようになった
- Feat: `robots.txt` / `opensearch.xml` / `/api.json` / twemoji-badge を実装
- Enhance: アップロード時にファイルの拡張子を実際の形式に合わせて補正するように
- Fix: 宛先指定 (ダイレクト) の投稿が、本文でメンションしただけの相手からも読めていた問題を修正
- Fix: `read:account` 権限を持たないアプリのトークンで WebSocket に接続できていた問題を修正
- Fix: ストリーミングのチャンネル購読で権限チェックが不足していた問題を修正
  - **訂正**: この時点ではチャンネル単位の判定が実際には働いていなかった。接続時の
    `read:account` 検査 (上記) は有効だったが、接続にトークンのスコープが載って
    おらず、`read:chat` などチャンネルごとの要求は素通ししていた。実際に効くように
    なったのは後述の修正から
- Fix: ダイレクト投稿が宛先のホームタイムラインとリストのタイムラインに流れない問題を修正
- Fix: フォロワー限定投稿への返信が、投稿者をフォローしていない利用者のタイムラインに流れる問題を修正
- Fix: ロールの数値設定が整数に丸められ、1MB 未満のファイルサイズ上限などが無効になっていた問題を修正
- Fix: アンテナのユーザー指定が `@user@host` 形式を扱えず、指定しても除外してもアンテナが機能しない問題を修正
- Fix: アンテナのセンシティブチャンネル除外が判定に使われていなかった問題を修正
- Fix: ファンアウトタイムラインを無効にするとタイムラインが更新されなくなる問題を修正
- Fix: OAuth で認可コードを再利用したとき、発行済みトークンが最大 30 秒間有効なままだった問題を修正
- Fix: AVIF 画像から Web 公開用の WebP が生成されず、AVIF を表示できない環境で画像が見えない問題を修正
- Fix: API のエラー応答の HTTP ステータス・エラー ID・`WWW-Authenticate` ヘッダを本家に揃える
- Fix: `limit` に範囲外の値を渡したときに 400 を返すように
- Fix: `/api/i` や `/api/signup` の応答の形が本家と異なっていた問題を修正
- Fix: ミュート・ブロックの判定がリノート先まで辿れておらず、タイムラインに漏れる問題を修正
- Fix: リバーシで、相手が承諾していない招待に対して対局成立として応答していた問題を修正
- Fix: `meta` の行が失われた場合に自動で作り直すように
- Fix: 依存ライブラリの既知の脆弱性を解消 (drop-in e2e 用モックの `cryptography`)

## 1.1.0

### Client

- Feat: リレーの設定画面に「リレー投稿の一時保存」と「リレー由来ユーザーの整理」を追加
- Feat: 大きなファイルを自動的に分割してアップロードするように
- Fix: 管理画面のジョブキューで、実在するキューが一覧に出ず、存在しないキューが常時ゼロ表示になっていた問題を修正

### Server

- Feat: リレー経由でしか届かない投稿と投稿者をデータベースに保存せず、一定時間で破棄するように (既定では無効)。反応があった時点で通常の投稿として保存する
- Feat: リレー由来の投稿者のうち、投稿もリアクションもフォロー関係も残っていないものを定期削除する機能を追加 (既定では無効)
- Feat: 大きなファイルの分割アップロード (`drive/files/create-chunked/*`) を実装 (既定では無効)
- Feat: オブジェクトストレージ上のファイル削除をジョブキュー化。大量削除で API の応答が待たされなくなり、ストレージの不調時に再試行するように
- Feat: アセットを同梱したコンテナイメージを追加し、`docker pull` してそのまま起動できるように
- Enhance: 添付ファイルの形式判定を Misskey 本家と同等にし、`.mov` / `.heic` など 13 形式が「不明なファイル」になる問題を解消
- Fix: オブジェクトストレージを設定してもローカルに保存され続け、`/files` が 404 になる問題を修正
- Fix: リモート投稿の定期削除が、クリップ・ピン留め・お気に入り・リアクションの付いた投稿まで削除していた問題を修正
- Fix: ノートのメンション数の上限がロールの設定を参照していなかった問題を修正
- Fix: 一部の定期処理が連合配送用のキューに積まれ、配送用のワーカーを消費していた問題を修正

## 1.0.0

### Note

- Misskey 2026.6.0 / 2026.7.0 に追従。
- 本バージョンをもって drop-in 互換 (同じ DB / Redis / フロントエンドを共有したままバックエンドだけを差し替えられる状態) をベースラインとして固定する。以降、同梱フロントエンドは mk-go 独自の変更を含む。

### General

- Feat: Misskey 本家との仕様差分カタログ (`docs/divergence.md`) を追加し、意図的に本家と異なる挙動を一覧化
- Enhance: mk-go と Misskey 本家に同じリクエストを投げてレスポンスを値レベルで突き合わせる差分比較 e2e を追加
- Enhance: Playwright による e2e (370 spec) を PR ごとに実行するように。Misskey TS バックエンドに対しては upstream 追従時に実行し、spec が mk-go の挙動に引きずられていないかを検証する
- Enhance: drop-in 互換の e2e も PR ごとに実行するように (いずれもマージはブロックしない)
- Enhance: DB スキーマ・マイグレーション記録・インデックス命名の drift を CI で検出するゲートを追加
- Enhance: API 互換性マトリクスを Misskey 2026.7.0 基準で再生成
- Enhance: `make help` で全ターゲットを一覧できるように。あわせて `make check` (整形・静的解析・テスト) や `make update` (更新手順) などの常用コマンドを追加
- Enhance: セットアップ手順とアップデート手順をドキュメントに整備
- Fix: 依存ライブラリの既知の脆弱性を解消 (`golang.org/x/image`・`x/crypto`・`x/net`)

### Client

- Feat: チャットとリバーシで、リモートユーザーを相手に選べるように (mk-go は連合に対応しているが、本家フロントエンドはローカル限定として UI 側で無効化していた)
- Feat: バージョン情報で mk-go の実装バージョンを表示するように
- Feat: 管理画面のジョブキューに、ワーカー数・オートスケールの状況・ディスパッチ待ちと処理時間の統計・スケール履歴を表示するように
- Fix: 管理画面で VAPID 鍵を自動生成したあと、生成された鍵が画面に反映されない問題を修正

### Server

- Feat: OAuth 2.0 / IndieAuth プロバイダ (`/oauth/authorize`・`/oauth/decision`・`/oauth/token`) を実装
- Feat: ActivityPub のコレクションエンドポイント (outbox・followers・following・featured) を実装
- Feat: 未実装だった通知タイプ (投稿通知・ログイン・トークン作成・テスト通知・ロール付与・チャットルーム招待) を実装
- Feat: 注目の投稿 (`/api/notes/featured`・`/api/users/featured-notes`) を、リアクションとリノートの時間窓ランキングで算出するように
- Feat: Mastodon 互換の `GET /api/v1/instance/peers` を実装
- Feat: `POST /api/notes` (公開投稿の一覧取得) を実装
- Feat: ローカルのブロック・プロフィール更新・ピン留めを ActivityPub で配信するように
- Feat: リレーへの配送に LD-Signature (RsaSignature2017) を付与するように
- Feat: 実績 (achievement) のサーバー側付与基盤を追加
- Feat: 定期メンテナンス処理を cron として追加 (期限切れミュートの掃除、モデレーター全員が非アクティブな場合の招待制への自動切替、各種クリーンアップ、リモート投稿の削除)
- Feat: フォロー / ブロックの一括処理をジョブキュー化
- Feat: チャンネルミュートに期限を設定できるように
- Feat: 長期間使われていないアンテナを自動で無効化するように
- Feat: ジョブキューのワーカー数・オートスケール状況・遅延の統計を `/api/admin/queue` から取得できるように (mk-go 独自 API)
- Enhance: API のレスポンス形状・エラーコード・パラメータ検証を Misskey 本家に揃える全面監査を実施し、全 API 領域で 300 件以上の差分を解消
- Enhance: 日時を返すフィールドを本家と同じミリ秒付き ISO-8601 形式に統一
- Enhance: 一覧系エンドポイントが返す埋め込みユーザーに、フォロー / ブロック / ミュート等の関係を付けるように
- Enhance: 検索・タイムライン・アンテナで、凍結済みユーザー・ブロック中のホスト・ミュート対象を除外するように
- Enhance: 配送に失敗し続けるインスタンスを自動でサスペンドするように
- Enhance: deliver / inbox ジョブのリトライ間隔を本家と同じ指数バックオフにし、既定の試行回数を deliver=12 / inbox=8 に (従来の no-retry 挙動が必要な場合は `deliverJobMaxAttempts` / `inboxJobMaxAttempts` に 1 を指定)
- Enhance: inbox の署名検証でリモート公開鍵のパース結果をキャッシュし、受信処理を高速化
- Enhance: タイムライン取得の N+1 を削減 (関係解決のバッチ化、リアクション取得の絞り込み)
- Enhance: `note.mentions` / `note.fileIds` / `clip_favorite` / `drive_file` の各カラムにインデックスを追加
- Fix: リノート数の集計条件が本家と異なり、自分の投稿を自分でリノートした場合や bot によるリノートも加算され、逆に引用リノートが加算されない問題を修正
- Fix: `/api/antennas/create` と `/api/admin/announcements/create` が本家の必須パラメータを検証せず、不完全なリクエストを受理する問題を修正
- Fix: `/api/admin/show-user` が本家のレスポンスに無いフィールドを多数返していた問題を修正
- Fix: `/api/meta` が管理者向けの設定値 (アプリアイコン URL・シングルユーザーモード) を公開エンドポイントで返していた問題を修正
- Fix: ユーザーの `updatedAt` が API リクエストのたびに更新され、本家の「最終投稿日時」と意味が異なっていた問題を修正 (「アクティブなユーザー」の絞り込みや更新日時順の並び替えに影響)
- Fix: 引用元・返信先として埋め込まれた投稿が閲覧者の公開範囲を無視して本文ごと返っており、フォロワー限定・ダイレクトの投稿が引用や返信を介して漏れる問題を修正
- Fix: 通知・Web Push・Webhook・ストリーミングに埋め込まれる投稿にも、受信者ごとの公開範囲チェックを適用 (2 段目の引用 / 返信まで)
- Fix: `/api/notes/show` が非可視の投稿の本文を返す問題を修正
- Fix: ドライブ・クリップ・ページ・Play・ギャラリー・リスト・アンテナ・ロール・チャンネルの各一覧で、公開範囲や所有者の検証が漏れていた問題を横断的に修正
- Fix: レガシーな `/api/signin` で 2 要素認証を迂回できる問題を修正
- Fix: ドライブファイルの配信でアップロード時の MIME をそのまま返しており、細工したファイルでスクリプトが実行されうる問題を修正 (オブジェクトストレージからの直接配信も同様)
- Fix: リモートのメディア URL が API レスポンスに生のまま含まれ、閲覧者の IP アドレスが外部サーバーへ漏れる問題を修正 (メディアプロキシ経由の URL へ書き換え)
- Fix: ActivityPub inbox で Digest ヘッダによる本文の完全性検証と、署名者のホストと `actor` の一致検証を行うように (なりすまし対策)
- Fix: 取得した ActivityPub オブジェクトの id ホストを取得元ホストに束縛し、他ホストのオブジェクトを詐称できないように
- Fix: HTTP Signature の `keyId` を actor のホストに束縛し、鍵の取り違えを防ぐように
- Fix: SSRF ガードの遮断範囲を、IPv6 の未指定アドレスや NAT64 / 6to4 等の特殊用途レンジまで拡張
- Fix: API と inbox に認証前のリクエストボディ上限を追加
- Fix: 管理 API に OAuth アクセストークンのスコープ検証を導入 (モデレーターが認可したアプリが、与えていない管理操作を実行できた)
- Fix: `/api/admin/roles/users`・`/api/admin/accounts/find-by-email`・`/api/app/show`・`/api/my/apps` からメールアドレスやアプリシークレットが漏れていた問題を修正
- Fix: ストリーミングで、匿名接続が認証必須チャンネルを購読できる問題と、1 接続あたりのチャンネル数に上限が無い問題を修正
- Fix: チャンネル・ハッシュタグ・ロールタイムライン・アンテナの WebSocket チャンネルにリアルタイム投稿が一切届かない問題を修正
- Fix: アンテナの WebSocket チャンネルで所有者の検証が無く、他人のアンテナを購読できた問題を修正
- Fix: リストのタイムラインで、メンバーごとの「返信を含める」設定やメンバーの追加・削除が反映されない問題を修正
- Fix: カスタム絵文字とアナウンスの作成・更新・削除を全接続へ配信するように
- Fix: 通知ストリームにミュート / ブロック / インスタンスミュートのフィルタを適用
- Fix: 連合先からの引用投稿で引用元が表示されず本文のみになる問題を修正
- Fix: 受信した投稿の公開範囲の導出が activity の `to` / `cc` を見ておらず、公開範囲を誤判定する問題を修正
- Fix: 同じリモート投稿が重複して保存され、引用元のリノート数が二重に増える問題を修正
- Fix: 送受信する ActivityPub のオブジェクト形状と検証を本家に揃える (Person の `url` とアイコンのフォールバック、添付ファイルのサイズ、Undo / Flag の必須フィールド、受信 Follow / Update / Announce / Reject の扱いなど)
- Fix: ブロックが原因でフォローを受け入れられない場合に Reject を返すように
- Fix: サイレンス中のインスタンスからの公開投稿をホーム扱いに降格するように
- Fix: 連合を無効にしている場合に ActivityPub の各エンドポイントと inbox を 403 で塞ぐように
- Fix: nodeinfo / WebFinger / host-meta の応答内容を本家に揃える
- Fix: ホストの比較を punycode 正規化してから行うようにし、大文字混じり / IDN のホストで照合に失敗する問題を修正
- Fix: サスペンド / ブロックしたインスタンスへの配送を停止するように
- Fix: `/api/i/delete-account` がアカウントを削除しても関連データが残り、連合先に Delete を配信していなかった問題を修正
- Fix: 管理画面の設定 (`/api/admin/meta`) が保存済みの値でなく既定値を返し、保存しても巻き戻る問題を修正
- Fix: 管理画面の CAPTCHA 設定がプロバイダ別の構造を返さず、設定を保存できない問題を修正
- Fix: `/api/admin/server-info`・`/api/admin/queue`・`/api/admin/abuse-user-reports`・`/api/admin/show-user`・`/api/admin/emoji`・`/api/admin/roles` のレスポンス形状と権限チェックを本家に揃える
- Fix: モデレーターが管理者の情報を閲覧できる問題と、一覧エンドポイント経由で管理者専用フィールドを取得できる問題を修正
- Fix: 下書き・ギャラリー・ページ・Play・クリップで、添付ファイルが解決されない・`isLiked` が欠ける・更新パラメータが無視される問題を修正
- Fix: ロール・カスタム絵文字・アバターデコレーションのレスポンスが内部モデルのままで、必要なフィールドを欠いていた問題を修正
- Fix: チャットのルーム参加に招待を必須化し、メンバー以外がルームの発言やメンバー一覧を読める問題を修正
- Fix: チャットの入力検証・リアクション・既読・ページネーション・権限を本家に揃える
- Fix: `/api/users/show` が凍結済みユーザーを非モデレーターにも返す問題を修正
- Fix: `/api/users/notes` の `withReplies` の既定値が本家と逆だった問題を修正
- Fix: `/api/i/update` が `alsoKnownAs` やフォロー / フォロワー一覧の公開範囲を無視する問題を修正
- Fix: `/api/i/notifications-grouped` がグループ化されていない結果を返す問題を修正
- Fix: `/api/charts/*` の `offset` の解釈が本家と異なり、集計窓の境界がずれる問題を修正
- Fix: リアクションで、投稿の受け入れ設定 (いいねのみ等)・センシティブな絵文字・ロール制限・メディアサイレンスが無視される問題を修正
- Fix: 検索 (`/api/notes/search`・`/api/users/search`・`/api/notes/search-by-tag`) の条件と並び順を本家に揃える
- Fix: スレッドミュートが保存されず機能していなかった問題を修正
- Fix: `/api/notes/polls/recommendation`・`/api/notes/clips` が常に空配列を返すスタブだった問題を実装で解消
- Fix: モデレーター / 管理者が他人の投稿を削除できない問題を修正
- Fix: ロールのキャッシュが期限切れの割り当てを延命し、期限後もロールが有効なままになる問題を修正
- Fix: 複数プロセス構成でインスタンス設定の変更が他プロセスに伝播しない問題を修正
- Fix: Misskey TS が作成した DB に対してマイグレーションが途中で停止する問題を修正 (2026.5.0 以降の TS 製 DB からの切替が完走しなかった)
- Fix: mk-go のマイグレーション記録が TypeORM の形式と食い違い、Misskey TS へ戻したときにマイグレーションが再実行される問題を修正
- Fix: mk-go でのみ作成されるカラムに依存していた箇所を外し、Misskey TS 製の DB でも動作するように
- Fix: 同じ定義のインデックスが mk-go 名と Misskey TS 名で二重に作成される問題を修正
- Fix: `useObjectStorage` を有効にしたインスタンスで、S3 移行前に保存されたローカルファイルへのアクセスが 404 になる問題を修正
- Fix: Misskey TS から移行した直後に、既に終了していたアンケートの終了通知が一斉に発火する問題を修正

## 0.9.2

### General

- Feat: Misskey 本家と mk-go の API 互換性マトリクスを自動生成するツールを追加
- Enhance: API 応答の shape drift を CI で検出するゲートを導入

### Server

- Feat: グループチャットの連合に対応 (招待の送受信と Accept / Reject、ルームメッセージの送受信、退出の同期)
- Feat: リモートアカウントの自己削除 (Delete) を処理し、tombstone 化とカスケード削除を行うように
- Feat: `/api/fetch-external-resources`・`/api/drive/files/upload-from-url`・`/api/notifications/create`・カスタム絵文字の zip エクスポート・`/api/hashtags/users` を実装
- Feat: `/miauth/:session/check` に対応し、サードパーティクライアントからのログインを可能に
- Feat: 管理画面のジョブキューダッシュボードを整備 (キューごとのメモリ / 接続数 / 稼働時間、completed / failed ジョブの一覧と作成・処理時刻、mk-go が扱わないキューの非表示、ユーザー詳細のサインイン履歴 / ロール割り当て表示)
- Enhance: 各 API のレスポンス形状を Misskey 本家に整合
- Enhance: エラー ID・HTTP ステータス・ページネーション上限・権限 / secure の扱いを Misskey 本家に合わせて整合
- Enhance: ハッシュタグの抽出を MFM パーサベースに変更
- Enhance: タイムライン取得を高速化 (note hydration の batch 化、添付ファイルの folder / owner 解決の batch 化、デフォルトロールポリシーの共有キャッシュ化)
- Enhance: 1 ページ目のタイムライン応答を viewer ごとに短時間キャッシュするオプションを追加 (既定で無効)
- Enhance: ジョブキューの挙動を改善 (completed / failed の保持設定、Retry / Scheduled の分離、重複 Like の冪等化、配列でラップされた inbound activity の許容、キューごとの既定並列度の調整)
- Fix: サードパーティクライアント (Miria など) で、プロフィール・リアクション・リスト等のタブがレスポンス形状の不一致でクラッシュする問題を修正
- Fix: データエクスポート完了通知の `exportedEntity` が不正な値になり、通知一覧の取得が失敗する問題を修正
- Fix: 投稿通知を設定したユーザーへの返信がタイムラインから除外される問題を修正
- Fix: 実績の獲得 (achievementEarned) 通知が発火しない問題を修正
- Fix: プロフィール更新時にタグが空だと更新全体が失敗する問題を修正
- Fix: 連合インスタンス一覧の blocked / silenced フィルタと並び順を Misskey 本家に合わせて修正
- Fix: フォロー / アンフォローがストリームのフォロー関係に即時反映されない問題を修正
- Fix: `/api/users/reactions` の公開範囲フィルタと、リモートユーザーでのエラーを修正
- Fix: `/api/users/lists/show` で非公開のリストが他者に露出する問題を修正

## 0.9.1 以前

### Note

- リリース単位ではなく Phase 単位で開発していた期間。個別の変更は GitHub の issue / PR に記録されているため、ここでは主な成果のみをまとめる。
- Misskey 2026.5.4 に追従。

### General

- Feat: Misskey TS インスタンスとの drop-in 互換を検証する e2e 基盤を整備し (pytest / Cypress / Playwright)、nightly CI で実行するように
- Feat: 本家との差分を追跡するドキュメント運用を開始 (`docs/update/`)

### Server

- Feat: HTTP サーバー・DB / Redis 接続・設定ローダー・マイグレーション等の基盤を構築
- Feat: ユーザー・投稿・タイムライン・ドライブ・フォロー・リアクション・通知を実装
- Feat: WebSocket ストリーミングの全チャンネルを実装
- Feat: ActivityPub の送受信を実装 (Inbox・Deliver・Renderer・Resolver・HTTP Signature)
- Feat: ジョブキュー・検索 (Meilisearch / SQL フォールバック)・チャート・管理 API を実装
- Feat: TOTP による 2 要素認証・パスワードリセット・MiAuth・アプリ API を実装
- Feat: HTTP Signature の Ed25519 (FEP-521a Multikey) による署名・検証に対応 (Misskey 本家に先行する mk-go 独自実装、既存の RSA 鍵と併用)
- Feat: 受信する ActivityPub アクティビティの LD-Signature (RsaSignature2017) 検証を実装
- Feat: リモートユーザーの投稿数 / フォロー数 / フォロワー数を連合元から取得して表示するように (mk-go 独自)
- Enhance: ジョブキューのドライバを mkq に移行し、既定ドライバに
- Enhance: inbox の署名検証をワーカー側に移し、受信スループットを Misskey TS 比 2.6-2.8 倍に
- Enhance: 一覧系エンドポイントのページネーションを整理し、`sinceDate` / `untilDate` を全 61 ハンドラで受け付けるように
- Fix: Playwright / drop-in e2e で検出した Misskey 本家との差分 40 件以上を解消
- Fix: 遅延配送されたリモート投稿の投稿日時が受信時刻になる問題を修正
- Fix: カスタム絵文字のアニメーションがメディアプロキシで静止画化される問題を修正
- Fix: URL プレビューで Shift_JIS / EUC-JP / ISO-2022-JP のページが文字化けする問題を修正
- Fix: リモートユーザーのアクティビティタブでヒートマップが空になり、投稿数の折れ線が負方向にのみ動く問題を修正
