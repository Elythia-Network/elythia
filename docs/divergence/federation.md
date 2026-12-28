# 純正 Misskey との差分: ActivityPub (連合)

[差分カタログの目次](../divergence.md) にある分類と基準 (Elythia と追従している本家の版) は、このファイルにも当てはまる。

## 3. ActivityPub

### 3-3a. リモート actor の `suspended` を読む (Elythia 独自)

**upstream は読まない。** `ApPersonService` / `type.ts` に `suspended` の参照は無く、
`ApRendererService` も出力しない。Elythia は**読むだけ**で、こちらからは出さない
(`RenderPerson` は設定しないので wire shape は変わらない。`TestRenderPerson_SuspendedIsNeverEmitted`
で固定)。

**理由は、凍結したときの合図がファミリーで違うこと。**

| 発信元 | 凍結したときの合図 | 読まないと起きること |
|---|---|---|
| Misskey 系 | `Delete` を送る (`UserSuspendService.postSuspend` が `renderDelete` をフォロー関係の sharedInbox へ) | `isDeleted = true` になる (対処済み) |
| Mastodon 系 | actor に `toot:suspended` を立てて `Update(Actor)` を push + collections が 403 | **何も起きない** |

**結末は Misskey 系と同じにはならない。** 立つ列も残るデータも違う:

| | Misskey 系 (`Delete` 受信) | Mastodon 系 (この機能) |
|---|---|---|
| 立つ列 | `isDeleted` | `isSuspended` |
| ノート・ドライブ・following 行 | **削除される** | 残る (読み取り時に隠れるだけ) |
| 保留中のフォローリクエスト | 残る | **残る** (`cleanupSuspendedUserRelations` は admin 経路だけが呼ぶ) |
| その人宛のローカル利用者の返信・リノート | 表示されたまま | **timeline から消える** |

最後の行は方向が逆になる。`applySuspendedAuthorExclusion` が見るのは `isSuspended` だけで
`isDeleted` を見ないため、**この経路のほうが巻き添えが大きい**。つまり
「リモートの moderation 判断が、こちらの利用者が書いたノートの表示可否を決める」経路が
新しくできる。データは消えないので凍結を解けば戻るが、下記の制約がある。
凍結している間に、ほかの人のリノートや引用から辿った投稿は取り込まない (本家の
`createNote` と同じ)。その分は解除しても自動では埋まらず、次に辿ったときに取り込む。
引用した側の投稿は、引用を外して取り込む (本家は引用した側も取り込まない)。外れた引用は、解除した後も繋がらない。

**自己申告に限られる。** actor document を出したホストと `actor.id` のホストの一致は
`fetchActor` が必須にしているので、第三者が他人に `suspended` を付けることはできない。

**凍結の由来を持つので、モデレーターの判断はリモートに巻き戻らない** (#2973)。
`user_suspension_origin` に `local` / `remote` を記録する。**Mastodon を出発点にしつつ、
解除側も記録する点だけ厳しくしてある** — Mastodon の `unsuspend!` は
`suspension_origin` を `nil` に戻すので、モデレーターが解除しても発信元が立て直せば
再凍結される。Elythia は解除も `local` として刻むので、その巻き戻しが起きない
(この乖離の目的がまさにそこなので、原典より厳しい側に倒している)。判定の骨格は
`ProcessAccountService#set_suspension!` と同じ:

- モデレーターが凍結・解除した行 (`local`) には**触らない**
- こちらが actor を見て凍結した行 (`remote`) は、発信元の解除にも**追従する** (two-way)
- **記録が無い行は `local` 扱い** — この表より前から凍結されている行をリモートに解除
  させないため。誤って `local` にしてもモデレーターが手で戻せるが、逆は回復しにくい
- **由来を記録できないなら凍結もしない** (未配線 / 書き込み失敗)。記録の無い凍結は
  次の refresh で「由来不明 = local」になり、解除できるかどうかが運任せになる
- **由来の読み取りが失敗したら触らない** — 「記録が無い」と取り違えると、接続断の
  瞬間にモデレーターの判断を上書きしうる

**`user` に列を足さず別テーブルにしてある** (`relay_observed_user` / `signup_application`
と同じ判断)。TS は未知の列も無視するので列追加でも復路は壊れないが、別テーブルなら
TS 側から一切見えない。自動での変更は moderation log に載らないので `slog.Info` を出す。

**drop-in で往復すると、`remote` の行だけ古くなる。** TS は由来を知らないので、TS 稼働中に
モデレーターが「発信元がまだ凍結を主張しているリモート利用者」を解除し、その後 Elythia へ
戻すと、行は `remote` のままなので**次の refresh で再凍結される**。`local` が付いている行は
守られるので、影響は「こちらが actor を見て凍結した行」に限られる。

**読めない形は `false` に倒す** (`APLenientBool`)。`APTruthyBool` だと `[]` / `{"a":1}` /
`"maybe"` のような壊れた値が `true` になり、**誤って凍結する** (差が出る入力を実測で確認)。
真と読むのは PostgreSQL の boolean 入力構文 (`"true"` / `"yes"` / `1` など) なので、
実際に `suspended` を出す Mastodon が送る素の JSON `true` より広い。片方向で巻き戻せない
操作としては広い側だが、コードベースの他の AP boolean (`isCat` / `discoverable`) と
判定を揃えてある。

**キー名だけで読み、`@context` は見ない。** 他の AP boolean も同じで、upstream も同じ。
意味の衝突が無いことを Mastodon (凍結時のみ出力) / Akkoma (出力なし) / Misskey (参照なし)
で確認した。Pleroma / GoToSocial は未確認。

### 3-4. リモート note と antenna

**upstream は載せる。** `ApInboxService` の Announce 経路は `fromRelay` 分岐で
renote を作らずに publish するが、その手前で `apNoteService.resolveNote(target)`
を呼ぶため `ApNoteService.createNote` -> `noteCreateService.create` ->
`addNoteToAntennas` (無条件) を通る。Create 転送型のリレーも同じく
`NoteCreateService` を通る。ただし `fetchNote(uri)` で既知なら早期 return する
ので、載るのは初回観測時だけ。

**Elythia はリレー経由だけ外す** (#2743)。直接配送の inbound Create / Announce は
載せる。判定は 2 系統あり、どちらか一方でもリレーなら発火させない。

| 形態 | 判定 |
|---|---|
| Misskey 系リレー (リレー actor 自身が Announce) | `handleAnnounce` の `viaRelay` (announcer が relay actor か) |
| Mastodon 系リレー (元の Create / Announce を転送、署名だけリレー) | `isRelayDelivery(signer)` |

外す理由は 2 つ。

1. **`enableEphemeralRelayNotes` が有効なとき、リレー投稿は DB に行を持たない**
   (Redis に TTL 付きで置く、#2332)。antenna service は ephemeral note を
   **あえて materialize しない**方針なので DB が膨らむことはないが、
   `pushNote` は先に走るため **DB から引けない ID が antenna の ZSET (上限
   200) を埋める**。読み取り側は DB しか見ないので、幽霊 ID のぶんだけ本来
   載る note が押し出される (#2719 と同じ構造)。**この設定は既定 `false`**
2. 量が最も多いのがこの経路。`ListAllActive` は #2752 でキャッシュしたので DB
   クエリは消えたが、`matchNote` はアクティブ antenna 全件に対して評価され、
   ヒットすれば Redis への push が走る。リレーの firehose 全量に載せると
   コストが読めない

したがって既定構成では 2 番目だけが理由になる。**リレー投稿を antenna で拾いたい
運用がある場合は、この判断を見直す余地がある。**

inbound Announce では **renote 行に加えてブースト対象 (target) も** antenna に
渡す (#2751)。renote は text を持たないので、target を渡さないとキーワード指定
または `withFile` の antenna は 1 件もマッチしない。upstream も
`ApInboxService.ts:329` が `resolveNote(target)` 経由で target を
`NoteCreateService` に通すので同じ。

target 側には**新規に取り込んだときだけ**という gate がある (upstream も既知の
note では `createNote` を通らない)。無条件だと再ブーストのたびに古い note が
antenna に湧く。あわせてローカル note は対象外にする (作成時に既に通っている)。

**target が `public` / `home` のときだけ載せる。** 作者本人の followers note の
ブースト (#3520 で取り込むようにした) でも、target は antenna に渡さない。
Elythia の antenna の可視性判定は、followers note でも mention されていれば通す
ので (#2106 N27)、crafted Announce が配送されていない followers note を antenna に
載せる入口になるため。upstream は `checkHitAntenna` が、作者をフォローしている
antenna の持ち主と作者本人の antenna に載せる。相手が Misskey なら followers note
を取得させないので、この形で target が新規に取り込まれることはほぼ無い。相手が
Mastodon なら、署名付きの取得に followers-only の投稿を返すことがあるので、
upstream では載り Elythia では載らない取りこぼしになる。

**この gate は「他の経路で先に DB へ入った note」を全部落とす。** upstream では
それらの経路も `resolveNote` → `createNote` → `NoteCreateService.create` を通り、
`addNoteToAntennas` は `silent` の外にあるので**その時点で antenna に載っている**。
Elythia で載らないまま残るのは、次の経路で先に取り込まれた note がブーストされた
場合:

- リレー配送 (上記の方針で antenna に載せていない)
- featured collection の取り込み
- 他 note の reply / quote target としての解決
- `Add` (pin) の対象解決 — upstream も `resolveNote` なので同型
- `/api/ap/show` などの手動解決
- **`Like` / `Undo(Like)` / `Undo(Announce)` の対象解決** — ここは Elythia 固有。
  upstream は Like で未知 note を DB に作らない (`fetchNote`) ので、後続の
  Announce が `resolveNote` → `createNote` → antenna を通る。Elythia は Like の
  時点で行ができるため、後続の Announce では `created=false` になり載らない。
  Like は Announce より高頻度なので、実効の取りこぼしは他の入口より大きい。
  **`meta."rejectUnrelatedNotes"` が有効 (既定) なら、`Like` / `Undo(Like)` は未知 note を
  取りに行かず、`Undo(Announce)` はこのサーバーの誰かがフォローしている人のときだけ取りに行く**
  (#4436、[3-12](#3-12-関係の無いサーバーから届いた投稿を受け取らない-elythia-独自4433))
  ので、取りこぼしは主に設定を切ったときに起きる

数え方は「`ResolveNote` が既存行を返しうる入口」= `grep 'ResolveNote(' internal/`
の非テスト call site。リレー以外は upstream でも antenna に載る経路なので、
**差は「その入口で載せていない」ことと掛け算になる**。

なお inbound Create / Announce **以外**の取り込み経路 (featured collection、
reply / quote target の解決、`/api/ap/show`) でも antenna に載せない。これは
fanout hook と同じ扱いで、過去の note が突然 antenna に湧くのを避けるため。

Mastodon 系リレーが転送した Announce は、**従来どおり renote を作って timeline
には流れる**。antenna に載せないだけで、renote 抑止の判定は変えていない。

### 3-1. reversi / chat の連合まわり

cherrypick 由来の拡張が中心。比較のため関連する upstream 標準機能も併記する。

| 項目 | 実装 | 内容 |
|---|---|---|
| **reversi 連合対戦** | `core/reversi/federation.go` | 固定 `GameTypeUUID = 1c086295-...` を持つ独自 AP object `{type:"Game", game_type_uuid, extent_flags, game_state{...}}`。`game_state.type` は settings / ready_states / putstone |
| reversi 盤面 CRC32 | `core/reversi/game.go` / `service.go` / `api/reversi/handler.go` | DB カラムと `reversi/verify` は **upstream 標準** (`MiReversiGame.crc32`)。ただし **packed game に `crc32` を載せるのは Elythia (cherrypick 系統) 側の拡張** — upstream の `ReversiGameEntityService.packDetail` / json-schema には無い |
| reversi の pack 粒度 | `api/reversi/handler.go` | upstream の `reversi/games` は Lite (`packLiteMany`、`form1`/`form2`/`logs`/`map` を含まない) を返すが、Elythia は cherrypick 系統 + 連合拡張を持つため**全 endpoint で Detailed 相当の `packGame` を共有**する (#2106 L15)。上記 crc32 と併せて reversi は vanilla golden gate の対象外 ([shape-drift.md](../shape-drift.md)) |
| reversi 受信 dispatch | `core/federation/reversi_inbox.go` | `invite` / `join` / `leave` を受信。Invite 受信時にローカル game 行を自動作成、session→gameID は Redis mapping。**招待を受ける側は純正 frontend でも表示できる**ので、fork 側の変更は招待を出す側 (対戦相手選択) のみ (#2270) |
| `reversiVersion` (nodeinfo) | `api/nodeinfo/handler.go` | CherryPick 側がメジャーバージョン一致で連合可否を判定するため 1.1.x を維持 |
| **1-on-1 chat 連合** | `activitypub/renderer.go` / `core/chat/service.go` | DM を `Create + Note(_misskey_talk: true)` で配送。未対応実装では単なる Note として黙殺される設計。**純正は `core/ChatService.ts:381-384` で remote 配送がコメントアウトされており federation しない**ため、純正 frontend は remote を一律ブロックしていた (fork 側で解禁、#2270) |
| **group chat room 連合** | `activitypub/renderer.go` / `core/federation/chat_room_inbox.go` | chat room を AP `Group` object (`https://host/chat/rooms/{id}`) として Invite / Accept / Reject / Remove。room owner が local の場合のみ Invite を署名配送する (remote owner の room は秘密鍵が無い)。**room の身元は URI (#2994)** — `chat_room` に `host` / `uri` を足し、リモート room の行の `id` はこちらで採番する。upstream の `MiChatRoom` は `@PrimaryColumn() id` なので PK は変えられず、`(id, host)` の複合キーにもできない (`host` が NULL のままでは PK に入れられず、複合 FK は `MATCH SIMPLE` で NULL を素通りするのでローカル room だけ整合性が消える)。`note.uri` / `chat_message.uri` と同じ列の足し方なので drop-in は壊れない |
| chat の連合の添付とカスタム絵文字 | `activitypub/renderer.go` (`setChatMessageBody`) / `core/chat/service.go` (`storeRemoteAttachment`) / `core/federation/processor_chat.go` (`chatAttachment`) | **CherryPick 系と同じ形** (#4624)。1-on-1 と room の両方で、添付を `Document` 1 件の `attachment` に、本文のカスタム絵文字を `tag` に載せて送る (`localOnly` の絵文字は載せない)。**送るとき**: 添付か絵文字を DB から読めなければ、欠けたまま送らずに失敗とする (1-on-1 は `isDeliverFailed`、room はログだけ)。添付の行が既に消えていれば本文だけを送り、本文も無ければ失敗とする。CherryPick 系は、行が消えていれば添付を黙って落とし、本文が無くても送る。**受けるとき**: `chat_message` は添付を 1 件しか持てないので、使える形の最初の 1 件だけを保存する (CherryPick 系は先頭の要素だけを見て、配列でなければ読まない)。行の作り方・再利用・URL の検査・メディアサイレンスのセンシティブはノートの添付と同じ。添付の行を DB に書けなかったときと、印を付けられなかったときは、保存せずに受信をやり直す (ノートは添付を落とすか、CW で畳む)。[連合のルール](#3-5-連合のルール-elythia-独自) は投稿に対する設定で、chat には本文と同じく添付にも当てない。受け取らないメッセージ (ブロック・`chatScope`・ロール・room のメンバーでない・取り込み済み) では、添付を取りに行かず、行も作らない。リレーが転送した `Create` の添付は読まない。届いた `tag` のカスタム絵文字は、ノートと同じ検査と上限で送り手のホストのものとして取り込む (#4638)。取り込むのは添付と同じく受け取ると決めてからで、取り込めなくてもメッセージは受け取る。画面は、相手のメッセージの絵文字を相手のサーバーのものとして `/emoji/<名前>@<ホスト>.webp` から表示する (本家は自分のサーバーの同じ名前の絵文字を探す)。応答に絵文字の一覧を持たないので、ノートと違い、メディアサイレンスのホストの絵文字も画像で出る。`/emoji/` は、無い絵文字の応答をキャッシュさせず (後から取り込むため)、名前の `+` も通す (本家は 1 日キャッシュし、`+` は 404) |
| `_misskey_canChat` | `activitypub/types.go` / `core/federation/resolver_actor.go` / `resolver_actor_refresh.go` | chat 連合の capability flag。欠落時は everyone 扱い (chat 非対応実装を "none" に倒すと送信前 reject で UX が悪化するため、安全側ではなく寛容側に倒す判断)。`false` は `user.chatScope = "none"` に落とし、fork frontend はこれを見て「相手が受け付けない」表示にする |
| `_misskey_makeNotesFollowersOnlyBefore` / `_misskey_makeNotesHiddenBefore` | `activitypub/types.go` (`APOptionalInt`) / `core/federation/resolver_actor.go` (`remoteNoteCutoff`) / `resolver_actor_refresh.go` | 本家 2026.12.0 と同じく、作るときと更新するときに保存し、無ければ NULL にする (#4415)。**整数として読めない値 (`false`、数でない文字列、object など) と、列 (integer) に収まらない値は、NULL として扱う。** 本家はそのまま列へ書こうとして、actor の保存ごと失敗する。0 にすると「作成から 0 秒で隠す」= その人のノートを全部隠す意味になるので、読めない値を 0 には倒さない。小数は `APLenientInt` と同じく 0 の方向へ切り捨てて読む (本家は列へ書けずに失敗する)。`_misskey_requireSigninToViewContents` は他の `_misskey_*` の真偽値と同じ読み方 (`"true"` も true) |

### 3-2. Ed25519 / FEP-521a (Elythia 独自)

| 項目 | 実装 | 内容 |
|---|---|---|
| Multikey encode/decode | `activitypub/multikey.go` | `z` + base58btc(`0xed 0x01` ‖ 32 byte) の FEP-521a / W3C VC Data Integrity 形式 |
| `assertionMethod[]` 出力 | `activitypub/renderer.go` | Ed25519 鍵を持つ local user に `#ed25519-key` fragment の Multikey を expose |
| 受信側 capability 判定 | `core/federation/deliver_service.go` | `user_publickey_extra` に Ed25519 行があれば Ed25519 署名。未配線 / DB error / 行なしは**すべて RSA へ安全側 fallback**。TTL 5min cache + singleflight |

e2e は `make dropin-fedibird-test` (Fedibird-like mock との双方向 Ed25519 verify)。

### 3-3. その他

| 項目 | 実装 | 分類 |
|---|---|---|
| 受信したノートの引用先が、ローカルの localOnly のノートのとき | `core/federation/resolver_note.go` (`resolveQuoteURI`)、`core/federation/resolver_note_ingest.go` | **経路で分かれる。** inbox の処理から辿る取り込み (受けた Create のノート、Announce の対象、そこから辿る引用先など) では、引用先を確かめる段階で拒否し、外側のノートごと取り込まない (恒久の拒否として捨てる。ローカル専用アカウントの扱いと同じ道を通る)。inbox を通らない取り込み (`ap/show` など) では、引用を外して外側のノートを取り込む。upstream は経路に関わらず引用を外して取り込む。引用先がリモートのノートで、それがローカルの localOnly のノート (や、送り手から見えないローカルのノート) への返信のときは、どちらの経路でも upstream と同じく引用を外して外側のノートを取り込む。どちらの経路でも、localOnly のノートが引用先として繋がることは無い |
| 投稿の削除と、利用者の凍結・削除の Delete の配送先 | `core/federation/note_delete_delivery_hook.go`、`core/federation/user_moderation_delivery_hook.go`、`repository/user.go` (`ListRelatedRemoteInboxes`) | **upstream とほぼ同等** (#4432)。投稿の削除 (public / home / followers) は、フォロワー・メンション先・引用元やリノート元の作者・その投稿を renote / reply したリモートの利用者に配る (upstream の `getMentionedRemoteUsers` と同じ範囲)。リレーへは、public の投稿と、編集したことのある home の投稿 (編集で公開範囲が変わるのは public → home だけで、その投稿にもリレーへ Update を流している。最初から home で作って編集した投稿とは見分けられないので、それにも送る) だけを送る。upstream の `deliverToConcerned` は公開範囲を問わずリレーへ送るが、リレーは公開宛てで配り直すので、一度も流していない home / followers の投稿の URI を加盟する全サーバーへ知らせることになるため絞った。純粋なリノートの Undo(Announce) (Elythia は Announce をリレーへ流していない) と、プラグインが配送先を絞った投稿 (Create も流していない。直接の宛先も、外したホストへは送らない。プラグインの照会に失敗したときは、直接の宛先には絞らずに送り、リレーには送らない) もリレーへ送らない。specified は宛先とメンション先だけ (以前から。upstream は specified でもフォロワーとリレーに送るが、宛先でない相手に DM の URI を見せない)。利用者の凍結・削除・凍結の解除は、このサーバーの誰かとフォロー関係 (どちら向きでも) のあるリモートの利用者の inbox (sharedInbox を優先) に配る。upstream はフォロー関係の行の sharedInbox だけを使い、sharedInbox の無い相手には届けないが、Elythia は個別の inbox にも届ける。**以前の Elythia は、どちらも DB に一度でも現れた全リモートの利用者へ配っていた** (ap/show で取り込んだだけのサーバーにも削除を届けるため)。本番 (2026-12) では既知のサーバー 1,227 のほとんどが関係の無いサーバーで、止まっている・受け付けないサーバーへの配送が worker を埋め、他の配送を詰まらせるのでやめた。ap/show で取り込んだだけのサーバーには削除が届かない (取り直せば 404 / 410 になる) |
| 配送停止のソフトウェア (`deliverSuspendedSoftware`) の名前の比べ方 | `core/federation/suspended.go` (`MatchSuspendedSoftware`) | **大文字と小文字を区別しない** (#3558)。upstream の `UtilityService.isDeliverSuspendedSoftware` は `x.software === software.softwareName` の完全一致だが、相手の `softwareName` は保存の時点で小文字にしているので (upstream も同じ)、管理者が `Mastodon` と書いた設定は upstream ではどの相手にも当たらない。Elythia は以前から区別せずに比べており、その設定を黙って無効にしないよう残す。**バージョンの範囲は upstream と同じ** — `semver.satisfies(version, range, { includePrerelease: true })` (npm の `semver` 7.8.5) を `internal/misc/semverrange` に移して判定し、semver として読めないバージョンや範囲は当たらない (#3558 より前は完全一致と前方一致だけだった。`2.6.3` が `2.6.3-beta1` に当たっていたような設定は当たらなくなる。`3.10` は x-range なので `3.10.4` に引き続き当たる)。**例外は 1 つだけ**: **`*` は semver として読めないバージョン (`2024.08` など) にも当てる** — upstream は読めないバージョンには `*` も当てないが、以前の Elythia は「全バージョン」として当てており、既存の設定を黙って効かなくしない。空の範囲は upstream と同じく全バージョン (semver として読めるもの) に当たる (以前の Elythia は当てていなかった。TS 版の「名前だけ入れて範囲を空にした」設定を移行しても配送停止が外れないよう、upstream に揃えた)。範囲の前後の空白は JS の `trim()` と同じ集合で除く。**設定の読み方は配送と表示で同じ** (`model.ParseSuspendedSoftware`。読めない要素だけを飛ばす)。設定は判定のたびに meta から読む |
| `RemoteStatsFetcher` | `core/federation/remote_stats.go` | **Elythia 独自**。remote user の notesCount / followersCount / followingCount を origin の `/api/users/show` から取得。LRU 10000 / positive TTL 1h / negative 5min、SSRF guard 経由、失敗時 silent fallback。単体の `users/show` が待つのは 2 秒までで、間に合わなければ自分のサーバーで観測した値を返し、取得は裏で続けてキャッシュに積む。応答しなかったホストには 5 分間取りに行かない (#4557)。差し替えるのは単体の `users/show` と、`users/followers` / `users/following` に埋め込む利用者 (#1146)。差し替えた値にもカウントの公開範囲のゲート (`GateCountVisibility`) を掛け直す |
| inbox admission | `activitypub/inbox_admission.go` | **upstream と同等** (`ActivityPubServerService.inbox` も 4 header 要求 + Host 一致 + SHA-256 照合を実施)。Elythia 固有なのは body 照合を定数時間比較にしている点のみ |
| 転送 activity の LD-Signature 検証と compact | `core/federation/ld_signature_verifier.go` / `queue/processors/inbox.go` (`authorizeActor`) | **upstream と同等** (`InboxProcessorService.process`)。HTTP 署名者と `actor` が食い違う転送経路では、`signature` を外して upstream と同じ `CONTEXT` (`ld.InboxCompactContext`) へ compact し、**compact 後の文書で検証して、その文書を handler へ渡す**。以前の Elythia は compact せず生 body を検証・処理していたため、**署名が覆っていないキーを転送者が足せた** — AS2 context は `"@vocab": "_:"` なので、context で定義されていない語 (Mastodon の文書に足した `_misskey_content` / `_misskey_summary` / `quoteUrl` など) は URDNA2015 で blank node 述語になって捨てられ、署名に含まれない。handler は生の JSON キーを読むので、Mastodon 利用者の署名付き Create / Update に `_misskey_content` を足して自分の HTTP 署名で転送するだけで、**その利用者名義のノート本文を偽造・書き換えできた**。compact は RDF として同値な変形なので、検証を compact 後の文書に掛けることで、文書の triple が署名されたものと同じであることを検証そのものが保証する。**triple にならない文を持つ文書は、検証の失敗にする** (`ld.Processor.NormalizeStrict`)。署名が覆うのは triple だけなので、未定義語 (blank node の述語)、相対 IRI の node やその参照、妥当でない言語タグの値は、足しても署名の値が変わらず、compact もそれらを残す。upstream は jsonld.js の正規化を safe mode で行い、同じ文書を検証の失敗にする。Elythia は形を数え上げず、文書が持つ文の数と、できた triple の数を比べる。あわせて、compact する前の文書にも同じ検査を掛け、compact 後の文書に `@` で始まるキー (最上位の `@context` と、値・リストに要る `@value` / `@language` / `@list` を除く) が残っていれば拒否する — 署名が覆わない述語の名前は compact でそのまま出力のキーになるので、`_:@context` のような名前で、検証のときにだけ解釈される入れ子の `@context` を作れるため。**upstream より広く拒否する形がある**: (1) Elythia の JSON-LD 実装 (json-gold) は、`http://` / `https://` で始まり URL として妥当でない IRI (データ型、node の id、参照) を持つ文を triple にしないので、そういう文を持つ文書を拒否する (upstream は絶対 IRI なら triple にして署名に含める)。Elythia が署名した文書でも同じ。(2) context で定義されていない型 (`type` の値が blank node になるもの) を持つ文書。triple にはなるが、正規化が blank node のラベルを付け替えるので名前が署名に入らず、別の未定義の名前に書き換えられる。Elythia は型を大文字小文字を区別せずに振り分けるので、`delete` のような名前に読み替えられる (upstream は区別して比べるので、届くのは `CONTEXT` に無い型名だけ)。(3) 値が空配列の未定義の述語 (落ちる文は無いが、キーの名前だけが残る)。(4) 値や、プロパティを持つ node に `@index` / `@direction` を付けた文書 (どちらも署名に入らず、compact 後の文書にキーとして残る)。**triple の集合が同じなら、JSON の木の形は問わない。** 転送者は署名された内容を足せないが、置き方は変えられる: 同じ `@id` の node を 2 か所に分けて書く、同じ値を 2 回書いて配列にする、多値の順序を変える、型付きの値と素の値を入れ替える、定義された述語に空の配列を付ける。これで、署名された単一の値 (CW、本文、`sensitive` など) を handler が読めない形にできる (読めない `sensitive` は true に倒れる)。upstream の検証も triple の集合しか見ない。**upstream と同じく、CONTEXT に無い語は完全 IRI で残って読めなくなる** (Mastodon の `toot:blurhash` / `toot:focalPoint` など。Elythia の送信用 context が `misskey:quoteUrl` に割り当てている `quoteUrl` も、upstream の `as:quoteUrl` とは別 IRI なので残らない — 引用は `_misskey_quote` でも届く)。**通常経路 (署名者 == actor) は生 body のまま** — HTTP 署名の digest が body 全体を覆うので不要で、upstream もこの経路では compact しない。**forbidden directive の検査は compact 後の文書にも掛ける** — 生の文書の検査はキー名しか見ないので、inline context で `"g": "@graph"` / `"inc": "@included"` と別名を付けると素通りするが、compact がそれを `@graph` / `@included` に戻す (upstream も compact 後に検査する)。**HTTP 署名ヘッダの無い legacy 経路も、LD-Signature を検証したら compact 後の文書を渡す** (Elythia 独自の経路で upstream に対応物は無い。本番の inbox handler は Signature ヘッダを必須にして Headers を詰めるので到達しないが、検証済みとして扱う以上は生 body を渡さない)。**残る差 (#2106 L49)**: Elythia の loader は preload 済みの 3 context (AS2 / security v1 / identity v1) しか解決せず fetch しないので、それ以外の remote context を参照する転送 activity は compact 段で `ErrCacheFrozen` になり拒否される (upstream は fetch して受理する)。あわせて freeze を compact の**前**に置いている (upstream は compact の後。fetch しない以上結果は同じで、将来 fetch を足したときに compact が無防備に fetch しないようにするため)。**検証の重さの縛り方は違う。** upstream は 2026.12.0 から検証を 5 秒の締め切りで打ち切る。Elythia は検証の計算そのものには締め切りを置かず、正規化の作業量を見積もって、上限を超える文書を検証の前に拒否する (#4400、#4402、#4403。見積もりで正当な投票を拒否していたのは #4401 で直した) |
| 軽量 JSON-LD 正規化 | `activitypub/jsonld.go` | Elythia 独自実装。json-gold のフルパイプラインを避け、Mastodon 系 prefix / IRI 直記述 / type 配列 / 言語マップを canonical 短形式に揃える。CherryPick group chat 用 `@context` は破棄せず保持 |
| Collection unroll 制限 | `core/federation/processor.go` | 安全側。深さ 1、item の host 一致を要求 (spoofing 防止)、URI 文字列 item は fetch 増幅回避で skip |
| 受信したノートの DB に無いメンション先・宛先の actor | `core/federation/resolver_tags.go` (`fetchUnknownMentionActors`) | **upstream と同じく取りに行く (上限付き)** (#3330)。upstream は Mention tag の href (`ApMentionService.extractApMentions`) と `to` / `cc` から public と投稿者の followers を除いた残り (`ApAudienceService.parseAudience`) を、全件 `resolvePerson` で取り込み (2 並列、失敗は無視)、取り込みでは featured も取る。Elythia の違い: (1) **直列に取る** (resolveChain は 1 つの木を 1 つの goroutine が触る前提なので、同じ木の中で並列にすると待ちの循環を検出できない)。(2) **1 ノートで取りに行く未知の actor は、投稿者の `mentionLimit` ポリシーの数まで** (既定 20。取り込みの上限判定と同じ値を 1 回だけ引く。それより多く解決できたらどのみちメンション数の上限で弾かれる) で、**全体の予算は 20 秒** (過ぎたら次を始めない。`notes/create` のメンションの取得と同じ長さ)。**取りに行くノートは inbox の worker 全体で同時に 2 件まで** (`inboundMentionFetchSlots`) で、枠が取れなければ取りに行かず DB の照合だけにする (この経路の以前の挙動) — 応答しないホスト (ワイルドカード DNS の別サブドメインなど) へのメンションを並べたノートを送り続けても、外部の応答待ちで止まる worker は 2 つまで。**取得に失敗した URI と、接続・名前解決・TLS の失敗やタイムアウトが出たホストは 10 分覚えて飛ばす** (ホストを覚えるのは、そのホスト自身へのリクエストが失敗したときだけ。redirect 先での失敗や redirect の上限などは URI だけを覚える。http(s) 以外の href はそもそも取りに行かない) (`inboundMentionFailureTTL`。ノートをまたいで効く。一時的な障害でも 10 分は取り直さない)。(3) Mention tag の href の種類が投稿者の `mentionLimit` を超えるノートは上限で弾かれるので何も取りに行かない (Mention も宛先も無いノートでは policy を引かない)。(4) **新しく取り込んだ actor の featured は取らない** (1 配送からメンション数 × ピン留め数の取得になるため。次に actor を取り直したときに埋まる)。(5) 連合しないホスト・自ホスト・DB にある actor は取りに行く前に飛ばす。(6) **宛先 (`to` / `cc`) は specified のノートのときだけ取る** — upstream は公開ノートの宛先も取り込むが、使うのは specified の `visibleUsers` だけで、公開ノートでは行が増えるだけ。(7) **取るのは入口の取り込み (inbox の Create、`ap/show` などの depth 0) だけ** — 引用先・返信先・featured のピンとして入れ子で取り込むノートと、リレー由来の ephemeral なノート (DB に載せない) では取らない。ノートの `Update` (upstream に対応物が無い) も DB にある actor だけを見る |
| `published` の異常値 fallback | `core/federation/published_time.go` | Elythia 独自 hardening。clock skew 5min / 過去 10 年 floor |
| featured (ピン留め) の取り込み | `core/federation/featured.go` | **upstream と同等** (`ApPersonService.updateFeatured`) で、actor の新規取得時と更新時に取り込み (`meta."rejectUnrelatedNotes"` が有効なら、このサーバーの誰かがフォローしている actor だけ。ほかはプロフィールを開いたときに取り込む。#4436、[3-12](#3-12-関係の無いサーバーから届いた投稿を受け取らない-elythia-独自4433))、上限 5 件・既存を全置換。差分は 4 点 (#2552 / #2684)。うち (1)-(3) は安全側、(4) は取り込みが遅れる方向。(1) upstream は items を**全件**解決してから Note に絞るが、Elythia は走査を 10 件で打ち切る (巨大なコレクションを置くだけで取得を増幅させられるため。得られるピン留めは同じ)。(2) 著者が actor 本人であることを要求する (upstream は見ないので、他人の投稿を自分のプロフィールに並べられる)。(3) 個々の item の解決失敗を読み飛ばす (upstream は `Promise.all` なので 1 件でも失敗するとピン留めが 1 件も入らない)。(4) **いま取り込み中の投稿は skip する** (#2684 / #2686)。著者が自分の投稿をピン留めしていると、featured の解決がその投稿自身を要求する形になる。**入口によって壊れ方が違う**: `ResolveNote(A)` 経由だと note の singleflight が自分の in-flight entry を自分で待って**永久に止まり** (#2684)、inbox 直送 (`IngestNoteWithCreated`) 経由だと同じ note をもう一度 fetch して内側の ingest が先に行を作り、外側の `Create` が UNIQUE に当たって `created=false` になる — 呼び出し側がそれで通知とチャートのフックを飛ばすので**言及・返信の通知が黙って消える** (#2686)。upstream も `Resolver.history` で同じ形の再解決を弾くが、throw が `Promise.all` を reject するので `updateFeatured` ごと落ちて既存のピン集合が残る (all-or-nothing)。Elythia はその 1 件だけ落として残りを反映する。判定は**解決チェーンに閉じた台帳** (`resolveChain`) で行う (#2685)。以前は Resolver に `sync.Map` を 2 つ置いていたが、プロセス全体で共有されるため「自分の祖先が握っている」(待つと自分を待つので解けない) と「無関係な goroutine が握っている」(待つのが正しい) を区別できず、後者も諦めていた。その結果、別の worker が同じ引用先を取り込んでいる最中に引用元が来ると **`renoteId` を落としたまま保存**していた (再取り込みは `FindByURI` で早期 return するので恒久的に失われる)。upstream の `Resolver.history` が activity ごとに作られる Set なのはこのため。チェーンは鍵 → document id の写像で、singleflight の鍵 (取得 URI) と正規化後の id の両方を持つ。**チェーンに閉じた判定だけでは cross-goroutine のデッドロックを防げない** — プロセス全体の台帳だった頃は「他の goroutine が握っていたら諦める」ことで意図せずそれも防いでいたので、待つようにすると相互に引用し合う 2 投稿を 2 worker が同時に解決したときに待ちが循環し、待ちを打ち切る手段が無ければ両方が永久に止まる。そこで待つ直前に wait-for グラフ (`core/federation/resolve_waits.go`) を辿り、**循環になる場合だけ**諦める。循環でない待ちは待って引けるので、renoteId 欠落は戻らない。**グラフには note と actor の両方の in-flight を載せる** — actor の解決は他の actor を待つ (`processRemoteMove` が移行先を解決するので、**互いを `movedTo` に指す 2 つの actor** を 2 worker が同時に取得すると actor どうしで循環する) し、note の解決も著者解決で actor を待つので、待ちの辺は 2 つの group をまたぐ。片方だけモデル化すると、もう片方で待っているチェーンが「走っている」と見えて循環を見逃す。note → actor → note の形は featured が待たなくなったので現状は作れないが、**待つ経路が 1 つ増えれば再び成立する**ので、それに依存して actor 側を外さない。**検出には保険を付けてある**: 待ちには上限 (5 分) があり、モデルに載っていない待ちで循環しても永久には止まらない。**上限は join ごとではなく解決木ごとの合計**で、木の全枝が 1 つの予算を共有する (join ごとにすると、著者・返信・引用と待つ回数だけ積み上がる)。**予算は「待ちに費やした時間」で減る** — 根で `now + 上限` の期限を打つ形にすると fetch のような待ち以外の作業でも減り、上限より長くかかる解決の途中で正当な待ちに出会うと 1ms も待たずに諦めることになる。この上限のために `singleflight` ではなく自前の group (`core/federation/resolve_group.go`) を使う (`singleflight.Do` は待ちを打ち切れず、`DoChan` は fn の panic を**意図的に recover 不能な形で**別 goroutine へ飛ばすのでプロセスごと落ちる)。**featured の取り込みは最初から待たない** — best-effort な経路が待ちの辺を張ると、(1) その間 actor の鍵を握り続け、(2) その辺が循環に見えたときに**本命の note の解決**が代わりに弾かれる。待たずに既存行へ落とすので、プロセス全体台帳だった頃と同じ挙動になる。**待たないのは枝ごと**で、その解決から下 (取り込む投稿の著者 actor の解決など) も一切待たない。相乗りする瞬間だけ待たない形にすると、自分が先頭になったときに内側で待ってしまう。**取得 URI と id が食い違う別名 URL** (featured が `/@user/x` を載せていて document の id が `/notes/x`) では、取得 URI で引く手前の判定は空振りする。id は fetch しないと判らないので、`resolveNoteOnce` が**取得したあとに**同じ判定をやり直す (#2695)。したがって**この形では**二重取り込みが起きず、inbox 直送の `created` も落ちない (別名がからむもう 1 つの形については後述)。ただしピン自体はその回落ちる (正規形と同じで、次の actor 更新で拾い直す)。**この取得後の判定は featured の取り込みから入った呼び出しにだけ効かせる** — best-effort の印は枝ごと引き継がれるので chain の印で判定すると featured の内側で走る引用解決にも効いてしまい、ピンが取り込み中の投稿を別名 URL で引用しているだけで `renoteId` が恒久的に落ちる。入口が何だったかは `resolveNoteDepthOpt` の `mayWait` が持っているので、それを引数で渡す。**その代償は `created`** — ピンが取り込み中の投稿を**別名 URL で引用**している形 (featured には正規 URI で載っている) では引用解決がこの判定を素通りして内側で先に行を作るので、外側の `Create` は UNIQUE に当たり `created=false` のままになる。#2686 の通知欠落はその形では残る。`renoteId` の恒久的な欠落のほうが重いので意図してそちらを取っている。skip する前に既存行を引く (`ReplaceByUser` が delete-then-insert なので、落とすと集合ごと書き直して生きたピンが消える) ので、**取得 URI か確定した document id で行が引ける限り、既に取り込み済みのピンは消えない**。これは in-flight で skip する枝だけでなく、**解決がエラーで落ちた枝にも掛ける** (待ちを断った `ErrResolveWouldBlock` はここを通る)。ただし別名 URL でここまで来て引けるのは、`resolveNoteOnce` が probe (fetch と id の確定) まで到達した場合だけ。待ちを断った枝 (best-effort な枝は `onJoin` が必ず `ErrResolveWouldBlock` に上書きするので、この 1 つだけ) や fetch 失敗では id が判らないので取得 URI でしか引けず、**別名 URL の生きたピンは依然として落ちうる** (#2695 で残した穴)。ピンが落ちるのは既存行を引けなかった場合で、通常は行がまだ無い初回。いずれも次の actor 更新で拾い直される (actor TTL 既定 24 時間)。またノート解決は depth 1 から始め、**その内側で作られた actor では featured を引かない** (引用先 → その著者 → その featured と入れ子になると 1 段ごとに 5 分岐する取得の連鎖になる) |
| outbound User-Agent | `config/config.go` | `Elythia/<ver> (<url>)` (#3394 より前は `mk-go/<ver> (<url>)`)。画像プロキシは自身の UA を再帰として弾くので、旧名も見続ける (`api/proxy/handler.go`)。**逆向きは直せない** — 改名より前の版は `Elythia/` を自身の UA と見なさず、nodeinfo の `elythia` を絵文字のメタ情報の取得先とも見なさない |
| リモートの取得への署名 (`signToActivityPubGet`) | `core/federation/fetcher.go` (`APFetcher.FetchObjectWithFinalURL`) | **まず instance actor の署名を付けて取得し、相手が 401 / 403 を返したときと、署名の鍵を用意できないときだけ署名なしで取り直す。meta の `signToActivityPubGet` は読まない** (#4067)。upstream は `ApResolverService` で値を読み、有効なら署名を付け、無効なら署名なしで取得する (取り直しは無い)。Elythia の取り直しは #419 から。upstream のスイッチの 2 つの目的 (署名を求めるサーバー (Mastodon の secure mode など) と連合する、署名で不調になるサーバーとの通信を直す) を、1 つの挙動で満たす。管理画面のスイッチは `cacheRemoteFiles` と同じく操作できないようにし、動作しないことを注記で出す。値は TS 版へ戻したときのために、API で書けて `admin/meta` でも返る |
| AP object id の https スキーム非強制 | `core/federation/resolver_values.go` | **意図的な未実装** (#2507)。upstream の `checkHttps` は非 https の object id を reject する (テスト環境除く)。Elythia は id/attributedTo の host 一致 + SSRF guard で検証するがスキームは見ない。http ベースの e2e stack (dropin / federation) が前提のため、強制するなら upstream 同様の環境ゲートが要る。ブラウザ / AP クライアントは非 https の Location を追わないため実害は限定的 |
| リモート AP document の単一値 / 配列表現の許容 | `activitypub/types.go` | **upstream 同等 (一部は緩い方向)** (#2662)。対象は `type` (配列 → 先頭。`tag` / `attachment` の**要素**の type も含む)、`attachment` / `tag`、collection の `items` / `orderedItems` (単一 object → 1 件)、`to` / `cc` / `alsoKnownAs` (単一値・`{id}` 要素)、`inReplyTo` / `attributedTo` / `outbox` / `followers` / `following` / `sharedInbox` / `endpoints.sharedInbox` / `featured` / `movedTo` (`{id}` object・配列の先頭)、`url` (`{href}` object・配列の先頭)、`endpoints` / `source` / `icon` / `image` が object でない場合 (空として扱う。`icon` / `image` は 1 つの field が読めなくても読めた分は救う)、`assertionMethod` (単一 object・bare IRI 参照・要素ごとに decode)、`summary` / `name` / `publicKey.publicKeyPem` / `_misskey_*` 拡張 (非 string / 非 bool でも document は通す。JSON-LD の展開形は剥がして値を拾う。`publicKeyPem` は**空になった値で既存の鍵を上書きしない**ようにしてある — 上書きするとその actor からの署名検証が恒久的に失敗する)、Question の選択肢 `type` / `replies` (IRI 参照でもよい) / `replies.totalItems` (`3.0` / `"3"` も整数として読む)、`_misskey_quote` (`{id}` object)、`isCat` / `discoverable` / `manuallyApprovesFollowers` / `sensitive` / `_misskey_*` の bool が bool でない場合 (**PostgreSQL の boolean 入力構文で読む**。upstream が生値を代入する field は TypeORM の丸めが効かず PostgreSQL がキャストするので、`"true"` は true、`"false"` / `"0"` / `"no"` / `"off"` は false。**JS の truthy にはしない** — 「空文字以外は true」にするとこれらが軒並み反転する。数値も同じ扱いで、`node-postgres` は `String(val)` で送るので有効なのは `1` / `0` だけ (`2` は `'2'::boolean` = invalid input syntax なので「読めない」側)。**生値を代入するのは `manuallyApprovesFollowers` (→ `isLocked`) / `discoverable` (→ `isExplorable`) / Note の `sensitive` で、`isCat` は違う** — upstream は `isCat: (person as any).isCat === true` なので `"true"` でも false になる (`requireSigninToViewContents` も同じ形)。Elythia はここを他の bool と揃えて読むので**その分だけ緩い**。`discoverable` の`null`も緩い方向で、本家は NOT NULL の`isExplorable`に NULL を書こうとして actor の取り込みに失敗するが、Elythia は値が無いときと同じに扱う (作るときは既定値の true、更新するときは今の値のまま、#4022)。JSON-LD の展開形は剥がしてから判定する。**読むのは完全形と PostgreSQL が挙げる 1 文字表記 (`t` / `f` / `y` / `n`) まで** (`'tr'` / `'fals'` のような 2 文字以上の一意な接頭辞も PostgreSQL は受け付けるが、そこまでは追わない。曖昧で PostgreSQL 自身が拒否する `'o'` も読まない)。読めない形は field ごとの既定値に倒し、既定は「読めないと危険な側」で決める: `sensitive` / `manuallyApprovesFollowers` は true (隠す / 承認制)、`_misskey_canChat` は false (DM 拒否)、その他は false)、`sensitive` が bool でない場合 (**読めなければ true に倒す**。これは upstream 追従ではない — upstream は `sensitive` を `attach.sensitive ??= note.sensitive` の1 箇所でしか使わず CW は `summary` からしか作らないが、Elythia は `sensitive` が立った note に空 CW を付ける独自実装なので、false に倒すと**送信側が sensitive と宣言したノートが CW 無しで表示される**。JSON-LD の展開形 `[{"@value": false}]` は剥がしてから判定する)、`quoteUrl` (`{id}` object)。AP はこれらを「単一値でも配列でもよい」と定めており、JSON-LD compaction は `@container: @set` の無い term の単一要素配列を素の値に潰す。`@type` は逆に配列表現が正規で、compaction 後も配列で残る実装がある。upstream は `toArray` / `getApId` / `getOneApHrefNullable` で吸収するが、Elythia は Go の型で決め打ちしていたため **document の unmarshal ごと失敗し、その actor / Note がまったく取り込めなかった**。`APType` / `APObjectList` / `APRawList` / `APIDList` / `APLenientID` / `APLenientHref` で受ける (順に upstream の `getApType` / `toArray` / `toArray` (要素を decode せず `json.RawMessage` のまま持つ版) / `getApIds` / `getOneApId` / `getOneApHrefNullable` に対応)。`APLenientString` / `APLenientBool` / `APTruthyBool` / `APLenientInt` / `APLenientTimestamp` / `MultikeyList` / `Source` / `Endpoints` / `QuestionChoiceReplies` / `Image` / `Note` の寛容な `UnmarshalJSON` には upstream の対応物は無く、**JS が型を検査しないので結果的に通る**ものを Go で同じだけ通すためのもの。**inbox 経由の activity は `activitypub.Normalize` が先に `type` 配列や `{"@id": ...}` を潰す**が、actor / note / featured の生 fetch 経路は Normalize を通らないので、これらの型がその役目を負う。**Note は上の per-field の型に加えて、`Note.UnmarshalJSON` が型不一致を握って「読めた field だけ採用する」。** 後者が担うのは per-field で緩めていない `id` / `content` と `oneOf` / `anyOf` / choice の `name`。 upstream は JS なので型検査をほとんどせず (`content` は `typeof === 'string'` のガードを通って text=null のノートを作り、`oneOf` / `anyOf` が読めなくても `extractPollFromQuestion(...).catch(() => undefined)` で poll 無しのノートができる。choice の `name` が非 string のときは upstream も throw せず `filter(x => x != null)` で残すので、Elythia も空の選択肢を含む poll を作る)、この形なら call site を触らずに同じ挙動になる。**構文エラーは従来どおり弾く。** `published` は `APLenientTimestamp` が単一要素配列 / `{"@value": ...}` / epoch ミリ秒まで読む (`{"@value": ...}` は upstream の `new Date()` では Invalid Date になるので、ここは upstream より緩い)。**upstream は malformed な `published` を `isSafeT(new Date(...).valueOf())` で reject するが、Elythia は落とさず `parseAPPublishedTime` が受信時刻に fallback する** (元からの設計。ここだけ reject に倒すと upstream が受理する形まで巻き込むうえ、`encoding/json` は最初の型エラーしか報告しないので先行 field のエラーで判定が飛ぶ)。**actor 側は catch-all を使わず field ごとに緩める** (どの field を緩めたかが読めなくなるため)。`name` / `summary` は `APLenientString` にしてあるので、**upstream `validateActor` が throw する truthy な非 string (`["Alice"]` / `{"@value": "Alice"}`) も Elythia は受理する**。JSON-LD の展開形を拾うためで、値は `description` 2048 / `user.name` 128 に truncate + NUL 除去して書く。upstream も受理する falsy な非 string (`name: 0`) もこれで通る。**upstream より緩い箇所がいくつかある。** (1) actor の `attachment`: upstream `analyzeAttachments` は `Array.isArray` でない入力に `[]` を返して profile fields を捨てる (upstream 自身が TODO で疑問視している) が、Elythia は 1 件として取り込む。(2) `outbox` / actor の `url`: **Elythia はこれらの値をそもそも読まない**。型を緩めた効果は「document を落とさなくなる」ことだけで、値は捨てる。host の検査だけは upstream の `validateActor` と同じく行い、`outbox` が actor と別ホストなら actor ごと拒否する (#3330)。**`followers` / `following` は読む** — upstream の `isPublicCollection` と同じく、actor の取り込みと更新のたびに collection を取得し (IRI なら通常の署名付き fetch、埋め込みならそのまま)、Collection / OrderedCollection で `first` / `items` / `orderedItems` のどれかを持てば `user_profile` の `followersVisibility` / `followingVisibility` を `public`、無ければ `private` にする (`core/federation/collection_visibility.go`)。値が無ければ `private`。失敗の扱いも upstream と同じで、取り込み時はどの失敗も `private`、更新時は 4xx (429 を除く) なら `private`、それ以外 (ネットワーク / 5xx / 429 / 文書の不備) は保存済みの値を変えない。**取得は actor 1 件の取り込み・更新ごとに 2 回増える** (更新は actor の TTL 切れと `Update` の受信のたびで、upstream と同じ頻度)。**collection の host は actor に縛る** — upstream の `validateActor` と同じく、IRI か埋め込みの `id` が別ホストの collection を持つ actor は、取り込み・更新とも actor ごと拒否する (取得もしない、`core/federation/actor_collections.go`、#3330)。**残る差は埋め込みで `id` の無い collection** で、upstream は `getApId` が投げて actor ごと弾くが、Elythia は actor を残して collection だけ使えないものとして扱い、上の「その他の失敗」と同じ扱いにする。followers と following が同じ IRI のときは両方を取得して判定する (upstream は 1 つの Resolver の履歴を共有するので 2 本目が「解決済み」で失敗し、取り込み時は `private`、更新時は値を変えない)。2 本の取得は並行に行い、取り込み時は user 行を作る前に済ませる。**この対応より前に取り込まれたリモート利用者は、次の更新まで列の既定値 `public` のまま**になる。**実際に配送先になる `inbox` / `sharedInbox` / `endpoints.sharedInbox` は host を actor に縛ってある** (upstream の `punyHost` と同じく punycode と既定ポートだけ正規化し、**`www.` は同一視しない**。Elythia の `normalizeMatchHost` は #1820 の object-host binding 用に upstream の `normalizeSynonymousSubdomain` を取り込んで `www.` を剥がすが、upstream はそれを `assertActivityMatchesUrl` でしか使わない。配送先で同一視すると `www` サブドメインが別管理下にある環境でoutbound をそちらへ向けられる) (前者は `ErrInvalidActor`、後者 2 つは破棄)。`sharedInbox` の選択順も upstream の `x.sharedInbox ?? x.endpoints?.sharedInbox` に揃えた。**検証が無かった頃に取り込まれた既存行は直らない** — `fetchActor` が失敗するので `refreshActor` は `lastFetchedAt` 以外の列を更新せず、`user.inbox` に残った値がそのまま配送先に使われ続ける (profile / 鍵ローテーション / `movedTo` の追従も止まる)。検出は `SELECT id, uri, inbox, "sharedInbox" FROM "user" WHERE host IS NOT NULL AND (inbox IS NULL OR regexp_replace(lower(split_part(split_part(split_part(inbox,'//',2),'/',1),'@',-1)), CASE WHEN inbox LIKE 'https://%' THEN ':443$' ELSE ':80$' END, '') <> lower(host))`。**scheme ごとの既定ポート・userinfo・大文字小文字だけ正規化し `www.` は剥がさない** (剥がすと `sameDeliveryHost` が弾く行を見逃す。`:(443\|80)$` と一括で剥がすと `https://h:80/` のような非既定ポートの行を取り逃す)。実 PostgreSQL で 10 パターンを流して `sameDeliveryHost` と一致することを確認済み。punycode と Unicode IDN が混在する行、`user.host` にポートが入っている行、scheme が大文字の行、fragment 付きの inbox は偽陽性になりうる。**不正な percent escape (`%zz`) は偽陰性** — SQL では正常に見えるが `net/url.Parse` が弾いて `sameDeliveryHost` が false を返す。末尾改行 / 前後の空白 / 途中の tab は `trimWHATWGURL` が upstream の `new URL()` と同じだけ除去して**保存値ごと正規化する**ので、該当行は次の refresh で自動的に直る。**これは proxy でしかない** — 詰まるかどうかは相手が今返している document で決まるので、相手が直していれば自己回復する。**破棄の粒度だけ違う**: upstream は選ばれた 1 つを検証して不正なら両方消すが、Elythia は 2 つを独立に検証して不正な方だけ消す (残る値は host 検証済みなので安全側) (#2662)。(3) `featured` / `sharedInbox` / `endpoints.sharedInbox`: upstream の `getApId` は**配列を見ない** (`value.id` が undefined になって throw) が、Elythia は先頭を採る。`sharedInbox` 側は `validateActor` の中なので upstream では**その actor ごと reject** になる (`ApPersonService.ts:157`。`new URL(sharedInbox)` が throw する形も同じ)。Elythia は先頭を採ったうえで `sameDeliveryHost` に通し、通らなければ**その値だけ**捨てる。配送先の host 検証は同じ値に効くので緩いのは「actor を落とすかどうか」だけ。(4) `movedTo` / `alsoKnownAs`: upstream は生値をそのまま使う (`movedToUri: person.movedTo` / `toArray(person.alsoKnownAs)`) ので `{"id": ...}` 形式は一致判定に通らないが、Elythia は id を剥がすため通る。移行の認可 (`alsoKnownAsContains`) に効くが、値を publish するのは移行先サーバー自身なので権限的な穴にはならない。`to` / `cc` は要素単位で読めないものを落とす (upstream は `getApIds` が throw して Note ごと reject する)。要素を落とすと可視性は**狭い側**に寄る。`to` の `#Public` が読めない形 (`{"type":"Link","href":...}` など `id` を持たない object) で来ると、`cc` に followers があれば `followers`、`cc` も読めなければ `specified` (visibleUserIds が空なので事実上誰にも見えない) まで落ちる。document ごと捨てるより影響が小さいため採った。ただし `attributedTo` / `to` を**読めるようになったこと自体**で結果が変わる入力もある: `Create` activity の `to` が `{"id": #Public}` 形式のとき、修正前は audience の union に載らず specified だった Note が public になる (upstream 一致)。`attributedTo` の object 形式は upstream の inbox 経路 (`ApInboxService` の `actor.uri !== note.attributedTo` 生値比較) より緩いが、抽出後の値が配送 actor と一致する必要があり host 検証も同じ値を使うので偽装耐性は落ちない |
| `ap/show` が Note 化に失敗したとき | `api/ap/handler.go` | **生の AP document を `{"type":"Note","object": <raw>}` として 200 で返す** (upstream は `createNote` が失敗すれば throw / `NO_SUCH_OBJECT` で、生 AP JSON を Misskey の Note として返すことはない)。受け付ける type は upstream の `validPost` 9 種に揃えてあるので、ingest が失敗しやすい `Video` / `Event` でもこの経路に来る。frontend は `user` / `userId` / `createdAt` の無い object を掴む。投稿者が凍結中のときだけは、生の文書を返さず `NO_SUCH_OBJECT` を返す (本家は取り込みの例外が内部エラーの 500 になる) |
| `ap/show` で instance actor に見せなかった投稿 | `api/ap/viewer_fetch.go`、`core/federation/resolver_uri.go` (`fetchNoteWithFinalURL`)、`core/federation/resolve_chain.go` (`fetchKeySource`)、`core/federation/fetcher.go` (`FetchObjectSignedBy`) | **Elythia 独自** (#3915)。upstream (2026.10.1) の `ap/show` は instance actor の署名で取るだけなので、署名した人で見せるかを決めるサーバーのフォロワー限定・指名の投稿は取れない。Elythia は、instance actor での取得が 401・403・404 になったとき、照会した人がそのホストの誰かをフォローしていれば、照会した人の鍵で取り直す。鍵で取り直すのは照会した投稿そのものだけで、引用先・actor・featured (ピン留め) の取得には鍵を使わない (Elythia はフォロワー限定・指名の投稿を引用先にしないので、引用先を取り直してもつながらず、鍵の持ち主を相手に知らせるだけになる。返信先は元から取りに行かない)。取り直しに入るのは投稿そのものの取得が 401・403・404 になったときだけで、取り込みの中 (著者の取得など) の失敗では入らない。鍵で署名した取得は、別のホストへの redirect を追わない (追うと署名が飛び先へ届く)。upstream に出ている同じ機能の PR misskey-dev/misskey#16871 は最初から照会した人の鍵で取るが、それでは照会したホストのすべてに「こちらの誰が照会したか」が伝わるので、取り直しに限り、さらにフォローしているホストに限った (404 は相手がいつでも返せるので、取り直しに限るだけでは、照会させたホストに照会した人を知られうる。frontend の share ページのように、リンクを踏むだけで `ap/show` が呼ばれる経路もある)。鍵での取り直しも 401・403・404 なら、取り直さなかったときと同じく instance actor で取ったときのエラーで返す (404 なら `NO_SUCH_OBJECT`、401・403 なら `REQUEST_FAILED`)。照会した人が凍結・削除されているか、連合に出していない利用者 (`localFederationObserver` が外に出さないと判断した人) なら、その人の鍵は使わない。**配送を止めたホスト** (インスタンスのブロック・配送停止、配送停止か受信拒否のソフトウェア) にも、鍵で取り直さない (署名付きの GET を受け入れない相手と同じ。こちらの利用者の keyId を出さない)。**鍵で署名した GET は、相手のホストに相手の決めたパスで届く。** 受け取った相手は、その署名を別のサーバーへそのまま送り直せる。署名は `host` ヘッダーを覆うので、送り直された側が `Host` を自分のホストと比べていれば受け入れない (Elythia の受け入れ側は `VerifyFetchAdmission` で比べる。Mastodon 4.7.2 は知らない `Host` を 403 にすることを確かめた)。取り直すのはフォローしているホストに限っている。**取り込み済みのリモートの投稿は、取りに行かずに DB のものを返す** (upstream の `fetchAny` と同じく DB を先に引く。以前の Elythia は先に取りに行っていた)。取り込んだ投稿の公開範囲は宛先から決める。upstream の `ApNoteService.createNote` は、宛先を 1 人も解決できない指名の投稿を、resolver で取得したときは public にする (匿名で取れたのだから公開とみなす) が、Elythia はこの扱いを元から持たず、利用者の鍵で取ったときも指名のまま残す。**`ap/show` が返す投稿そのものも、照会した人が見られなければ隠す** (upstream の `pack` と同じ。以前は返信先・リノート先の埋め込みだけを隠していた) ので、取り込み済みのフォロワー限定の投稿を、こちらでフォローしていない利用者が照会しても本文は返らない |
| 受信した Announce の対象で instance actor に見せなかった投稿 | `core/federation/follower_fetch_key.go` (`LocalFollowerKeys`)、`core/federation/processor_like_announce.go` (`hiddenNoteRetry`)、`core/federation/resolver_note.go` (`retryHiddenNote`) | **Elythia 独自** (#3916)。upstream (2026.10.1) は Announce の対象を instance actor の署名で取るので、署名した人で見せるかを決めるサーバーのフォロワー限定の投稿は取れず、その Announce は取り込まれない。Elythia は、instance actor での取得が 401・403・404 になったとき、Announce を送ってきた actor をフォローしているローカルの利用者を 1 人選び、その人の鍵で取り直す。取り直すのは、その actor と同じホストの投稿だけ (`ap/show` の取り直しと同じく `fetchKeySource` で縛る)。配送を止めたホストの actor の Announce は、鍵で取り直さない (`ap/show` と同じ)。選ぶ人は、フォロワーの id の順に先頭から 16 人までを見て、ローカルで、凍結・削除されておらず、連合に出していて、鍵を持ち、actor とのあいだにどちら向きのブロックも無い最初の人 (取り直すたびに相手に伝わる人を変えないため、いつも同じ人を選ぶ)。鍵は取り直しが要るときに初めて探す。リレーから届いたもの (actor がリレーか、HTTP 署名をしたのがリレー) は取り直さない。鍵での取得そのものも失敗したときは、その理由 (5xx を含む) に関わらず instance actor での取得のエラーで扱う (404 なら捨てて再試行しない)。鍵で取れた後の取り込みが失敗したとき (著者の actor が 503 を返したときなど) は、そのエラーで扱う (一時的な失敗なら再試行する)。取り込んだ投稿の公開範囲と見え方は、ふだんの取り込みと同じ (宛先から決め、見られるかは可視性の判定に従う)。これで、鍵アカウントが、受け手がまだ知らない自分のフォロワー限定の投稿をリノートしたときに取り込める。**引用先は取り直さない。** upstream も引用先が 401・403・404 なら引用先を付けずに投稿を取り込み (`ApNoteService.createNote` が `quote resolve failed` で投げるのは 5xx などの一時的な失敗だけ)、Elythia も同じく引用先を付けずに取り込む。取り直して取り込んでも、Elythia はフォロワー限定・指名の投稿を引用先にしない (元からの扱い) ので、取り直しても引用はつながらず、フォロワーの actor を相手に知らせるだけになるため。返信先は元から取りに行かないので、取り直しも無い (返信は返信先を付けずに取り込む、元からの扱い) |
| リモートの hashtag が NFKC 展開で長くなる場合 | `misc/hashtag/extract.go` | **正規化後に 128 code point を超えたら落とす** (#2662)。upstream は note-tag 経路が正規化**前**に `filter(<=128)` するだけ、user-tag 経路には長さ判定が無いので、`㍿` x100 (100 rune) が NFKC で 400 rune に膨らんで `tags varchar(128)[]` への INSERT ごと落ちる。Elythia は落として actor / Note は取り込む |
| リモート actor の icon / banner URL の長さ | `core/federation/resolver_actor.go` | **列に収まらなければ落とす** (#2662)。列長は upstream と同じ (`user.avatarUrl` は varchar(1024)、`user.bannerUrl` は varchar(512))。upstream も `getPublicUrl(avatar, 'avatar')` の戻り (リモート非キャッシュなら元 URL を query に埋めたプロキシ URL) を入れるので**同じ 22001 で失敗しうる**が、**upstream はそれを user 行を作った後の `update` でやり try/catch で握る**ので actor は残って画像だけ落ちる (`ApPersonService.createPerson` の avatar/banner ブロック)。Elythia は同じ INSERT に載せているため、落とさないと**その actor が 1 行も作られない**。URL は truncate すると壊れるだけなので、画像を諦めて actor は取り込む = upstream の最終状態と同じにする |
| リモート actor の `preferredUsername` の検証 | `core/federation/resolver_actor.go` | **upstream 同等** (#2662)。`validateActor` と同じ条件 (`typeof string`、`1..128`、`^\w([\w-.]*\w)?$`) を満たさなければ `ErrInvalidActor`。素通しすると `user.username` / `usernameLower` (varchar(128) NOT NULL) への書き込みが落ち、原因の分かりにくい DB エラーになる。**この検証は refresh 経路にも効く。** 検証が無かった頃に取り込まれた「条件を満たさない既存行」は、以後 `refreshActor` が更新に失敗し続ける。取得の増幅は抑えてある (`ErrInvalidActor` なら `lastFetchedAt` を進め、鍵の取り直しは `keyFetchBackoff` で 5 分に 1 回まで) が、**その actor の profile は更新されず、鍵ローテーションにも追従できない**。既存行は `SELECT id, uri, username FROM "user" WHERE host IS NOT NULL AND username !~ '^[A-Za-z0-9_]([A-Za-z0-9_.-]*[A-Za-z0-9_])?$'` で特定できる (実 PostgreSQL で検証済み)。**Go の正規表現をそのまま貼らないこと。** PostgreSQL の ARE は bracket 内の `\w` が外側の括弧を失うので `[\w-.]` が `_`(0x5F)→`.`(0x2E) の逆順レンジになり `invalid character range` で実行自体が失敗する。並べ替えて `[\w.-]` にしても、PostgreSQL の `\w` は UTF8 DB ではUnicode 文字を含むため `日本` のような**非 ASCII username を「正常」と報告する** (Go の `\w` は ASCII なので `validRemoteUsername` は false)。文字クラスを明示するのが唯一安全。`length(username) > 128` は列が varchar(128) なので死節。`user` 行の削除はノート・フォロー関係まで巻き込むので、消すなら影響を確認してからにすること |
| 期限切れの actor の取り直しに失敗したとき | `core/federation/actor_refresh_backoff.go` | **Elythia 独自** (#4557)。取得してから 24 時間を過ぎた actor は、解決のたびに取り直す。取得に失敗したら 5 分は取り直さず、保存した行と鍵を使う。接続できない・時間切れのときは、同じホストのほかの actor も 5 分は取り直さない。upstream (2026.12.0 の `ApInboxService.performActivity`) は活動を処理した後に裏で取り直し、失敗しても間を空けない (同じ actor の取り直しを重ねないだけ)。Elythia は解決の中で待って取り直すので、間を空ける。間を空けないと、取得に答えない相手から届く活動 1 件ごとに、2〜3 回の取得を期限いっぱいまで待つ。相手が送ってくる `Update`、Move、`users/show` の再同期と、署名が合わないときの鍵の取り直し (下の行) は、この 5 分を待たない |
| HTTP 署名の検証に失敗したときの鍵の取り直し | `queue/processors/inbox.go` (`verifyPayload`)、`core/federation/key_refetch.go` (`RefetchPublicKey`) | **Elythia 独自** (#4437)。inbox の worker で、keyId の鍵が見つからないか署名が合わないとき、署名した actor を 1 回だけ取り直し、取り直した鍵で確かめ直す。upstream (2026.12.0) は取り直さない。取り直さないと、相手が鍵を作り直したり、同じドメインでサーバーやアカウントを作り直したりしたとき、actor の有効期限 (24 時間) までのあいだに届いた活動を、検証に失敗したとして捨てる (送り直させない)。**取り直しは actor ごとに 5 分に 1 回まで** (`keyFetchBackoff` と同じ長さ)。偽の署名を送り付けて、相手のサーバーへの取得を繰り返させないため。同じ actor への取り直しが同時に来たら 1 回の取得にまとめる。5 分の中で直前の取り直しが成功していれば、取得はせずに保存済みの鍵で確かめ直す (同時に届いた活動のうち、取り直しの前に古い鍵で失敗したものも受け取るため。確かめ直すのは DB とメモリの鍵だけ)。actor を取り込んだとき (初めて知ったとき、有効期限が切れて取り直したとき) も同じ記録を残すので、取り込んだ直後に検証に失敗しても、相手への取得は重ねない。Ed25519 の鍵だけを出す相手 (`assertionMethod` だけ) は、メモリに鍵を持たないので、以前から有効期限内でも受信のたびに鍵を取り直していて (取得の失敗の印で 5 分に 1 回まで)、主にその経路で作り直しに追従する。鍵を DB から引けないとき (`ErrLookupUnavailable`) は取り直さず、今までどおり送り直させる。取り直しても合わなければ、今までどおり記録して捨てる。署名付きの GET (#3914) は、知らない署名者を取りに行かない方針のままで、取り直さない |
| 署名を確かめるための actor の取得の時間と同時数 | `core/federation/fetcher.go` (`apFetchBudget`)、`core/federation/signer_fetch_guard.go` (`ResolveSigner`) | **取得の時間は upstream より長く、同時数の上限は Elythia 独自。** instance actor の署名での AP の取得は、署名なしでの取り直しも含めて合計 15 秒で打ち切る (upstream の `HttpRequestService.send` は 1 回 5 秒で、取り直しは無い)。アドレスが複数ある相手は、つながらない 1 つを 10 秒待ってから次へ移るので、それより短くしない。署名した actor をまだ知らないか、期限 (24 時間) が切れているときの取得と、検証に失敗した後の鍵の取り直しは、登録ドメイン (ICANN の公開接尾辞の 1 つ下) ごとに同時 4 件まで (inbox の worker の既定 16 の 1/4)。サブドメインを配る事業者の接尾辞の下は、まとめて 1 つに数える。枠が 1 秒以上埋まったままなら待たずに、知っている actor は手元の行と鍵で確かめ、知らない actor の活動は捨てずに inbox の再試行へ回す (再試行の回数の上限 `inboxJobMaxAttempts` まで混んだままなら失われる)。転送された活動の LD-Signature の creator の取得も同じ枠で数える |
| リモート actor の `vcard:bday` / `vcard:Address` が string でないとき | `activitypub/types.go` | **upstream より緩い** (#2662)。upstream は TS の型が `string` なだけで実行時検証が無く、`vcard:bday` は `.match()` が TypeError になり、`vcard:Address` は非 string がそのまま `location` に代入される。Elythia は document を通す。**JSON-LD の展開形 (`{"@value": ...}` / `["x"]` / `[{"@value": "x"}]`) は剥がして値を拾い**、それでも読めない形は捨てる (表示用の付加情報でしかないため) |
| AP dereference route の一部欠落 | `server/wiring_federation_routes.go` | **保留** (#2507)。`/follows/<follower>/<id>` (Follow activity id)・`/likes/<id>` (Like id。本家と同じ形で、`<id>` はリアクションの行の ID)・`/emojis/<name>` (emoji tag id) は外向きに広告するが dereference route が無く 404。Follow / Like の id は Accept / Undo の相関にしか使われず他実装が dereference する事例は稀、emoji は tag に inline embed 済みで dereference 不要のため。`<note URI>/activity` は #2507 で実装済み。signature の keyId (`/users/<id>#main-key`) は actor 本体の fragment なので actor route で解決され、upstream の `/users/:user/publickey` 相当は不要 |
| リレー由来の投票付きの投稿 | `core/federation/resolver_note_ingest.go` | **投票として扱わない** (#4579)。リレーでしか届いていない投稿を Redis に置く設定 (`meta."enableEphemeralRelayNotes"`、#2332) が有効なとき、本文だけの投稿として出し、`poll` は載せない。upstream はリレーの投稿も DB に入れるので投票できる。Elythia では、選択肢を置く `poll` の行が `note` の行を参照するので、`note` の行が無いあいだは作れない。DB へ昇格した後も投票にはならない。フォローなどで直接届いた投稿と、設定が無効のときは upstream と同じ |
| 通報 (Flag) の comment 書式 | `core/federation/processor_block_flag.go` | **意図的**。upstream は `` `${content}\n${JSON.stringify(uris, null, 2)}` `` (2 space の pretty print、`ApInboxService.ts:576`) だが Elythia は compact。`abuse_user_report.comment` の本文だけの差で、既存の通報との一貫性を優先して揃えていない (#2665) |
| 連合のルール | `core/fedrule` / `core/federation/rules.go` | **Elythia 独自** (#3090)。詳細は §3-5 |
| ローカルからリモートへのフォロー | `core/following/following_service.go` (`Follow`)、`core/federation/processor_follow.go` (`handleAccept` / `handleReject` / `localFollowFromID`) | **upstream 同等** (#3491)。相手の Accept が届くまで申請中にする (環境変数 `FORCE_FOLLOW_REMOTE_USER_FOR_TESTING=true` のときだけ即座に成立、upstream と同じ)。Accept / Reject の object が Follow の id だけでも、自インスタンスの Follow の id (`/follows/<follower>/<followee の URI の hash>`) から組み直して処理する (upstream `ApResolverService.resolveLocal` の `follows` に相当)。upstream の形の id (`/follows/<申請の id>`、TS 版から移行した時点で申請中だったフォロー) は引けないので、その申請に id だけの Accept が届いても成立しない (取り消してフォローし直す)。relay の id だけの Accept / Reject は upstream では解決に失敗するが、Elythia は relay 本人からのものに限って受ける。**違いが 1 つある**: 申請中にもう一度 `following/create` すると、upstream は申請を作り直して Follow を送り直し 200 を返すが、Elythia は `ALREADY_FOLLOWING` (400) を返して送り直さない (鍵アカウント宛てでも以前から同じ)。配送の失敗などで申請が残ったときは、申請を取り消して (`following/requests/cancel` で Undo を送る) からフォローし直す。**フォローを外すときの Undo の中の Follow の id** (#4277、upstream 2026.11.1 の #18163): upstream は申請の `requestId` か `/follows/<申請の id>` を送った Follow の id とし、成立した関係の `following.requestId` にも残す。Elythia は送るときも Undo のときも上の決まった形の id を使い、`following.requestId` には残さない。`following.requestId` が入っている関係 (TS 2026.11.1 以降で成立し、その DB を移した関係。値は TS が送った Follow の id) だけは、その id の Follow を Undo する。TS 2026.11.0 以前に成立した関係と、移した時点で申請中だったフォローの取り消しは、TS が送った Follow と id が合わない (以前と同じ)。逆向きに、Elythia で成立した関係は `following.requestId` を残さないので、DB を TS 2026.11.1 へ戻してからフォローを外すと、TS の Undo の中の Follow の id (`/follows/<follower の id>/<followee の id>`) が Elythia の送った Follow の id と合わない。Elythia で申請中のまま戻した申請も、TS は `/follows/<申請の id>` を Follow の id として取り消しの Undo に使い、相手が承認した後は `following.requestId` に残して外すときの Undo にも使うので、合わない ([migration-from-ts.md](../migration-from-ts.md#戻らなくなったもの)) |
| メディアサイレンスのホストの添付 | `core/federation/resolver.go` (`markMediaSilencedFiles`) | **upstream と結果を揃えた安全側** (#3218)。upstream の `DriveService.addFile` と同じく、`mediaSilencedHosts` に当たるホストのリモート投稿 (取り込みと編集) の添付を `isSensitive` にする (`maybeSensitive` は検出の結果なので触らない)。行を作るときだけでなく、再利用する投稿者自身の行にも当てる。リレー由来の投稿が使う持ち主の無い行は、行のホストもメディアサイレンス対象のときだけ書き換える。**書き換えられない行が残れば投稿ごと空の CW で畳む**。upstream に無い挙動として、再利用する投稿者自身の行 (設定する前に取り込んだ画像) と、持ち主のホストが後から対象になった行にも、再利用された時点で当てる (upstream は行を作るときにしか当てない)。**ホストの照合は後方一致** (`blockedHosts` と同じ `MatchesBlockList`) で、upstream の `isMediaSilencedHost` は完全一致なので、サブドメインにも効く (リアクションの制限と同じ、元からある差) |
| 受信した添付の `drive_file` の行の再利用 | `core/federation/resolver_attachments.go` (`reusableAttachment`) | **範囲は upstream と同じ投稿者ごと、照合の値が違う。** upstream の `DriveService.addFile` は md5 + userId で同じファイルを探す。Elythia は添付をダウンロードしないので、URL + userId で探す。代替テキスト・サムネイル・センシティブの印は行が持ち、行は持ち主のアカウントと一緒に消えるので、同じ URL でも他の人の行は使わない。使う行がセンシティブでなく、届いた添付がセンシティブと申告していれば、upstream と同じく行にも立てる (外す向きには変えない)。例外はリレー由来で DB に入れない投稿で、著者の行が無いことがあるため、同じホストの持ち主の無い行も使う (この行はセンシティブの印を書き換えない) |
| メディアサイレンスのホストの投稿の絵文字 | `core/federation/resolver.go` (`noteEmojisFor`) | **upstream と結果を揃えた (照合は後方一致)** (#3220)。`NoteCreateService` と同じく、`mediaSilencedHosts` に当たるホストのリモート投稿 (取り込みと編集) の `emojis` を空にする。絵文字の行は upstream も `ApNoteService.extractEmojis` で作るので作る。本文の `:name:` はそのまま残る。**編集の取り込みは Elythia 独自** (upstream は投稿の編集を取り込まない) で、そこでも同じく落とす。ホストの照合が後方一致なのは添付と同じ |
| 直後に半角英数字が続くカスタム絵文字 (`:blob:abc`) | `misc/emojicode`、`core/note` (`noteParser`)、`core/user` (`profileEmojis`)、`activitypub/renderer.go` | **Elythia 独自** (#4604)。upstream は、閉じの `:` の直後が半角英数字なら絵文字として数えない。Elythia は、その名前のローカルの絵文字があり、開始の `:` の直前が半角英数字でも `:` でもなく、名前が 2 文字以上で数字だけではないときに限って数え、ノートと Person の `tag` に載せる。ノートの `content` と Person の `summary` の HTML、RSS / Atom / JSON Feed の本文でも絵文字として書く (前後にゼロ幅スペースが入る) ので、その文字列は upstream の作る HTML と変わる。ノートの `summary` (CW) と Person の `name` は書いたままの文字列で送るので、`tag` に載っても、upstream の読み方のサーバーでは文字のまま出る。連合のチャットの本文も、送るときに登録の有無を引いて同じ読み方をする (#4638)。届いたチャットの画面では、`tag` にあっても、直後に英数字の続く絵文字は文字のまま出る。メンションとハッシュタグも同じ読み方で拾う。`:blob:https://example.com/@alice` は、`blob` があれば画面でも URL になるので、alice へのメンションにしない (upstream はメンションにする)。禁止ワードとセンシティブワードの URL の検査 (`KeywordCheckURLs`) は、`:` の直後の URL を、絵文字があるかによらず URL として読む。絵文字があるかを DB の障害で確かめられないときは、投稿・編集・プロフィールの更新を失敗させる。後から登録した絵文字は、過去の投稿の `tag` には載らない。送る HTML とフィードは、投稿時に保存した名前で読む。区切って書いた `:name:` は登録の有無によらず保存するので、同じ未登録の名前が直後に英数字の続く形でも同じ文にあれば、HTML ではそれも絵文字として書く |
| リモート投稿のセンシティブワード | `core/federation/resolver.go` (`containsSensitiveWords`) | **取り込みは upstream と同じ、編集は Elythia 独自**。upstream はリモートの投稿も `NoteCreateService.create` を通すので、`sensitiveWords` に当たる public の投稿は home になる。Elythia も取り込みで同じく降格し、編集 (Update) の取り込みでも同じ判定で降格する (upstream は投稿の編集を取り込まない)。判定は本文と CW を別々に行い (#1106、ローカル投稿と同じ)、欄の中の URL は表示される形に直したものも見る。**編集で public に戻すことはしない** (狭める方向だけ) |
| 1:1 配送の inbox の選び方 | `core/federation/deliver_service.go` | **経路で使い分ける**。upstream は「フォロワーの inbox 集合を先に作り、direct recipient の `sharedInbox` が既にその中にあれば skip、無ければ個別 inbox」という 1 本の手順 (`ApDeliverManagerService.execute`)。**ノートの作成と、`SendNoteUpdate` の Update (引用の承認を付けたものと外したもの) は upstream と同じ順にする** — フォロワーへ先に積み、メンション・返信先・引用元の作者の `sharedInbox` (か 1:1 で使う inbox) が積んだ inbox の中にあれば 1:1 では送らない (#4223。以前は同じホストへ重ねてもう 1 通送り、署名・HTTP の往復・相手の受信処理が無駄になっていた)。DM (specified) はフォロワーへ配らないので省かない。フォロワーへの積み込みが失敗したときと、ブロックなどで積まなかった inbox も省かない。shared inbox で非公開の activity を扱わない実装の相手には、フォロワー限定やホームのノートが、フォローしていないメンション先へ届かないことがある (本家と同じ)。`reaction` / `note delete` の hook は direct を先に送ってフォロワー側から exclude する構成なので、**この 2 つは `sharedInbox` を使う** — 個別 inbox にすると exclude (URL の完全一致) が効かず同じ activity が 2 通届き、逆に exclude 側へ `sharedInbox` を足すと**そのインスタンスの他のフォロワー全員に届かなくなる** (sharedInbox は 1 エントリで全員を表すため)。**1:1 だけで完結する経路 (`DeliverToUser`、specified なアンケートの Update) は個別 inbox**を使う (upstream の direct recipe と同じ)。個別 inbox を持たない行は `sharedInbox` へ倒す — upstream は `if (recipe.to.inbox === null) continue;` で skip するが、送れるなら送る方が利用者の意図に近い。そのときだけ `IsSharedInbox` が立つので、410 Gone が host 単位の gone 判定 (`MarkGoneSuspended`) へ届きうる |
| 受信した note / Announce の followers 判定 | `core/federation/audience.go` (`deriveVisibility`) | **判定は upstream と同じ** (#3330)。`ApAudienceService.isFollowers` と同じく、投稿者 (Announce は announcer) の `followersUri` (無ければ `uri + '/followers'`) との完全一致で見る。`followersUri` は actor の取得・更新のたびに保存する (`createPerson` / `updatePerson` と同じく、actor が `followers` を出さない更新では既存値を残す)。**差は保存済みの行にだけ残る**: 以前の Elythia は `followersUri` を保存していなかったので、Elythia で取り込んだ既存のリモート利用者は、次に actor を取り直すまで `uri + '/followers'` で判定する (TS 版から引き継いだ行は TS が保存した値を使う)。followers collection が `uri + '/followers'` でない実装 (Mastodon / Misskey は一致する。一致しない例は WordPress の ActivityPub プラグインや Friendica) のフォロワー限定 note は、その間 specified になり宛先のローカル利用者にしか見えない。**倒れる向きは見える範囲が狭い側**で、本来見えるべきフォロワーに届かないだけで、見えてはいけない利用者に見えることはない。actor を取り直せば (TTL 切れか `Update` の受信) 保存した `followersUri` で判定するようになる。`outbox` / `followers` / `following` が actor と別ホストの actor は、upstream の `validateActor` と同じく作成・更新とも actor ごと拒否する (`core/federation/actor_collections.go`、#3330) ので、別ホストの値が `followersUri` に入ることはない |
| リモートの移行 (Move) の移行先の照合 | `core/federation/resolver_actor_refresh.go` (`processRemoteMove` / `moveDestinationAccepts`) | **upstream と同等で、凍結だけ厳しい。** 既知のリモートの移行先は、本家の `processRemoteMove` と同じく取り直してから `alsoKnownAs` を照合する。取り直しに失敗したら移行を処理しない (DB の古い値で通さない)。取り直しでは featured を取らず、解決チェーンと辿った URI を引き継ぐので、移行先がさらに移行していても循環しない。actor の更新で `alsoKnownAs` が無ければ消す (本家の `updatePerson` と同じ。Mastodon は別名を全部外すと欄ごと出さない)。削除済みの移行先は本家と同じく処理しない。**凍結済みの移行先も処理しない** (本家は凍結を見ない)。凍結した相手へフォロワーやブロック・ミュートを移しても使えないため |
| ローカルの利用者の URI の解釈 | `core/federation/resolver_local_uri.go` (`ExtractLocalUserID` / `flagTargetUserID` / `localUserIDFromAPID` / `LocalUserIDFromURI`)、`core/federation/processor_block_flag.go` (`flagTargetUser`)・`processor.go` (`userFromAPID`) | **upstream と同じ読み方を経路ごとに使い分ける** (#3330)。(a) メンション・specified の宛先・アカウントの移行先は `ApPersonService.fetchPerson` と同じく、`{url}/` で始まる URI の最後の段を ID とする (`/users/{id}/followers` は誰にも当たらない)。**自ホストかどうかを host ではなく文字列の接頭辞で見るのも本家と同じ** — `http://` を名乗るもの・`:443` を付けたもの・host が大文字のものは `{url}/` で始まらず、本家では続く `createPerson` が host で自ホストと判定して `cannot resolve local user` で失敗するので、誰にも当たらない。Elythia も同じ結果になる。アカウントの移行先を `{url}/notes/{id}` のような `/users/` 以外の URI で指したときも、`movedToUri` に保存して配るのは `{url}/users/{id}` (canonical な actor URI) にする。(b) 通報 (Flag) は `ApInboxService.flag` と同じく、`{url}/users/` で始まる URI の最後の段を ID とする (`/notes/...` のような URI は対象にしない)。複数の利用者に当たるとき、本家は `findBy({ id: In(ids) })` の先頭を対象にし、ORDER BY が無いので順は PostgreSQL の plan で決まる (利用者の表が大きく ID が少数なら主キーの Index Scan で ID の昇順、表が小さいか ID が多いと Seq Scan / Bitmap Heap Scan で物理的な並び)。**Elythia は ID の昇順の先頭に固定する。** host と削除済みかどうかで絞らないのは本家と同じ。(c) Accept / Undo(Accept) / Reject の follower、Follow / Undo(Follow) / Block / Undo(Block) の object と、リモートの acct の WebFinger の `self` が自ホストを指すときは、`ApDbResolverService.getUserFromApId` と同じく `users` の次の段を ID とする (`parseLocalURI`。本家の `parseUri` と同じく、自ホストかどうかはホストで判定し scheme は見ず、パスだけ (`?` と `#` 以降は含めない) をエスケープされたまま割る)。自ホストで `/users/` 以外を指すものは誰にも当てない。これらの activity は、本家と同じく削除済みの利用者を引かない (ローカル・リモートとも)。Follow / Undo(Follow) / Block / Undo(Block) の object が見つからないときは、本家の `skip: followee not found` / `skip: blockee not found` と同じく ack し、DB の障害だけを retry させる (以前は `localBaseURL` の接頭辞で読んでいたので、`?` や `#` を含む URI・`http://` を名乗る URI を誰にも当てず、削除済みの利用者には当て、見つからないときは error を返して inbox の retry を使い切っていた)。(d) chat の宛先 (cherrypick 由来で本家に対応が無い) は、#3330 より前と同じく `users` の次の段を ID とする。reversi の招待と chat room の招待の宛先 (同じく cherrypick 由来) は、従来どおり `localBaseURL` の接頭辞で読む (`resolveTargetUser`)。残る差は、Accept / Undo(Accept) / Reject の follower と Follow / Undo(Follow) / Block / Undo(Block) の object がリモートの URI のとき、本家は `new URL(...).href` (正規化した形) で `uri` 列を引くのに対し、Elythia は受け取った文字列のまま引く点 |
| 署名付きの GET へのフォロワー限定・指名の投稿 | `api/ap/signed_fetch.go`、`core/federation/signed_fetch.go`、`activitypub/inbox_admission.go` (`VerifyFetchAdmission`) | **Elythia 独自** (#3914)。upstream (2026.10.1) の `/notes/:id` と `/notes/:id/activity` は、署名を見ずに public / home の投稿だけを返す。Elythia は、署名した人が見てよいローカルの投稿なら、フォロワー限定・指名でも返す。見てよいかはタイムラインと同じ判定 (`CanSeeNote`) で、フォロワー限定ならフォロワー・返信先・メンションされた人、指名なら宛先の人 (配送で届く相手と同じ)。加えて、署名した人が凍結・削除されていない、そのホストへ配送している (ブロック・連合の許可リスト・管理者による配送停止・配送停止のソフトウェアのどれにも当たらない。配送と同じ内容の判定だが、配送と違い meta を読めないときは見せない側に倒す) うえ受信を拒否するソフトウェアでもない、作者とのあいだにどちら向きのブロックも無い、をすべて満たすときだけ返す。**署名の鍵は DB にあるものだけで引き**、知らない actor や keyId を取りに行かない (GET のたびに外へ取りに行かせない)。署名した人は keyId の fragment を落とした URI で探すので、keyId が actor の URI の下の path になっている実装は、ここでは署名した人として扱われない。署名は受信と同じく `(request-target)`・`host`・`date` を必須にし、Host が自ホストであることと Date のずれ (前後 5 分) を見る。受信と違い、**読めない Date は通さない** (再利用の期限を切れなくなるため)。受信のような再利用の検出は無いので、その 5 分のうちは、途中で盗み見た署名付き GET を使い回せる。見せないときは理由に関わらず 404 で、存在するかどうかを漏らさない (upstream に出ている同じ機能の PR misskey-dev/misskey#16871 は 403 を返す)。リモートの投稿は今までどおり原本へ転送し、公開でないものはこちらのフォローの記録では見せない。署名の無い GET の結果は変わらない |
| 引用の本文の「RE: <URL>」 (`.quote-inline`) を除く条件 | `activitypub/mfm/from_html.go` (`FromHTMLWithoutQuoteInline`) / `core/federation/resolver_note_ingest.go` / `resolver_note_update.go` | **Elythia は引用をノートに付けたときだけ除く** (#4164)。upstream 2026.11.0 (#18063) は `_misskey_quote` か `quoteUrl` があれば、引用を付けたかに関わらず除く。Elythia は引用先がフォロワー限定・ダイレクトのとき引用を付けないので、そこで除くと本文から引用だった手がかりが消える。編集 (Update) は引用を付け替えないので、既存の行に引用が付いているかで決める。禁止語などの判定は、除く前の全文で行う (除いた URL にも当たる)。`source` / `_misskey_content` から取った本文は対象外 (upstream と同じく HTML の `content` だけ)
| リモートのノート・actor の本文 (HTML) を MFM にする変換の、壊れた HTML の扱い | `activitypub/mfm/from_html.go`、`misc/htmlstream` | **Elythia 独自** (upstream は node-html-parser の木から作る)。x/net/html の木 (`html.Parse`) を作らずに読むようにしたので、x/net/html の木の構築が要素を組み替える次の形だけ、変換の結果が前と変わる。(1) `b`・`i`・`a` などの中で開いた `p`・`div`・`li` などが閉じないうちに、外の `b` などを閉じたとき (前はブロックを外へ出して書式を付け直したが、今はその位置で書式の要素ごと閉じる)、(2) 表の中で、セルの外に書いた文字や要素 (前は表の前へ移したが、今はその場に置く)、(3) `template` の中身と `frameset` の文書、(4) 開いている要素を探す範囲や、開き直す書式の要素の数・量に置いた上限を超えたとき (探す範囲の外の要素を閉じるタグは無視し、上限を超えた書式の要素は開き直さない)。どれも閉じ忘れや入れ子の誤りなどの壊れた HTML か、本文には使わない要素の形で、`activitypub/mfm/testdata/fromhtml` に置いた各サーバー (Mastodon・Misskey・Pleroma・Akkoma・GoToSocial・Lemmy・WordPress など) の形の本文は、全部前と同じ変換になる |
| nodeinfo の `metadata.features` の素の名前 | `api/nodeinfo/handler.go` | **Elythia 独自** (#4529)。本家は `metadata.features` を出さない。`emoji_reaction` / `quote` / `enable_wide_emoji` / `enable_wide_emoji_reaction` を並べる (cheripia と同じ名前)。kmyblue は、`software.name` の一覧に無いサーバーの絵文字リアクションと引用の対応を、この名前で判定するため。名乗るのは実装があるものだけ: 絵文字リアクションは EmojiReact / EmojiReaction / Like を受け、引用は `_misskey_quote` / `quoteUrl` を送受信し、横長の絵文字は縦横比を保って描く。cheripia が並べる `emoji_keywords` / `emoji_keyword` は出さない (絵文字の別名は連合で送りも受けもしない)。kmyblue が読む `status_reference` / `circle` も、実装が無いので出さない。cheripia の IRI は [3-14](#3-14-アバターデコレーションの連合-cheripia-の形式4262) |


### 3-5. 連合のルール (Elythia 独自)

**ホスト単位の設定より細かく、プラグイン (#3071) より宣言的な中間層** (#3090)。
Akkoma / Pleroma の MRF と同じ考え方で、受信したものに「条件と動作の組」を適用する。
upstream には対応物が無い。

- **2 種類ある。** `note` のルールは投稿の中身まで見て、拒否 / メディアを落とす /
  CW を付ける / 添付をセンシティブにする / タイムラインから外す、ができる。
  `activity` のルールは受信した activity を種別 (`Follow` / `Like` など) で見て、
  拒否だけができる (中身がまだ分からない段階なので書き換えは持てない)
- **条件**: 送信元ホスト (`blockedHosts` と同じ後方一致)、bot か、初めて見てから
  N 時間以内か、本文 / CW / 投票の選択肢のパターン (`prohibitedWords` と同じ書式。本文と CW は、
  禁止語と同じく中の URL を表示される形に直したものも見る)、添付の有無、
  タグ (`note.tags` と同じ正規化)。指定した条件はすべて満たす必要があり (AND)、
  配列の中はどれかに当たればよい (OR)。**条件の無い `note` のルールは作れない**
  (全投稿に当たるルールは書きかけの事故で、拒否にすると連合が丸ごと止まるため)
- **どこで効くか。** `activity` のルールは `dispatchActivity` の入口 = inbox の
  **署名検証の後**で評価する (Collection の中身は 1 件ずつ)。`note` のルールは
  投稿を取り込む全経路 (inbox の Create、Announce 先・返信先・引用先の取得、
  リレー) と、リモートの編集 (Update) の取り込みで評価する。編集にも掛けないと、
  当たらない投稿を作ってから差し替えるだけで素通りできる
- **mode が 3 つある。** `disabled` は評価しない。`record` は当たった記録だけを
  残して何もしない。`enforce` で初めて効く。**いきなり効かせると誤爆に気付けない**
  ので、record で当たり具合 (直近 24 時間の件数と、直近 50 件の対象) を見てから
  enforce にする運用を想定している。条件を変えると記録は捨てる (ただし変更の直前に
  評価されて書き込み待ちだった分は後から残りうる。捨てるのは best-effort)
- **合成**: 拒否が最優先。それ以外は当たった `enforce` のルールの動作をすべて
  合わせる。CW の文言は評価順 (`position` → `id`) で最初に当たったルールのもの
- **拒否は ack して捨てる** (禁止語と同じ。retry させない)。inbox の健全性
  (`admin/federation/inbox-health`) では受理として数える — 拒否した件数はルールの
  側の記録で見る
- **CW は送信者のものを上書きしない。** 空の CW (sensitive だけの投稿) には文言を
  補う。ルールの CW から hashtag は拾わない (tag を抜いた後に付ける)
- **リモートの編集では、受け取った Update の `summary` を CW の正とする。** 無ければ
  CW は外れたものとして扱い、ルールが当たれば付け直す。以前は `summary` の無い
  Update を「CW は変えない」として保存済みの値を残していたが、保存済みの CW には
  ルールの文言も入るので、それが送信者の CW として tag に拾われ、パターンや禁止語の
  判定にも混ざった。この変更で、**ルールと関係なく、相手が編集で CW を外したときに
  こちらでも外れる**ようになった (upstream は投稿の編集を取り込まないので、互換性の
  差は生じない)。本文は CW と扱いが違い、消すのは `content` が空の文字列 (空の段落だけの HTML を含む) で届き、添付・投票・
  引用・CW のどれかがあるときだけ (#4622)。それ以外の本文の無い Update は投稿として
  成り立たないので、壊れた Update で本文を失わないよう、保存済みの本文を残す
  (CW が無いのは普通の状態)。読まない `mediaType` の `source` に中身があるときも残す
- **「タイムラインから外す」は silence と同じ形** (保存時に public → home)。
  既に配った後の編集で当たった場合も visibility は書き換えるが、配り済みの
  タイムラインからは消えない
- **「センシティブにする」は添付の `drive_file` 行に立てる。** 同じ投稿者が同じ
  URL を添付し直すと行を再利用するので、その画像を添付した他の投稿でもセンシティブに
  なる。**書き換えるのは投稿者自身の行だけ**で、リレー由来の投稿が使う持ち主の無い行は
  書き換えない。書き換えられない添付が残ったときは、**投稿ごと空の CW で畳む**
  (そのままだと「センシティブにする」が効かない)
- **タグの条件は `note.tags` の 32 個の上限で打ち切らずに見る** (打ち切ると、tag
  配列を詰め物で埋めて本文のタグを押し出すだけですり抜けられる)
- **編集では「初めて見てから N 時間以内」を投稿した時刻で測る。** 評価した時刻で
  測ると、新規のうちに投稿して時間が経ってから編集するだけで条件から外れ、ルールの
  CW が外れる。ただし投稿の時刻 (AP の `published`) が actor を初めて見た時刻より
  前なら (後から取りに行った古い投稿)、評価した時刻で測る
- **ブーストはルールの対象外。** Announce は投稿ではないので、`note` のルールは
  ブーストされた投稿のほうにだけ効く (ブーストした人には効かない。silence と同じ)。
  特定のサーバーのブーストを止めたいときは `activity` のルールで `Announce` を拒否する
- 投票 (poll への回答として届く Note) も投稿として評価する
- **評価のコスト。** ルールはプロセスごとにスナップショットとして持ち、受信の
  たびに DB を読まない (変更は `internal:federationRulesUpdated` で全プロセスへ
  伝え、届かなくても 5 分で読み直す)。パターンは読み込み時にコンパイルし、Go の
  regexp は線形時間なので壊滅的なバックトラックは起きない。ルールは 100 件、
  パターンは 1 件 1024 文字までに制限している。当たった記録は channel へ積むだけで、
  溢れたら捨てる (件数は下限になる) — 記録のために受信を止めない
- **読み直しに失敗したら前のルールを使い続ける。** 空にすると DB の瞬断で拒否して
  いたものが全部通る
- **TS へ戻したとき**: `federation_rule` は読まれないので、ルールは効かなくなる。
  ホスト単位の設定 (`meta`) は残る。ルールで拒否した投稿は取り込まれていない
  ままで、書き換えた投稿は書き換えた形のまま残る
- 送信側には適用しない

---

### 3-6. 引用の承認 (FEP-044f、Elythia 独自)

Mastodon 4.5 以降は、引用に**引用される側の承認**を求める (FEP-044f)。upstream の Misskey は対応していないので、Mastodon から見た Misskey の投稿は「誰も引用できない」になる (2026-09-30 に mastodon.social で実測: `misskey.io` も `go.k7a.org` も `quote_approval.automatic` が `[]`)。Elythia は**引用される側** (#3234 の段階 1 + 2)、**引用する側で承認を取りに行くこと** (段階 3)、**承認の取り消し** (段階 4) に対応した。

- **引用してよい範囲を配る。** ローカルの投稿に `interactionPolicy.canQuote.automaticApproval` を付ける。public / home は `as:Public`、followers は作者の followers collection、specified は作者だけ (= 誰も引用できない。空配列は JSON-LD で「項目が無い」と同じになるので FEP の指示どおり作者を入れる)。**公開範囲より広く引用させない** (FEP の推奨)。語彙の IRI は Mastodon と同じ (`https://w3id.org/fep/044f#` と GoToSocial の `gts:`)
- **`QuoteRequest` に自動で答える。** 投稿がローカルで、作者が凍結されておらず、公開範囲が許し (followers 限定なら引用者が作者をフォローしている)、どちらの向きにもブロックが無いときに承認して `Accept` を返す。`result` に承認の URI を入れ、`object` には受け取った `QuoteRequest` を id で返す (Mastodon は id で自分の引用を引き当てる)。activity の id が actor と別のホストなら答えない。**手動承認は持たない**
- **引用する投稿 (`instrument`) を確かめる。** actor と同じホストの inline ならそれを、そうでなければ取得して、作者が actor であること・引用先がこちらの投稿であることを見る。**確かめられなければ答えない** (Mastodon も sanity check に落ちたら黙って捨てる。`Reject` にすると、引用する投稿を inline で送らない実装の正当な引用 — 取得が 401 / 404 になるもの — を恒久的に拒否してしまう)。引用先は `quote` / `_misskey_quote` / `quoteUrl` / `quoteUri` のどれでもよい。**取得しても取り込まない** — ここで取り込むと、後から届く `Create` が「既にある」になり、引用の通知と chart のフックが飛ばされる (#2686 と同じ形)
- **inline の instrument は actor と同じホストなら取得せずに信じる** (Mastodon の `import_instrument` と同じ)。そのため、相手が引用する投稿の id を作り出せば、公開の投稿 1 件あたりの承認の行を増やせる。行は投稿を消すと一緒に消え、1 行は数百バイトなので、今は上限を置いていない
- **承認の実体を配る。** `GET /notes/<id>/quote-authorizations/<承認 id>` が `QuoteAuthorization` を返す。**公開範囲では絞らない** — followers 限定の投稿への引用でも第三者が確かめに来るので。プラグインの配送先の条件では、承認したノートの `/notes/<id>` と同じく絞る (外したホストには 404、条件を読めないときは 503。引用したノートがこのサーバーのノートなら、その条件でも判定する)。出すのは URI だけで、投稿の中身は埋め込まない (FEP の MUST NOT)。承認は `note_quote_authorization` (§2-1) に 1 行ずつ残し、投稿を消すと一緒に消える (作者が相手をブロックしたときも消える。下の「ブロックしたら」)
- **見せていない投稿には答えない。** ダイレクト・ローカル限定の投稿、フォロワーでない相手からのフォロワー限定の投稿、凍結・削除された作者の投稿への `QuoteRequest` には、`Reject` も返さない。`Reject` は作者の署名付きで作者の URI を載せるので、答えるだけで「その id の投稿がある」「誰が書いた」が分かる (aidx の id は時刻と連番なので推測できる)。`Reject` を返すのは、見えている投稿でブロックがあるときだけ。**Mastodon より少し広い** — Mastodon は公開と未収載にしか答えず、フォロワー限定の投稿にはフォロワーからでも答えないが、Elythia はフォロワーには承認する (FEP の範囲内)
- **答えを届けられなければ再試行する。** 相手は `QuoteRequest` を自分からは送り直さないので、`Accept` / `Reject` の送信に失敗したら inbox の再試行に任せる。承認の記録は冪等なので、再試行でも承認は増えない
- **既存の投稿は相手側で古いまま。** Mastodon は引用してよい範囲を投稿を最初に取得したときに保存し、`Update` を受けるまで更新しない。この変更より前に取得された投稿は、Mastodon 側では引き続き引用できない
- **承認があるときだけ `quote` と `quoteAuthorization` を付ける** (段階 3)。`_misskey_quote` / `quoteUrl` / quote-inline span はいつも付ける。**承認の無いまま `quote` を付けてはいけない** — Mastodon は `quote` のある引用を「承認待ち」として表示し、本文の quote-inline span (RE: リンク) を消すので、承認を返さない相手 (本家 Misskey など) への引用が永久にその表示になる。`quote` が無ければ legacy として RE: リンクが残り、承認が届いた後の `Update` で承認済みの引用に切り替わる (Mastodon は legacy の引用も承認を確かめて承認済みにする)。**ただし Mastodon の引用数 (`quotes_count`) には数えられない** — legacy の印は承認済みになっても外れず、Mastodon は legacy の引用を数えない。表示は承認済みの引用と同じ
- **リモートの投稿を引用したら `QuoteRequest` を送る。** 公開・未収載・フォロワー限定の引用だけ (ダイレクトは承認の実体から宛先限定の投稿の URI が漏れるので送らない。ローカル限定はそもそも連合しない)。id は `<引用する投稿の URI>#quote-request` で、`note_quote_request` (§2-1) に記録してから、引用される作者の inbox へ `Create` の後に送る。`instrument` には引用する投稿を埋め込む (Mastodon は届いていない投稿を取りに来ずにそれを取り込める)。**保留のまま残った `QuoteRequest` は、確かめてから送り直す** (#3238)。Mastodon は、その投稿を別の経路 (相手のサーバーにいるフォロワー宛ての `Create`・検索・閲覧) で取り込んでいる最中に `QuoteRequest` が届くと、引用先が結び付く前の記録で照合して黙って捨てる (`QuoteRequest#accept_quote_request!` の sanity check。例外にならないので再試行もされない。e2e で実測し、その引用は相手側で保留のまま残った)。送ってから 1 分後と 10 分後に、**まだ保留中なら**同じ id で送り直す (取り込みの後に照合されて承認が返る)。送り直しの予定を書くたびに、その時刻の遅延ジョブ (`maintenance:resendQuoteRequests`) を積む (#3994。以前は毎分の定期処理。起動時にも 1 回流し、まだ来ていない予定のジョブを積み直す。ジョブが失われた・消された・DB の障害が試し直しを超えたときの保険として、同じ処理を 2 分ごとの cron でも流す (maintenance の queue が詰まっていなければ、どの 3 分の許容の窓にも 1 回は入る)。予定の時刻のジョブは、失敗したら 30 秒ごとに 5 回、許容いっぱいまで試し直す (試行がすぐに失敗したときの数え方。DB が応答しない形の障害では試行が後ろへずれる)。管理画面の promote で予定より前に走ったジョブは、予定の時刻に積み直す)。行を「保留中で予定が変わっていない」ときだけ取り分けてから送るので、複数の worker でも二重に送らず、送る前に投稿がまだ引用で公開範囲が対象かも確かめ直す。**保留でなくなったもの (承認・拒否・取り消し) には送らない** (答えが届いた時点で予定も消す) — Mastodon は `QuoteRequest` を受けると引用の状態を見ずに承認し直す (`Quote#accept!`) ので、取り消された引用を承認済みに戻してしまう (配送ジョブの遅延送信で試して、#3237 の敵対的レビューでこの回帰が見つかった)。**配送の queue では再試行しない** — 最初の送信も送り直しも 1 回きりで、届かなければ次の枠を待つ (配送の queue は積んだ後に状態を見ないので、何時間も後の再試行が承認・取り消しの後に届いてしまう)。**積んでから 5 分を過ぎたら送らない** — 相手のホストへの配送を止めている間 (ブレーカー) や流量を絞られている間は、配送の job が試行を消費せずに後へ回され続けるので、回数だけ 1 回にしても何時間も後に届きうる。期限付きの job は後へ回さずに捨てる (管理画面から失敗した job を再実行しても、期限を過ぎていれば送らない)。**配送の queue が 5 分以上詰まっているときも捨てられる** (期限は積んだ時刻から数える)。期限は enqueue した側の時計で決め、配送する側の時計で確かめるので、両者が別のホストで時計が大きくずれていると働かない。そのため**相手がおよそ 10 分 (最後の送り直しの期限まで含めて 15 分ほど) を超えて止まっていると、引用は保留のまま残る** (表示は RE: リンクのまま)。**予定より 3 分を超えて遅れた枠は送らずに使い切る** (Elythia が止まっていた間や、予定のジョブが失われた分。遅れて送っても取り込みとの競合は拾えない。ジョブだけが失われてプロセスが動き続けたときは、2 分ごとの保険の cron がその枠を処理し (3 分の許容を過ぎていれば送らずに使い切る)、次の枠の予定を積むので、次の枠は送られる)。対応していない相手 (本家 Misskey など) にも最大 3 回届く。**残る窓**: こちらが `Accept` をまだ受けていない (相手の配送待ち・こちらの inbox の滞留や再試行) 間は保留のままなので、送り直しの枠 (最後は約 10 分後) までに相手の作者が取り消していると、送り直しが相手側で承認し直す。同じ間に届いた取り消しの `Delete` は、こちらがまだ承認 URI を持たないので照合できず捨てられる。**相手が FEP-044f に対応しているかは見ない** — 対応していない実装は未知の activity として捨てる
- **承認が返ったら `Update` を配り直す。** `Accept` の actor が引用される投稿の作者で、`result` (承認の URI) が作者と同じホスト (`www.` を同一視しない) のときだけ受け、引用する投稿の `quoteAuthorization` に入れた `Update` を `Create` と同じ宛先 (フォロワー・直接の宛先・公開なら relay) へ送る。`updated` を付けないので、Mastodon は編集ではなく承認の付け直しとして扱い、第三者は承認を取得して確かめてから引用を表示する。**承認を受けるのは保留中のときだけ** (Mastodon と同じ)。一度承認されたら、別の承認 URI の `Accept` が届いても変えず配り直さない — 受けると、引用される作者が URI を変えるたびにこちらの利用者のフォロワー全員へ `Update` を送ることになる。拒否された後の `Accept` でも承認に戻さない。`Update` を届けられなければ inbox の再試行に任せる (承認の記録は消さず、「まだ配っていない」印だけで表す。記録を戻す形にすると、失敗と重なって届いた同じ `Accept` が成功扱いになり、inbox の重複除けが再試行を捨てて承認ごと失われる)。**承認を引けないとき (DB 障害) は `Update` を作らない** — 承認の抜けた `Update` を受けた Mastodon は、承認済みの引用を未承認に戻す (承認 URI が変わったとみなす)。票数の `Update(Question)` も同じで、その回は送らない。取得 (GET) と `Create` は承認なしで描画する。**そのとき受け取った相手では、承認の無い引用のまま残る** — Mastodon は既に持っている投稿を取り直しても引用を確かめ直さないので、RE: リンクの表示に落ちる (承認が変わって Update を送る機会が無い限り戻らない)。`Reject` は保留中の記録を「拒否された」にするだけで、引用する投稿は変えない。**承認の後に届いた `Reject` は取り消しとして扱う** (Mastodon の `Reject#reject_quote!` と同じ。下の「取り消しを受ける」)
- **ローカル同士の引用には自分で承認を発行する。** 第三者から見ると、ローカルの利用者どうしの引用も承認の要る引用なので、引用を作った時点で `QuoteRequest` に答えるときと同じ判定 (公開範囲・フォロー・ブロック) を通るなら承認を 1 つ作り、最初の `Create` から `quoteAuthorization` を付ける。**自分の投稿の引用には付けない** (FEP-044f。Mastodon も承認なしで通す)
- **取り消しを受ける** (段階 4)。引用される作者が承認を取り消すと、承認を object にした `Delete` が届く (Mastodon の `RevokeQuoteService`)。object の id が自分の引用の承認で、actor が引用される作者なら「取り消された」にし、承認を外した `Update` を配り直す (第三者は承認の抜けた `Update` を受けて引用を未承認に戻す)。承認の後に届いた `Reject` も同じ。取り消された後の `Accept` では承認に戻さない。照合は object の型が `QuoteAuthorization` か、型の無い id のときだけ行う (型の付いたノートの `Delete` と、object が actor 自身の `Delete` = アカウント削除では引かない)。**照合できなければ通常の `Delete` として扱う** — 承認の URI は相手のホストの任意の URI でありうるので、たまたま一致した別の `Delete` を飲み込まない。配り直しは承認のときと同じく、届けられなければ inbox の再試行に任せる
- **ブロックしたら出した承認を取り消す** (段階 4、**Elythia 独自**)。ローカルの作者が相手をブロックすると、その相手の引用に出していた承認を消し (承認は 404 になる)、承認を埋め込んだ `Delete` (`<承認 URI>#delete`) を作者のフォロワーと、相手がリモートなら相手の inbox へ送る。相手のサーバーが引用する投稿を配り直す。相手がローカルなら、引用する投稿の `Update` (承認なし) もこちらが配る。**Mastodon はブロックでは取り消さない** — Elythia は段階 2 でブロック中の `QuoteRequest` を `Reject` するので、ブロックする前に出した承認だけが残り続けていた。**相手からのブロックでは取り消さない** (承認を出したのは作者)。解除しても戻さない (相手が承認を取り直す)。承認は先に消すので、配送が届かなくても、相手が確かめ直せば失効する。`Delete` には `to` を付けない (フォロワー限定の投稿を指す承認を公開宛てとして出さない。Elythia の他の `Delete` と同じ)。**判定と承認の記録の間にブロックされた場合**に備えて、`QuoteRequest` に答えるときは承認を記録した後でブロックを確かめ直し、ブロックがあれば承認を消して `Reject` する (ブロックは「記録 → 承認を消す」の順なので、記録の後に確かめればそのブロックは見える。**確かめ直した後にブロックされる窓は残る** — そのときは消えた承認の `Accept` を送ることになる。第三者は承認を確かめて (404) 退けるが、**引用した相手のサーバーは `Accept` を確かめずに受ける** (Mastodon の `Accept#accept_quote!`)。取り消しの `Delete` が `Accept` より先に届くと相手はまだ承認 URI を持たないので照合できず、後から届いた `Accept` で承認済みになる (Mastodon が承認を定期的に確かめ直すまで。1 週間以上)。)`Reject` するときに消すのは**送ってきた相手の承認だけ** — 拒否の経路では引用する投稿を確かめていないので、引用 URI で消すと、作者をブロックした相手が他人の引用 URI を並べて他人の承認を消せる。Elythia の `Delete` は LD 署名を持たないので、Mastodon が転送した写しは第三者で検証に通らないが、相手のサーバーが引用する投稿の `Update` を配り直すので結果は同じになる。**配送はブロックの応答から切り離す** (#4557)。承認の行はブロックの中で消し、配送は承認ごとに `relationship:revokeQuoteApproval` のジョブを積む (3 回まで再試行)。ジョブを積めなかった分の配送は失われる
- **まだやっていないこと。** 利用者が個別の引用の承認を取り消す操作 (Misskey に対応する API が無い)、受け取った引用の承認の検証。受け取った引用は**従来どおり承認を見ずに表示する** (#3234 の論点)。**段階 3 より前に作った引用には承認を取りに行かない** (配り直しもしない)

### 3-7. リモートのアカウントの作成日時 (Elythia 独自)

本家は、リモートの人の `createdAt` を ID の日時から出す。ID はこのサーバーがその人を初めて知ったときに作るので、`createdAt` の意味は「このサーバーが知った日時」で、アカウントを作った日時ではない。Elythia はこれとは別に作成日時を持つ (#3465)。

- **actor の `published` を読む。** Mastodon は actor に `published` (アカウントを作った日。日付の単位) を載せる。リモートの actor を取得・更新するたびに読み、`user.accountCreatedAt` に入れる ([DB の差分](db.md))。RFC 3339 と日付だけの形 (`2017-04-08`) を受け付け、読めない値・2000 年より前 (単位の取り違えを拾う)・未来 (5 分を超える先) は捨てる。送られてくるたびに最新の値で上書きし、無い・読めないときは保存済みの値を残す
- **`published` を送らない Misskey 系は `/api/users/show` を見に行く。** 本家の renderPerson は `published` を送らない。保存しているソフトウェア名 (`instance.softwareName`) が Misskey 系なら、相手の `/api/users/show` (`requireCredential: false`) の `createdAt` を取って列に入れる。見に行くのは、その人からフォローを受け取ったときに列が空の場合だけで、一度取れたら二度と取りに行かない。取得は統計の取得 (`RemoteStatsFetcher`、#943) と同じ仕組み (待ち時間の上限 5 秒、成功 1 時間・失敗 5 分のキャッシュ、SSRF-safe transport、連合を切った相手へは出さない) を使う。時間切れや接続の失敗が起きたホストへは、5 分のあいだ誰の分も取りに行かない (応答しない相手のせいで、フォローを受け取るたびに処理が待たされないように。上限の直前で応答を返す相手は止められないが、actor の取得を遅らせるのと同じ程度で、新しい種類の問題ではない)。止めている間にフォローしてきた人の列は空のままになり、判定ではこのサーバーが知った日時を使う。列は空のときだけ書くので、その間に refresh が `published` を書いていればそちらが残る。失敗してもフォローの処理は続ける
- **既にいるリモートの人は一括で取り直さない。** 次にアカウント情報を取り直したとき (またはフォローを受け取ったとき) に埋まる。連合先への負荷を避けるため
- **相手が偽った日付は防がない。** 作成日時を偽るのは悪意のあるサーバーなので、ドメインのブロックなど別の手段で扱う
- **こちらの actor にも `published` を載せる。** `RenderPerson` がローカルの人の作成日時 (ID の日時、`2006-01-02T15:04:05.000Z` の形) を出す。ID は登録時に作るので、TS から移行した DB のローカルの人でも元の登録日になる。本家は出さないが、受け取る側は無ければ無視するだけのフィールドなので、連合の互換は崩れない
- **API には追加のフィールドで出す。** `createdAt` の値と意味は変えず、詳細なユーザーの応答に `accountCreatedAt` を足す ([API の差分](api.md))

### 3-8. 受信を拒否するソフトウェア (Elythia 独自)

連合相手のソフトウェア名とバージョンを条件に、ActivityPub の受信を拒否できる (#3362)。**upstream には受信側の設定が無い** (配送を止める `deliverSuspendedSoftware` だけがある)。

- **設定**: `meta."inboxSuspendedSoftware"` (`[{software, versionRange}]`)。管理画面の「配信停止中のソフトウェア」の隣に欄がある。API は `admin/meta` / `admin/update-meta` ([API の差分](api.md))
- **判定の規則は配送停止と同じ** (`core/federation/suspended.go` の `MatchSuspendedSoftware`、§3-3 の配送停止の行)。名前は大文字と小文字を区別せず、範囲は upstream と同じ semver で読み、`*` はどのバージョンにも当てる
- **判定する場所**: 受信の worker で、ドメインブロックと同じ `isBlocked` (`queue/processors/inbox.go`)。取りに行く経路は下の項目。HTTP 署名の署名者と、LD 署名で転送された actor の両方を見る。`Delete` / `Undo` も含めてすべて拒否する (ドメインブロックと同じ。例外を作ると、拒否したのに一部だけ通る形になる)
- **署名を検証する前に、keyId のホストでも見る。** 検証は署名者の actor を解決して保存するので、拒否する相手の分まで行と通信が増えるため。keyId は検証前で信用できない値だが、拒否の向きにしか使わない。当たらなければ、検証の後に DB で正規化したホストでもう一度見る
- **受け取ったと返してから捨てる** (HTTP は 202 のまま)。相手は拒否に気付かない。こちらの人から相手へのフォローは、相手の `Accept` を捨てるので申請中のまま残る。相手の `Undo Follow` も捨てるので、相手への配送も止めたいときは配信停止にも同じ行を書く
- **取りに行く経路と転送された投稿も止める** (#3563)。resolver の取り込みの入口 (`core/federation/resolver.go` の `hostAllowed`。actor の取得、投稿の取得、`Create` で届いた投稿の `attributedTo`) で、ドメインブロックと同じく `ErrHostNotAllowed` にする。拒否していない相手が拒否中のホストの投稿を `Announce` したときは、**まだ取り込んでいない投稿ならリノートごと捨てる** (`handleAnnounce` が取り込めなかったものとして受け取ったと返して終える)。**取り込み済みの投稿 (DB にある行や、リレー経由の一時保存に当たるもの) のリノートは作られる** (どちらもドメインブロックと同じ)。返信の連鎖や引用、リレーが流した URI も同じ入口を通るので取り込まない。まだ知らない利用者のメンションの解決と `users/show` (`RemoteUserResolver`) は、ドメインブロックと同じく WebFinger を投げる前に止める。`ap/show` は取りに行く前に `FEDERATION_NOT_ALLOWED` を返す (ドメインブロックと同じ応答。止めないと、取得した生の AP JSON をそのまま返す)。判定するのは、リクエストした URI のホストと、取得した文書の `id` のホスト (リダイレクトで別のホストの文書が返る場合) で、拒否中のホストの相手が別のホストの `id` を名乗る場合までは防がない。**既に DB にある投稿と actor は消さない** (ドメインブロックと同じ。拒否を設定する前に取り込んだもの)。投稿と actor は DB の行をそのまま返す。`users/show` の `{username, host}` 指定やメンションの解決で、最後の取得から 24 時間を過ぎた利用者を引いたときも、**取り直さずに保存済みの行を返す** (ドメインブロックは取り直しに失敗し、24 時間ごとに 1 回 `FAILED_TO_RESOLVE_REMOTE_USER` になる。受信の拒否は配送を止めない設計なので、こちらから出す投稿のメンションや DM の宛先から既知の利用者を落とさない)。**拒否中のホストの、まだ知らない利用者は解決できない** (取り込まない方針のため)。メンションや DM (specified) の宛先は届かず、フォローや引っ越し先の解決などもできない。拒否中のホストの、まだ知らない署名者からの受信は、署名の失敗として記録されることがある (ドメインブロックと同じ)。判定 (`SuspendedChecker.IsSuspended`) は、instance の行を、渡されたホストのまま (小文字と punycode だけ揃えた形) と、揃えた形 (末尾のドットと https の既定ポート `:443` を落とした形) の両方で引き、そのままの形の行を優先する。呼び出し元ごとにホストの書き方 (大文字、Unicode、末尾のドット、`:443`) が違う一方で、instance の行も末尾のドットや `:443` を持ちうるため。**相手の情報 (フォロワー数などの remote stats、`CanFetchOptionalRemoteData`) は取りに行く。** 取り込みではないので対象にしていない (ドメインブロックはこれも止める)
- **ソフトウェアが分からない相手は拒否しない** (配送停止と同じ)
- **相手の名前とバージョンは古いことがある。** 取り直すのは 24 時間を過ぎた後、次に受信か配送があったとき (同時に取りに行く数の上限で見送った場合や、Redis の障害中は延びる)。upstream と同じく、受信と配送のたびに、相手の nodeinfo が 24 時間より古ければ裏で取り直す (#3564。`core/instance/metadata_refresher.go`)。**受信を拒否した相手も取り直す** (拒否は署名の検証より前で止めるので、取り直さないと、相手が版を上げても拒否が続く)。ドメインブロックと連合の許可外の相手は、upstream と同じく取り直さない。配送で取り直すのは 2xx が返ったときだけで、`enableStatsForFederatedInstances` が無効なら取り直さない (upstream と同じ)。配信停止中の相手へは送らないので、その相手は受信の側で取り直す。取り直しは取得の失敗でも `infoUpdatedAt` を進めるので、同じホストは 1 日 1 回まで。プロセスをまたいだ重複は Redis のロックで防ぎ、1 プロセスで同時に取りに行くのは 4 ホストまで (超えた分は次の受信か配送で試す)。そのため相手が範囲の外の版へ上げても、次に受信か配送があってから取り直しが終わるまでは拒否されたままになる (逆に、拒否すべき版へ上げた相手が、その間は通り続ける)。急ぐときは管理画面のインスタンスの「Refresh metadata」(`admin/federation/refresh-remote-instance-metadata`) で取り直す
- **偽装は防がない。** 相手が公開するソフトウェアの情報に依存する
- **インスタンスの表示**: `federation/show-instance` / `federation/instances` の `isInboxSuspended` で、受信を拒否しているかを返す。`isSuspended` / `suspensionState` は配送の停止だけを表す本家の意味のまま

**`/.../` (正規表現) の範囲も Elythia 独自** (#3362)。`versionRange` を `/パターン/` (末尾に `i` で大文字と小文字を区別しない) と書くと、バージョンの文字列そのものに正規表現 (Go の RE2) を当てる。配送停止と受信の拒否の両方で使える。fork が付けるサフィックス (`2024.11.1-cherrypick-4.14.0` の `-cherrypick-4.14.0`) は semver ではプレリリースとして読まれ、fork 側の版で範囲を書けないため。upstream の semver は `/.../` を範囲として読めずどれにも当てないので、意味を足しても upstream の設定とぶつからない。バージョンが無い相手には当てない。**`/.../` の形なのにコンパイルできないパターンと、閉じる `/` の後に `i` 以外が続くもの (`/x/I`、`/x/g` など) は、`admin/update-meta` が保存の時点で `INVALID_PARAM` にする** (判定では何にも当たらないだけで、管理者が気付けないため)。閉じていないもの (`/1.2.3` など) は semver の範囲として読む (範囲としても不正なので当たらない)。`//` はバージョンを持つすべての相手に当たる。RE2 は入力の長さに比例する時間で動くので、管理者が書いたパターンで判定が遅くなることは無い

### 3-9. ローカルアカウント単位の連合制御 (Elythia 独自、#3852)

ローカル利用者は `pending` / `off` / `on` を持つ。`pending` はElythia独自で、公式クライアントは登録時に明示する。状態引数を省略する既存Misskey互換クライアント/API利用者は `on` として扱う。`pending` 中は外部参照と連合操作を拒否するが、投稿は通常どおり保存し、配送だけを抑止する。`off` へ確定すると既存投稿を一括で `localOnly` に変換し、OFF中に作成する投稿も強制的に `localOnly` とする。再度 `on` にしてもこれらの投稿は `localOnly` のまま。最初の外部参照を観測した `on` は `off` に戻せず、ON化で必要な鍵を用意する。既存アカウントは導入時に `on`・外部参照済みとして移行する。公開プロフィールとOGPのHTML閲覧は継続する。WebFinger / ActivityPubの応答はCDNやリバースプロキシでキャッシュせず、`no-store` を尊重する。仕様と遷移の詳細は[ローカルアカウントの連合制御](../design/local-only-accounts.md)を参照。

本文中の外部参照は、署名・Digestなどの受信admissionを通過した後に調べる。共有inboxへの署名なしリクエストは、本文を読み取った後に `admitInbox` が401で拒否するため、本文に含まれる参照の観測には進まない。一方、個別inboxのURLに宛先として含まれるローカルActorは、受信admissionより前にリクエスト経路で観測する。本文から調べるのは重複を除いたローカルActor URIとNote URIの合計64件までで、任意の文章中のURLやリモート利用者の人数を数える上限ではない。

### 3-10. ノートの編集日時 (Elythia 独自、#4318)

本家はノートの編集を持たず、リモートの `Update(Note)` も取り込まない。Elythia は編集を取り込む (上の各節) ので、いつ編集されたかも `note.updatedAt` に持つ ([DB の差分](db.md))。

- **`updated` があれば、その日時を編集日時にする。** Mastodon などは編集のときにだけ Note に `updated` を付ける。読めない値と、未来 (5 分を超える先) か 10 年より前の値は無いものとして扱う (`published` と同じ)
- **投稿した時刻より後でない `updated` は編集として数えない。** 編集していなくても `published` と同じ値を `updated` に付ける実装があるため。投稿した時刻はノートの ID から取り、ID はミリ秒までしか持たないので、ミリ秒で切ってから比べる (マイクロ秒を持つ `published` を写した `updated` も数えない)
- **`updated` が保存済みの編集日時より古い `Update` は反映しない。** 届く順序が入れ替わった古い版で、新しい本文を上書きしないため。並行に処理されて両方が判定を通ったときのために、書き込みも「保存済みの編集日時が NULL か、それより後でない」行だけに当てる。**捨てるのはノートの行だけ** — 絵文字・添付の行は判定の前に書く (どの `Update` でも同じ) ので、並行に処理されて負けた古い版の絵文字の画像の URL が残ることがある。次に届く `Update` か、絵文字の取り直しで戻る。**同じ日時の `Update` は反映する** — 編集済みの投稿は、引用の承認の付け直しなどで送り直されても `updated` が変わらない (Mastodon) ので、捨てるとメンション・絵文字・`url` の取り直しや連合のルールの判定のやり直しまで飛ぶ。`updated` の無い `Update` は順序を比べられないので、これまでどおり反映する
- **`updated` が無ければ、本文・CW・添付のどれかが変わったときだけ、受け取った日時まで編集日時を進める。** 保存済みの編集日時がそれより後 (送り手の `updated` は 5 分先まで受ける) なら戻さない。`updated` の無い `Update` は順序を比べられないので、保存済みの編集日時に関わらず、これまでどおり反映する。 `updated` の無い `Update` は、引用の承認の配り直し (3-6) のような付随情報の更新でも届くので、中身が変わっていなければ編集済みにしない。**中身の比較は保存した値で行う** — 古い版の Elythia で取り込んだ投稿は、本文の変換の違いで送り直しでも本文が書き換わりうる (書き換え自体はこれまでと同じ)。添付の取り込みに失敗して添付が減ったときも同じで、そのときは編集済みになる
- **既知の限界。** 保存する編集日時は 1 つなので、送り手の `updated` (相手の時計) と、`updated` の無い `Update` で入れた受け取った日時 (こちらの時計) を区別できない。同じ送り手が `updated` の無い `Update` で本文を変えた後に `updated` 付きの編集を送り、相手の時計がこちらより遅れていると、その編集は古い版として捨てられる (1 つの送り手が両方を混ぜるのはまれ)。また、中身の比較には連合のルール (3-5) が付ける CW も入るので、取り込んだ後に足したルールの CW が `updated` の無い `Update` で付くと、投稿者が編集していなくても編集済みになる
- **取り込む前に編集されていたノートも、`updated` があれば編集日時を持つ。** 判定は上と同じ
- **API には追加のフィールドで出す。** 編集されたノートにだけ `updatedAt` を足す ([API の差分](api.md))
- **ローカルの編集 (`notes/update`、#4319) は、連合先へ `Update` で配る (#4320)。** 投票付きのノートは `Update(Question)`、それ以外は `Update(Note)`。宛先は作成の `Create` と同じ (フォロワー・specified の宛先・直接の宛先・公開なら relay) で、プラグインの配送先の絞り込み (#4199) も同じく掛ける。**編集で外したメンション先と、編集前に public だったときの relay にも届ける** — `Create` で古い本文を受け取った相手に、古い版を残さないため (宛先の to / cc は編集後のまま)。ローカル限定のノートと、連合を保留中・オフにしている利用者 (配る時点で DB から引き直す) の編集は配らない (`Create` も配っていない)。配る中身は primary から読み直したノートで、Note に編集日時を `updated` として載せる
- **ローカルの編集の日時は、保存済みの値より必ず 1ms 以上進めて書く。** Mastodon は `updated` が保存済みの編集日時より新しい `Update` だけを編集として扱い、`updated` はミリ秒まで送る。同じミリ秒の中の 2 回の編集や、時計の遅れたプロセスでの編集で値が進まないと、2 回目の編集が Mastodon で捨てられる
- **受け取る側では、`Update(Question)` の `updated` が保存済みの編集日時より新しければ、票数に加えて本文・CW・添付も反映する。** 投票付きのノートの編集 (Elythia・Mastodon) はこの形で届く。`updated` が無いか同じ (票数だけの配り直し) なら、これまでどおり票数だけを書く (投票のたびに本文の取り込みを走らせない)。**このため、`Update(Note)` と違って同じ日時の編集は捨てる** — Mastodon の `updated` は秒単位なので、Mastodon の投票付きの投稿を 1 秒以内に 2 回編集すると、2 回目の本文は取り込まない。**選択肢は変えない** — 本文・CW・添付だけを差し替え、選択肢を変えた編集が届いても選択肢は古いまま残る (票数は選択肢の名前で突き合わせるので、名前の変わった選択肢の票数も更新されない)
- **編集で外したメンション先には、編集後の本文が届く。** フォロワー限定のノートで、フォロワーでない相手のメンションを外す編集をすると、その相手はこちらでは読めなくなるが、`Update` で新しい本文を受け取る。相手は `Create` で古い本文をすでに受け取っているので、古い版を残さないことを優先した
- **編集したノートの `updated` は、取得 (GET) と、引用の承認・投票数の配り直しの `Update` にも載る。** 値は保存済みの編集日時なので、Mastodon は「より新しい編集」とは見なさず、付随情報の更新として扱う。Elythia の受け取り側も、同じ日時の `Update` は反映するだけで編集日時を変えない (上の「同じ日時の `Update` は反映する」)

### 3-11. 受信を止める IP (Elythia 独自、#4340)

管理者が指定した IP アドレスか CIDR の範囲からの受信 (inbox への POST) を断る。**upstream には無い** (止めるにはドメインブロックか、nginx や CDN の設定しかない)。ドメインを取り直してはサーバーを立て直す相手でも、同じマシンから送ってくる限り止めるため。

- 一覧は `meta."inboundBlockedIps"` で、`admin/update-meta` で書く (管理者だけ。`admin/meta` も管理者だけなので、一覧が見えるのも管理者だけ)。1 つのアドレスか範囲で、正規の形に揃えて保存する。**IPv4 で /16、IPv6 で /32 より広い範囲は保存のときに弾く** (`INVALID_INBOUND_BLOCKED_IP`)。1 行の書き間違いで多くのサーバーからの受信が止まらないようにするため。行は 1000 まで (受信のたびに一覧を照合するため)
- inbox のハンドラで、**本文を読む前に**送り元の IP (記録 #4339 と同じく `trustProxy` に沿って求めたもの) を照合し、当たれば 403 を返す。止めた受信は、相手のホスト (署名の keyId の申告値。確かめる前なので信頼しない) と IP を、当たった行ごとに 1 分に 1 回までログに残す (`inbox: refused a delivery from a blocked IP`。範囲の中で送り元を散らされてもログが膨らまないよう、IP ごとにはしない)
- 設定を読めないときは止めない (DB の瞬断のあいだに全サーバーからの受信を止めないため)
- 止めるのは受信だけ。アカウントや投稿の取得 (GET) と、こちらからの配送は止めない。プラグイン同士の通信 (#2476) も対象外
- ハンドラより前に、全体の認証の middleware がトークンを探して本文を読むことがある (`Content-Type: application/json` のとき。64KB の上限まで)。止めることは回り込まれないが、その相手の本文を一切読まないわけではない
- 止める前に、その IP や範囲から送ってきたサーバーを `admin/federation/inbound-ips` (#4339) で見られる (`ip` に範囲も渡せる)。**配送を中継するサービスや大きなホスティングでは、多くのサーバーが同じ IP から送ってくる** ので、そこを止めると正規のサーバーも止まる
- 前段 (`trustProxy`) の設定を誤ると、どの受信も前段のアドレスから来たように見え、止めたい相手を止められないか、前段のアドレスを書くと全部を止めてしまう ([configuration.md](../configuration.md))
- TS へ戻すと一覧は読まれず、止まらない


### 3-12. 関係の無いサーバーから届いた投稿を受け取らない (Elythia 独自、#4433)

inbox に届いた投稿 (Create) とリノート (Announce) のうち、このサーバーと関係の無いものを取り込まずに捨てる。**upstream は、投稿者と配送者の一致・ホストの一致だけを見て取り込む** ので、フォロー関係の無いサーバーが送り付けた公開の投稿がそのままグローバルタイムラインに載る。基準は Mastodon の `related_to_local_activity?` を元にした。

- 受け取るのは、次のどれかに当たるもの
  - 投稿者 (Announce ならリノートした人) を、このサーバーの誰かがフォローしているか、フォローを申請中
  - LD 署名で転送された活動で、転送した人 (HTTP 署名の署名者) を、このサーバーの誰かがフォローしているか、フォローを申請中 (Mastodon は、ローカルの利用者への返信をその利用者のフォロワーへ転送する)
  - `tag` の `Mention` に、実在するローカルの利用者がいる。凍結・削除された人と、システムアカウント (instance.actor・relay.actor など) は数えない (通知を読む人がいない。id はこちらの署名の keyId で相手に知られている)
  - フォロワー限定・指名の投稿で、宛先 (`to` / `cc`。Create の宛先も合わせる) に、上と同じ条件のローカルの利用者がいる
  - ローカルの投稿 (投稿者がローカルのもの) へのリプライか、このサーバーの誰かがフォローしている人の投稿 (取り込み済みのもの) へのリプライ。`{url}/notes/<id>` の形でも、取り込んだリモートの投稿の id はローカルの投稿としない
  - ローカルの投稿の引用 (`_misskey_quote` / `quoteUrl`)、ローカルの投稿のリノート
  - 購読しているリレーが届けたもの (リレーが投稿者として送るものと、Mastodon 系のリレーが元の Create / Announce を LD 署名のまま転送するもの)
- Mastodon と違うところ
  - 公開・ホームの投稿では、`to` / `cc` にローカルの利用者がいても数えない。取り込みがメンションを作るのは `tag` の `Mention` だけで、`cc` に書いただけでは誰にも知らされない。数えると、`cc` に誰かの URI を 1 つ足すだけで、誰にも気付かれずにグローバルタイムラインへ載せられる
  - FEP-044f の `quote` / `quoteUri` は数えない。取り込みは引用先を `_misskey_quote` / `quoteUrl` でしかつながないので、数えると引用された側に何も起きないまま通せる (Mastodon は `_misskey_quote` も並べて付ける)
  - 個人の inbox に届いただけでは関係があるとしない。宛先を個人の inbox に変えるだけで通せてしまうため
- 判定は取り込みの前 (Announce は対象を取りに行く前) に行う。捨てる投稿のリプライ先や引用先を、こちらから取りに行かない。知らない投稿へのリプライは関係が無いものとし、取りに行って確かめない
- 捨てた投稿は、連合の失敗の記録 (#4418) に理由 `unrelated_note` で残す。束ね方はほかの受信の失敗と同じ (ホスト・actor・個人の inbox の持ち主・理由ごとに 1 分に 1 行) で、確かめた受信の 1 分あたりの上限も本物の失敗と分け合う。多くのホストから大量に送り付けられた分だけ、本物の失敗の記録が上限から落ちることがある。LD 署名で転送されたものは、転送した側のホストで残る。コレクションの中で捨てた項目は残さない。inbox の応答は今までどおり 202 で、送り直させない
- 照会に失敗したとき (DB の不調) と、設定が読めないときは受け取る。連合の投稿を黙って捨てない。フォローの照会は読み取り用の複製ではなく主の DB から読み、フォローした直後に届いた投稿を複製の遅れで捨てない
- 設定は `meta."rejectUnrelatedNotes"` (既定 `true`) で、コントロールパネルの全般の「連合」の欄で切り替える。切ると upstream と同じく取り込む
- 変わらないもの: ap/show や検索での取得、チャットのメッセージ (`_misskey_talk`)、下に書いたもの以外の activity。既に取り込んだ投稿は消さない
- **Create / Announce の外の経路 (#4436)**: 同じ設定が有効なあいだ、次の経路でも関係の無い投稿を取り込まない
  - `Like`・`Undo(Like)`・`Undo(Announce)` は、対象の投稿を DB からだけ引き、無ければ何もせず受け取る (upstream の `like` / `undoLike` が `fetchNote` で DB だけを引くのと同じ)。以前の Elythia は取りに行って取り込んでいた。Misskey はリアクションを、リアクションした人のフォロワーにも配るので、フォローしている人がリアクションした他のサーバーの投稿を次々に取り込んでいた。照会に失敗したときは送り直させる。`Undo(Announce)` の object が別名 URL (`/@user/1` で、文書の id は `/notes/1`) で DB から引けないときは、送ってきた人をこのサーバーの誰かがフォローしていれば以前どおり取りに行く (設定が有効なあいだにリノートを作れるのは主にフォローされている人なので、消し残さない。#4433 より前や設定を切っていたあいだのリノート、フォローされている人が転送したリノートは消え残ることがある)。`Undo(Like)` はフォローされている人でも取りに行かない (Misskey はリアクションの取り消しもフォロワーに配るので、取りに行くと他のサーバーの投稿を取り込む。設定が有効なあいだのリアクションは DB にある投稿にしか作らない。#4436 より前や設定を切っていたあいだに別名 URL で付いたリアクションは消え残ることがある。upstream の `undoLike` も DB だけを引く)
  - `Add` (ピン留めの追加) は、対象が知らない投稿なら、送ってきた人をこのサーバーの誰かがフォローしている (申請中を含む) ときだけ取りに行く。そうでなければ捨て、連合の失敗の記録に `unrelated_note` で残す (ローカルの投稿を指すものは、本人の投稿でないので今までどおり黙って捨てる)。**upstream は取りに行く**
  - actor を取り込むとき (初めて知ったとき・取り直しの期限が切れたとき) のピン留めの一覧 (featured) は、その actor をこのサーバーの誰かがフォローしている (申請中を含む) ときだけ取りに行く。**upstream はいつも取りに行く**。署名を確かめるための actor の取り込みは Create / Announce の判定より前に起きるので、以前は捨てる投稿を送っても、送った actor のピン留め (最大 5 件) が入っていた
  - ピン留めは、ログインしている人がリモートの人のプロフィール (`users/show` の単体の取得) を開いたときにも、裏で取りに行く。フォローされている人も含める (フォローされていないうちに取り込まれた人をフォローした直後は、actor を取り直すまでピン留めが無いので、開いたときに埋める)。1 人につき 24 時間に 1 回まで (間隔は Redis に置く。置けなければ取りに行かない) で、同時に 4 件まで (混んでいたら取りに行かず、次に開いたときに取りに行く)。その応答には間に合わない。未ログインの閲覧では取りに行かない (クローラにこちらから相手のサーバーへ要求を出させない)。acct で開いた `users/show` は 24 時間を過ぎた人を取り直すが、そこでもフォローされていない人のピン留めは上の規則で飛ばすので、これが無いとフォローされていない人のピン留めが出ないか、古いまま残る
- TS へ戻すと列は読まれず、upstream と同じく取り込む

### 3-13. 猫耳と「にゃ」化を分ける (Elythia 独自、#4499)

本家は、猫 (`isCat`) の人の投稿を、表示する側の画面で「にゃ」化する。Elythia は、猫耳はそのままで「にゃ」化だけを止める設定を持つ。

- **Person に `speakAsCat` を載せる。** 語は Firefish が決め Sharkey も使う `firefish:speakAsCat` (`https://joinfirefish.org/ns#speakAsCat`) にし、Person の context に定義を足す。常に載せ、「にゃ」化しない人は `false`。プロフィールの更新で送る Update(Person) は中の Person の context を外すので、外側の context にも同じ定義を足す (本家系の受け手は、LD 署名で届いた Update を compact した本文の Person をそのまま使うため、定義が無いと値が落ちる)
- **Misskey へは今までどおり。** 本家は `speakAsCat` を読まないので、`isCat` だけを見て「にゃ」化する
- **受け取るときは、値があれば `true` のときだけ「にゃ」化する** (Sharkey と同じ)。無いとき (Misskey) と `null` は「にゃ」化する。actor を取得・更新するたびに読み、無くなったら「にゃ」化に戻す。既に取り込んだ Firefish / Sharkey の人は、次に取り直すまで「にゃ」化される
- LD 署名で届いた活動を compact する受信用の context (`ld.InboxCompactContext`) にも同じ語を足した。本家の CONTEXT には無い。今は compact した本文から Person を読む処理は無く (Elythia は Update(Person) を受けたら actor を取り直す)、読むようになったときのための備え
- 保存は `user."noSpeakAsCat"` ([DB の差分](db.md))、API は `speakAsCat` ([API の差分](api.md))

### 3-14. アバターデコレーションの連合 (cheripia の形式、#4262)

アバターデコレーションを、cheripia (cheripia-dev/cheripia#35) が決めた形式で送り、受け取る。**upstream は連合しない** (リモートの人の装飾は出ない)。相手と同じ形式にしたので、cheripia とは互いに装飾が描かれる。名前空間は cheripia の `kozakura` (`https://activitypub.kzkr.xyz/ns#`) をそのまま使う。

送る側:

- Person に `_cheripia_decorations` (`<actorのid>/collections/decorations`) を常に載せる
- `GET /users/:id/collections/decorations` が OrderedCollection を返す。項目は `type: Decoration` で、`image` (`Image` の `url` / `name` / `summary`、`sensitive: false`)、`required_properties` (常に `[]`)、`angle` / `flipH` / `offsetX` / `offsetY` / `scale` / `opacity` を持つ。装飾が無くても `orderedItems` は空の配列で出す
- 値は保存の単位から送る単位に直す。`angle` は 1 周 = 1 から radian に (× 2π)、`offsetX` / `offsetY` / `scale` は画像の大きさ (アイコンの 2 倍) = 1 からアイコンの一辺 = 1 に (× 2)。`flipV` は Elythia が持たないので送らない
- カスタム絵文字の装飾 (#2975) も、画像の URL と今の名前を持つ通常の項目として送る。絵文字の名前は送らない (相手に同じ絵文字が無くても描けるように)。packer が出さないもの (カタログから消えた装飾、削除・センシティブ・リモートの絵文字) は載せない。ローカル限定の絵文字 (#1868) は、表示はするが載せない
- 絵文字を削除したとき・センシティブにしたとき・ローカル限定にしたときは、着けている人の Update(Person) を出す。名前の変更と画像の差し替え、センシティブ・ローカル限定を外したときは出さない (次に相手が actor を取り直すまで古い表示が残る。外したときは、相手はそれまで装飾を描かない)。カタログの装飾の画像を差し替えたときも出さない。絵文字の zip のインポートは同じ名前の絵文字を消して作り直す (id が変わる) ので、古い id を着けていた人の装飾は連合からも外れるが、このときも出さない
- `Cache-Control` は、ほかの AP のコレクションと同じ `no-store`。cheripia は `public, max-age=180` を付けるが、ローカル専用への切り替え (§3-9) ですぐに止める必要がある。連合を止めている (`federation: none`) ときは 403。凍結した人と退会した人は、actor と同じく 404
- 送信と受信の `@context` に、cheripia と同じ語 (`_cheripia_decorations` / `Decoration` / `required_properties` / `angle` / `flipV` / `flipH` / `offsetX` / `offsetY` / `scale` / `opacity`。数値は `xsd:double`、真偽は `xsd:boolean`) を足した。`required_properties` は空の配列なので、LD 署名の正規化には現れない (cheripia も同じ)
- nodeinfo の `metadata.features` に `https://activitypub.kzkr.xyz/ns#_cheripia_decorations` を載せる (cheripia と同じ IRI)

受け取る側 (cheripia の `remoteDecorationsFromAp` と同じ規則):

- actor を取り込む・取り直すとき (Update(Person) を含む) に、コレクションを読んで `user.avatarDecorations` に書く
- コレクションの `id` があれば actor と同じ origin であること。読めない `id` は不一致と同じに扱う。`orderedItems` が無く `first` を辿ったときは、ページの `partOf` がコレクションの URI と一致すること。**コレクションの URI は actor と同じホストに限る** (featured と同じ。cheripia は取った後の `id` だけを見る)。actor に埋め込まれたコレクションは、`orderedItems` か `first` を持つときだけ中身を読み、どちらも無い参照だけのオブジェクトは `id` を URI として同じ条件で取りに行く (cheripia は埋め込みの中身を読まず、常に `id` から取る)
- コレクションは OrderedCollection であること (cheripia と同じ)。featured と違い `Collection` は受けない。type が違うときは今の装飾を残す
- 項目は先頭 16 件まで。URI だけの項目は actor と同じホストのものだけを取りに行き (cheripia はホストを縛らないが、項目を全部インラインで送るので読めなくなるものは無い)、1 件でも取れなければ、コレクション自体を取れないときと同じく今の装飾を残す
- `required_properties` に対応していない名前 (`flipV` を含む) か、文字列でない要素がある項目は飛ばす。配列でない値は 1 要素として読む (cheripia と同じ。JSON-LD の compact は 1 要素の配列を値 1 つに潰す)。画像の URL は https・host あり・userinfo なし・NUL なし・1024 文字以下で、メディアプロキシで包める形であること
- 値は保存の単位に戻し、`i/update` の範囲に丸める (`angle` は 1 周で正規化、`offsetX` / `offsetY` は ±0.25、`scale` は 0.1〜1.5、`opacity` は 0.1〜1)。cheripia の `scale` の下限は 0.5 で、Elythia から送った 0.5 未満の値は相手で 0.5 に丸められる
- `_cheripia_decorations` が無い actor と、空のコレクションは装飾なしにする。cheripia は旧来の REST の方式に戻るが、Elythia はその経路を持たない (#3001 で取り下げた)
- 画像は保存せず、`avatar_decoration` に行も作らない (cheripia は `(host, 画像の URL)` で行を共有し、使われなくなった行を日次で消す)。要素は `remoteUrl` を持ち、`id` は `remote:` と画像の URL のハッシュで、カタログの id と衝突しない。packer は `remoteUrl` をメディアプロキシで包んで返す
- TS へ戻すと、リモートの装飾は描かれない (本家の packer はカタログに無い id を落とす)。ローカルの人の装飾は連合しなくなる

描き方 (frontend):

- `MkAvatar` と埋め込み (`frontend-embed`) の `EmAvatar` で、変換 (rotate / scale / translate) の基準を、画像ではなくアイコンの枠に置く (cheripia と同じ)。正方形の画像では以前と同じ位置になり、縦長・横長の画像では縦の基準が画像の高さからアイコンの高さに変わる。置き方は `frontend-shared/js/avatar-decoration-style.ts` の 1 か所で組み立てるので、埋め込みでも大きさ (#2975) と不透明度が効く (upstream の `EmAvatar` は大きさを持たない)
