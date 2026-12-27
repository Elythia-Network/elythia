# アカウント削除ポリシー

Related #3207

## 対象

`canDeleteAccount` と `canPurgeAccount` は、利用者本人が
`i/delete-account` を実行する場合だけに適用する。管理者による削除、リモート
actor の削除、ノート・ドライブの個別削除 API の挙動は変更しない。

- `canDeleteAccount`: 本人退会を許可する。明示的な `bool true` の場合だけ許可し、
  `false`、欠落、bool 以外は 403 にする。管理者にも bypass はない。
- `canPurgeAccount`: 退会したアカウントを物理削除してよいかを決める。物理削除
  では、ノート・ページ・ドライブファイルを消してから `user` と `user_profile` を
  消す。明示的な `bool true` だけが物理削除を許可する。`false`、欠落、bool 以外は、
  アカウントの行もノート・ページ・ドライブファイルも残す (論理削除)。

残したアカウントは、後から管理者が `admin/delete-account` で削除できる。この経路は
`canPurgeAccount` を見ないので、残したノートなども含めて消える。

両ポリシーの既定値は `true` で、未設定の instance は従来の本人退会・物理削除
動作を維持する。

## 解決と enqueue

本人退会では checked resolver を資格情報や 2FA に触る前に一度だけ呼び、同じ
結果から二つのポリシーを読む。resolver、`meta.policies` の取得、または JSON
decode に失敗した場合は 500 とし、削除フラグ、2FA token、token/WebSocket
失効、ActivityPub Delete、queue enqueue の副作用を発生させない。

`canPurgeAccount` の判断は enqueue 時点で `preserveAccount` に固定する。worker は
role/base policy を再解決しない。これにより enqueue 後の role 変更で同じ job の
結果が変わらない。

本人退会の checked resolver は、`canDeleteAccount` / `canPurgeAccount` を宣言する
plugin provider だけを呼ぶ。これらに影響できない provider の失敗で退会を拒否しない。
対象 provider の失敗、`meta.policies` の取得失敗、JSON decode 失敗は 500 にする。

unchecked resolver の既存 consumer は error を捨てる従来の fallback を維持する。
base policy を読めない場合は default と native role override から計算し、従来どおり
plugin provider も呼ぶ。checked consumer だけが meta の失敗を fail-closed に扱う。

## worker の動作

`preserveAccount` は既存の `soft` とは独立している。`soft=false` かつ
`preserveAccount=true` の場合、worker は最初に資格情報を削除する。対象は `access_token`、`auth_session`、`user_security_key`（パスキーを含む）、
`password_reset_request`、`sw_subscription`、secret を含む `webhook` の行と、
`user.token`、`user_profile` の password・メール確認コード・TOTP secret・一時 secret・
backup code である。2FA・パスキー・passwordless login の有効フラグも解除する。
削除済みローカルユーザーだけを対象に、トランザクション内で実行する。
失敗や未配線時にはジョブを再試行し、次の段階に進まない。
再試行は冪等で、他ユーザーの資格情報や remote soft delete は変更しない。

続いて、follow/follower 行を削除する。配送を止めるためで、保持するかどうかに
よらない。

次の3種類は、`soft=false` かつ `preserveAccount=true` のときは**削除しない**。
`canPurgeAccount=false` は DB から物理削除せずに論理削除で残すための指定なので、
アカウントの行と同じく残す。それ以外 (物理削除する場合と、リモートの利用者) は
従来どおり削除する。

1. ノート (削除する場合は、プラグインが配送先の条件として書いた値も片付ける)
2. ページ（`PageRepository.Delete` を通し、参照ノートの `pageCount` を減らす
   #3293 の処理を維持）
3. ドライブファイル

その後、`soft=false` かつ `preserveAccount=false` の場合だけ `user` 行を物理削除
する。`preserveAccount=true` では `user` と `user_profile` を保持する。

この保持は匿名化ではない。username、プロフィール、その他 `user` /
`user_profile` に残る識別情報はそのまま保持される。さらに、最後の `user` 削除に
伴う FK cascade が起きないため、ノート・ページ・ドライブファイル以外の user 子行も
保持される。現行 schema での主な例は次のとおり。

- security / audit: `user_keypair*`、`user_publickey*`、`signin` の履歴
- integration: user 所有の `app`
- content / relationship: `flash`、`gallery_post`、`clip`、`antenna`、`note_draft`、
  chat room/message/membership/invitation、reversi/bubble-game record、`registry_item`、
  `user_list`、role assignment、block/mute など

上記の保持対象は匿名化・削除しない。

### 保持したコンテンツの見え方

保持したノート・ページ・ギャラリーの投稿は、モデレーター以外には見せない (#4385)。

ノートの判定は、凍結した利用者のノートを除く判定に相乗りする。凍結の判定
(`model.User.HiddenFromNonModerators`、SQL では `repository.hiddenAuthorSQL`) は、
`isSuspended` に加えて「`isDeleted` かつローカル」も真にする。退会の処理は
`isSuspended` も立てるが、そこに頼らない。これで、凍結した利用者のノートを除く
経路 (タイムライン、チャンネル、ハッシュタグ、検索、注目のノート、ロールのノート、
アンテナ、返信・子のノート、通知、ストリーミング、RSS) は、もとから出さなくなる。
凍結の判定は本人に加えて返信先と引用元の著者も見る (`notesfilter.ApplySuspended` と
SQL の `applyTimelineFilter` で同じ 3 author)。活動中の利用者が退会した利用者へ
返信・引用したノートも、これらの経路には出ない。
凍結した利用者のノートを本家と同じく返す経路には、退会の判定
(`notesfilter.IsDeletedLocalAuthor`: `isDeleted` かつローカル) を別に掛ける。

| 経路 | モデレーター以外 | モデレーター |
|---|---|---|
| `notes/show` | `NO_SUCH_NOTE` | 返す |
| `notes/show` で、返信先・引用元が退会した利用者のノート | 埋め込みの本文を伏せる (`isHidden`) | 返す |
| `notes` (`noteIds` 指定) / `notes/show-partial-bulk` | 除く | 返す |
| `notes/conversation` の起点 | `NO_SUCH_NOTE` | 返す |
| `notes/conversation` の祖先と、祖先の返信先・引用元 | 本文を伏せる (`isHidden`) | 返す |
| `notes/renotes` の起点 / `notes/state` | `NO_SUCH_NOTE` | 返す |
| `notes/translate` | `CANNOT_TRANSLATE_INVISIBLE_NOTE` | 翻訳する |
| `notes/reactions` (誰がリアクションしたか) | 退会した利用者のリアクションを除く | 除く |
| `notes/reactions` の起点が退会した利用者のノート | 返す (凍結と同じ) | 返す |
| `users/notes` | 空配列 | 返す |
| `users/show` の `pinnedNotes` で、引用元・返信先が退会した利用者のノート | 埋め込みの本文を伏せる (`isHidden`) | 返す |
| `users/reactions` | `NO_SUCH_USER` | 返す |
| `ap/show` の自ホストの `/notes/<id>` | `NO_SUCH_OBJECT` | 返す |
| ノートの一覧 (`noteIds` 無しの `notes`、タイムライン、`notes/renotes` / `notes/replies` / `notes/children` / `notes/mentions`、アンテナ、チャンネル、ロール、検索など)。返信先・引用元が退会した利用者のノートも | 除く | 除く |
| `notes/polls/recommendation` | 除く | 除く |
| 引用の引用・リノート先の返信先 (2 段目の埋め込み) | 外す (ID だけ残る) | 外す (ID から `notes/show` で読める) |
| `clips/notes` / `i/favorites` | 除く | 除く |
| リアクション・お気に入り・クリップへの追加・投票・スレッドのミュート | `NO_SUCH_NOTE` | `NO_SUCH_NOTE` |
| `notes/create` のリノート・返信の対象 | `NO_SUCH_RENOTE_TARGET` / `NO_SUCH_REPLY_TARGET` | 同じ |
| `notes/drafts/create` / `update` で新しく指す返信・引用の対象 | 対象が無いときと同じエラー | 同じ |
| `notes/drafts/*` の応答の `reply` / `renote` | `null` | 返す |
| `channels/show` の `pinnedNotes` (返信先・引用元が退会した利用者のノートも) | 除く | 除く |
| 投票の終了の通知 (`pollEnded`) | 送らない | 送らない |
| 返信先・引用元が退会した利用者のノートの通知 (返信・引用・メンションなど) | 出さない | 出さない |
| ストリーミングでのノートの購読 (`subNote`) | 購読させない | 購読させない |
| `/notes/:id` / `/notes/:id/activity` と、利用者の outbox / featured / followers / following (ActivityPub) | 404 | 404 |
| `/@user.rss` などのフィード | 404 | 404 |
| ノートと利用者のページの HTML の OGP | 出さない | 出さない |
| 引用・返信のノートのページの OGP の要約 (`RN:` / `RE:`) | `(⛔)` にする | `(⛔)` にする |
| ギャラリーの投稿のページの HTML の OGP | 出さない | 出さない |
| `/embed/notes/:note` | 文脈なしのシェル | 文脈なしのシェル |
| `pages/show` | `NO_SUCH_PAGE` | 返す |
| `users/pages` | 空配列 | 返す |
| `pages/featured` | 除く | 除く |
| `i/page-likes` | 除く | 除く |
| `pages/like` / `page-push` | `NO_SUCH_PAGE` | `NO_SUCH_PAGE` |
| `pages/unlike` / `gallery/posts/unlike` | 外せる (凍結と同じ) | 外せる |
| `gallery/posts/show` | `NO_SUCH_POST` | 返す |
| `users/gallery/posts` | 空配列 | 返す |
| `gallery/posts` / `gallery/featured` / `gallery/popular` / `i/gallery/likes` | 除く | 除く |
| `gallery/posts/like` | `NO_SUCH_POST` | `NO_SUCH_POST` |

個別に読む経路はモデレーターに見せ、一覧と操作はモデレーターにも出さない。
モデレーターは個別の `notes/show`・`pages/show`・`gallery/posts/show` と、利用者
ごとの一覧 (`users/notes` など) で監査できる。2 段目の埋め込みは repository の
hydrate で外すので閲覧者を区別できないが、ID は残るので、モデレーターは
`notes/show` で読める。

一覧は SQL で LIMIT の前に除くので、ページが欠けない (`i/gallery/likes` と
`i/page-likes` も、いいねの行を引く SQL で除く)。`pages/featured` は件数が固定
(10 件) の一覧で、取得の後で除くので、10 件に満たないことがある。

リアクション・いいね・お気に入りなどの新しい操作は、成功させると消えたはずのものが
残っているかを外から探れるので、無いものと同じ応答にする。一方で、既にある
いいねやリアクションは消さず、外すこと (`pages/unlike` など) と、ノートに付いた
リアクションの一覧 (`notes/reactions`) は凍結と同じく許す。消してしまうと、
モデレーターが監査するときの証拠が残らない。外せることや一覧から、ノートや
ページが残っていることは分かるが、それを知るのは以前にいいね・リアクションを
した人に限られる。連合には `Delete(actor)` を配った後なので出さない。

チャットのメッセージは変えない。物理削除なら `user` 行の FK cascade で一緒に消えるが、
宛先の利用者が既に受け取ったもので、会話の相手から隠すかどうかは別に決める。
添付 (`chat_message.fileId`) には FK が無く、以前はドライブを消していたので添付だけが
宙に浮いて見えなくなっていた。今後は、会話の相手に添付が見え、URL からも読める。
アバターとバナーも同じで、以前は消えていたが、今後は `avatarUrl` / `bannerUrl` から
読める。

ドライブファイルは今の URL のまま残る。URL を知っていれば読める。オブジェクト
ストレージからそのまま読めるほか、ローカルのストレージでも `/files/:accessKey` は
行が残っていれば配り、メディアプロキシからも読める。オブジェクトの移動 (URL の再発行や、別のバケットへの移動) は
別の作業にする。ノートに付いたリアクションの数・リノートの数は、退会した利用者の
分を含んだまま変えない。

保持した local user は
admin unsuspend で復活できないが、moderator は管理目的の `users/show` で参照できる。
非 moderator の `users/show` と ActivityPub actor / WebFinger では local user を隠す一方、
remote user の表示と ActivityPub redirect は upstream 互換の挙動を維持する。flash /
chat などの、上の表に無い retained content は残し、公開停止を追加しない。
webhook / push 登録は資格情報の cleanup で削除するが、既に送信中の処理や別キューの
payload を取り消すものではない。worker の cleanup が完了するまでは登録が残りうる。
push 登録を消したときは、Web Push の配送が読む購読キャッシュ (Redis の
`userSwSubscriptions:v2:{userId}` と、削除を実行したプロセスのメモリ上の層) も破棄
する。物理削除で `sw_subscription` が FK cascade で消える場合も同じく破棄する。
他のプロセスのメモリ上の層は、TTL (3 分) が切れるまで残りうる。
保持したノートやドライブファイルを、利用者が取り戻せる機能でもない。また、物理削除する場合も再登録防止用の
`used_username` は削除しない。

## queue 互換性と rollout

`preserveAccount` は JSON payload で `omitempty` とする。field のない旧 payload は
Go の zero value (`false`) に decode され、従来どおり物理削除候補になる。

新 producer より先に、新 field を理解する worker を全台へ rollout すること。ここで
「旧 worker」は古い mk-go binary の delete-account queue consumer を指す。TS 側の
job は payload / worker が別であり、この互換説明の対象ではない。旧 mk-go worker は
未知の `preserveAccount` を無視して `soft=false` の job を物理削除するため、producer
を先行させると保持を要求したアカウントを削除する危険がある。
