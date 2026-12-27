# プラグイン — 作者向け

## 最初に知っておくこと

**プラグインはサーバーと同じ権限で動く。** サンドボックスは無い。運営者はあなたを信頼して組み込む。

これは自由であると同時に責任でもある。外部への通信、ファイルの読み書き、実行時間、どれも Elythia は制限しない。

## 作る

```
plugins/myplugin/
├── elythia-plugin.yml  これがあるものだけがプラグインとして扱われる
├── go.mod              backend plugin では必須
├── plugin.go           backend plugin では必須
└── frontend/           UI が要る場合だけ
    └── index.ts
```

### `elythia-plugin.yml`

```yaml
name: myplugin
apiVersion: 1
```

`apiVersion` はコンパイル前に検査される。合わないとビルドが止まり、理由が出る。

Go側のcallbackを持たずフロントだけを配布する場合は `frontendOnly: true` を指定し、
`frontend/index.ts` を置く。この場合、Go moduleや`plugin.go`は作らず、frontend bundle
だけに含める。
**ブラウザの制限を緩める宣言(`Definition.Browser`)が要るなら、`frontendOnly`は使えない。**
宣言はGoの`Definition`に書くので、callbackを持たなくてもGo moduleと`plugin.go`を置く
(「ブラウザの制限を緩める」の節)。`frontendOnly`のまま配っても、ビルドも起動も通る。
そのうえで、CSPを`enforce`にした構成では接続とWebAssemblyが止まり、マイクはCSPの設定に
関係なく常に使えない。

`disabled: true` を書くとビルドから除外される（詳細は[運営者向け](operating.md)）。この判定は `apiVersion` の検査より先に行われるので、ビルドが通らない状態のプラグインでも無効化はできる。

### `go.mod`（サーバープラグイン）

```
module github.com/you/elythia-plugin-myplugin

go 1.27.5

require github.com/elythia-network/elythia v0.0.0

replace github.com/elythia-network/elythia => ../..
```

**`replace` は要る。** `make build` は生成される `go.work` で解決できるが、**`make plugin-test` は `GOWORK=off` で回す**ので、これが無いと `missing go.sum entry` で落ちる。同梱プラグインは全部この形。

**サーバープラグインは独立した Go module である必要がある。** これは形式ではなく、Go の internal ルールにより「Elythia の内部パッケージを import できない」ことを保証する仕組み。`frontendOnly: true` のプラグインには Go module を置かない。

依存を足すときは自分の module の中で `go get` する。**リポジトリのルートで `go mod tidy` を走らせないこと** — 生成物 `cmd/elythia/plugins_generated.go` が各プラグインのモジュール (上の例では `github.com/you/elythia-plugin-myplugin`) を import しており、private repo だと解決に失敗する。

### `plugin.go`

`Plugin` という名前のパッケージ変数を公開する。生成される登録コードがこれを参照する。

```go
package myplugin

import "github.com/elythia-network/elythia/plugin"

var Plugin = plugin.Definition{
	Name:       "myplugin",
	Version:    "1.0.0",
	APIVersion: plugin.APIVersion,
	Migrations: migrations,
	Routes:     routes,
	Jobs:       jobs,
}
```

名前は URL path / queue の task type / PostgreSQL schema の 3 箇所で使われるので、**小文字英数字とハイフン**のみ。

## 開発しながら動かす

```bash
make plugin-dev PLUGIN=plugins/myplugin
```

ソースを監視して 生成 → ビルド → 再起動 を繰り返す。frontend の HMR を使うには
Vite dev server も立てる。詳細は[開発環境](development.md)。

## 動く実例

[`plugins/status/`](../../plugins/status/) が公開面のほとんどを使う。外部サービスに依存しないので、組み込んで動かしながら読める。

以下は要点だけを抜き出したもの。

## ルート

```go
func routes(ctx plugin.Context, r plugin.Router) error {
	r.POST("/me", func(req plugin.Request) (any, error) {
		me := req.UserID()          // 未認証なら空文字
		if me == "" {
			return nil, plugin.Errorf(http.StatusUnauthorized, "ログインが必要です")
		}
		return map[string]any{"ok": true}, nil
	})
	return nil
}
```

`/api/plugin/<name>/` の下に生える。戻り値は JSON エンコードされ、`nil` なら 204。

**フロントから呼ぶものは POST にする。** `host.api`（= `misskeyApi`）は POST 固定で、Misskey 本体の API も POST 基本。`GET` は `<img>` から読ませる場合などに使う。

### エラー

```go
return nil, plugin.Errorf(http.StatusBadRequest, "%d 文字以内にしてください", c.MaxLength)
return nil, plugin.ErrNotFound("見つかりません")
```

**素の `error` を返すとメッセージは外に出ない**（ログに残り、利用者には汎用メッセージが返る）。プラグインの内部事情が利用者に見えるのを防ぐため。利用者が直せるものだけ `StatusError` で返す。

clientが分岐する安定codeも必要なら`plugin.NewCodedStatusError(status, message, code)`を返す。codeは英大文字で始まり、英大文字・数字・underscoreだけを使う。空codeまたは書式不正codeはcodeなしの`StatusError`へ降格し、statusとmessageは維持する。errorをwrapした場合はerror treeの外側から最初の`StatusError`またはcoded errorを返すため、外側で丸めたstatus/messageを内側のcodeが上書きしない。

### バイナリ応答

```go
return plugin.Blob{
	ContentType:  "image/png",
	Body:         data,
	CacheControl: "public, max-age=86400",
	WriteTimeout: 5 * time.Second,
}, nil
```

`WriteTimeout` はレスポンス本文の書き込み期限を指定する。0 は既存の書き込み期限設定を変更しない、正の値は host が書き込み期限として適用し、負の値は不正な設定として拒否する。

主な用途は画像のプロキシ。本体の CSP は `img-src` を `'self' data: blob:` + 固定 2 host (upstream のクレジットページ用、#2892) に絞っているので、**プラグインが指す外部の画像は `<img>` で直接読めない**。同一オリジンで配信すれば CSP を緩めずに済む。

Elythia は `filesHandler` と同じ 3 点を必ず付ける。

- **`Content-Type` を allowlist に通す。** image / audio / video 以外は `application/octet-stream` に矯正される（upstream `FileServerUtils.getSafeContentType` と同じ規則）。`text/html` や `image/svg+xml` をそのまま流すと**同一オリジンの XSS** になり、Misskey のフロントは `account` を localStorage に置くのでアカウント乗っ取りと同じになるため。`nosniff` はブラウザの MIME 推測を止めるだけで、Content-Type が**実際に** `text/html` のときには何も止めない
- `Content-Security-Policy: default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'`
- `X-Content-Type-Options: nosniff` と `Content-Disposition: inline`

JSON を返したいときは `Blob` ではなく素の値を返す（本体が JSON 化する）。`text/plain` 等は octet-stream に落ちるので、ブラウザでは表示ではなくダウンロードになる。

それでも**取得元の `Content-Type` をそのまま流さず、扱う型を決めて検証すること。** 読み込みの上限（`io.LimitReader` など）もプラグイン側の責務。

## ストレージ

自分専用の PostgreSQL schema が渡される。

```go
var migrations = []plugin.Migration{
	{Version: 1, SQL: `CREATE TABLE items (id serial PRIMARY KEY)`},
}
```

**`Definition.Migrations` で宣言する。** `Routes` の中で `Storage().Migrate()` を呼ぶと、ロールを分割したとき（`MK_ONLY_SERVER` / `MK_ONLY_QUEUE`）片方でしか走らず、queue 側がテーブルの無い schema でジョブを回すことになる。

```go
db := ctx.Storage().DB()   // *sql.DB (search_path は自分の schema に固定)
if _, err := db.ExecContext(req.Context(), `INSERT INTO items DEFAULT VALUES`); err != nil {
    return nil, err
}
```

GORM を使いたければプラグイン側で包む（`postgres.New(postgres.Config{Conn: db})`）。Elythia が GORM を使っているのは内部の選択であって契約ではない。

### 守ること

- **Elythia 本体のテーブルに触れない。** ノートの可視性判定はアプリケーション側にあり DB には無いので、`SELECT * FROM note` は非公開ノートを含む。本体のデータは API 経由で取る
- 書き込みも同じ。たとえばミュート・ブロック・フォローの一覧は、本体がプロセス内に持っていて、本体の書き込みの経路で捨てている (#3607)。表へ直接書くと捨てられず、最大 1 分のあいだ反映されない。変更は API（`mute/create` など）で行う
- **冪等に書く。** ストレージへの書き込みと API 呼び出しは同じトランザクションに入れられない
- 一度適用した version の SQL を書き換えても再実行されない。変更は新しい version で

## 本体の API を呼ぶ

```go
// 匿名で呼ぶ
raw, err := ctx.API().Anonymous().Call(req.Context(), "users/show", map[string]any{"userId": id})
if err != nil {
    return nil, err
}

// その利用者として呼ぶ
if _, err := ctx.API().AsUser(userID).Call(req.Context(), "notes/create", params); err != nil {
    return nil, err
}
return raw, nil
```

Elythia の既存エンドポイントをプロセス内で呼ぶ。**可視性・権限が自動的に効く**ので、モデレーション状態などを自前で持たなくてよい。レート制限は `AsUser` ならその利用者の枠で効くが、`Anonymous()` には事実上掛からない（[レート制限は一律の既定値](#レート制限は一律の既定値)）。

**`Call` の第 1 引数は `context.Context`。** `plugin.Context` は満たさないので `ctx` を渡すとコンパイルできない。ルートの中なら `req.Context()`、ジョブの中なら受け取った `context.Context` を渡す。

`AsUser` はその利用者として振る舞う（レート制限もその利用者のものが適用される）。「すべてを迂回する」経路は用意していない。管理操作が必要なら管理者の ID を渡す。

**`AsUser` が載せるのはその利用者の native token で、OAuth の scope は付かない。** つまり `AsUser(req.UserID())` は「呼び出し元が持っていた権限」ではなく「その利用者が持つ全権」で呼ぶ。だから Elythia は**プラグインのルートに第三者アプリのアクセストークンを入れない**（本体が 403 `PERMISSION_DENIED` を返す）。ネイティブのログイントークン（同梱フロントエンドや公式アプリ）と未認証だけが到達する。

upstream が `kind` を宣言しない資格情報必須エンドポイントで app token を一律拒否するのと同じ規則で、プラグインのルートには `kind` にあたる宣言が無いためこちら側に倒してある。第三者アプリから叩かせたい処理は、プラグインのルートではなく本体のエンドポイント（scope が宣言されている）に置くこと。

非 2xx は `*plugin.APIError` になる。本文が入っているので Misskey のエラーコードで分岐できる。

### 呼び出し元のプラグインを確かめる

`ctx.API()`は、他のプラグインのルート(`plugin/<名前>/...`)も呼べる。呼ばれた側は
`plugin.InternalCaller(req)`で、呼び出し元のプラグインの名前を確かめられる(#4398)。
プラグインの間でだけ使わせたいルートは、これで守る。**`Call`はPOSTで送るので、そのルートは
`r.POST`で登録する。** `r.GET`で登録すると、プロセス内からは届かない。

```go
caller, ok := plugin.InternalCaller(req)
if !ok || caller != "allowed-plugin" {
	return nil, plugin.Errorf(http.StatusForbidden, "not allowed")
}
```

- **ブラウザなど外部から来たリクエストでは、必ず`ok`が`false`になる。** 名前は本体が
  プロセス内の呼び出しにだけ付けるもので、ヘッダーなどで名乗ることはできない。本体自身の
  プロセス内の呼び出しも`ok`は`false`になる
- **同じプロセスで動くプラグイン同士を隔離するものではない。** 協調する同梱のプラグインの
  間で、呼び出し元を見分けるためのもの
- **名前は、直前に呼んだプラグインのもの。** Bが、Aから受けたリクエストの`req.Context()`の
  ままCを呼んでも、Cから見える呼び出し元はBになる
- **名前は利用者の認可の代わりにならない。** `AsUser`で呼ばれたときは`req.UserID()`も
  入っているので、利用者についての判定は別に行う
- **`Anonymous()`での呼び出しは、レート制限が事実上かからない。** 利用者がいないうえ、
  プロセス内の呼び出しはIPごとの制限からも外れるため。他のプラグインに枠を貸すルートは、
  呼び出し元の名前ごとに自前の上限を持つこと
- **呼び先のルートが無くても、エラーにならないことがある。** queueの役割だけのプロセスには
  プラグインのルートが無く、呼び先のプラグインが無効・未導入のときも同じになる。そこへのPOSTは
  本体のAPIのcatchallに落ち、エラーではなく`200 {}`が返る(GET以外の未登録エンドポイントと
  同じ扱い)。呼ばれる側は必ずフィールドを持つ応答(例: `{"ok":true}`)を返し、呼ぶ側は
  そのフィールドを確かめる。`{}`は届かなかったものとして扱うこと

テストでは、`plugintest.Request`の`InternalCaller`に呼び出し元の名前を入れる。

```go
routes := plugintest.New(t).Routes(def)
_, err := routes.Call(t, "POST /lend", plugintest.Request{InternalCaller: "allowed-plugin"})
require.NoError(t, err)
```

### ロールの付与を確認する

利用者に特定のロールが**手動で付与されているか**を、メンバー一覧を走査せずに 1 回で確認できる。条件つきロールは対象外（後述）。

返ってくるのはこの形。

```json
{ "assigned": true, "expiresAt": "2026-08-20T03:04:05.000Z",
  "role": { "id": "...", "target": "manual", "isPublic": true, "canEditMembersByModerator": false } }
```

**`assigned` が答えるのは手動付与だけで、`target` が `conditional` のロールでは常に `false` になる。** 条件つきロールは付与のレコードを持たず、条件式を読み取り時に評価して決まるため。**`target` を必ず見ること** — `conditional` なら、返ってきた `false` は「条件を満たしていない」ではなく「この API では分からない」という意味になる。

```go
// AsUser に渡した利用者自身について答える。
// 任意の利用者を見るなら "admin/roles/assignment-show" に
// {"userId": ..., "roleId": ...} を渡す (AsUser はモデレーター以上の ID)。
raw, err := ctx.API().AsUser(userID).Call(req.Context(), "roles/assignment-show", map[string]any{
    "roleId": roleID,
})
if err != nil {
    return nil, err
}

var res struct {
    Assigned bool `json:"assigned"`
    Role     struct {
        Target string `json:"target"`
    } `json:"role"`
}
if err := json.Unmarshal(raw, &res); err != nil {
    return nil, err
}
if res.Role.Target == "conditional" {
    // assigned は当てにならない。この endpoint では判定できない
    return nil, nil
}
return res.Assigned, nil
```

条件つきロールまで含めた実効的な判定は用意していない。条件式の評価は利用者ごとに全ロールを読み込む必要があり、この API の利点である「1 回引くだけで終わる」性質が失われるため。

非公開ロールで `roles/assignment-show` を使うと、**付与されていない利用者には `NO_SUCH_ROLE`** が返る（存在の有無を漏らさないため）。条件つきかつ非公開のロールは、条件を満たす利用者にもこうなる。`admin/roles/assignment-show` にこの秘匿は無く、モデレーター以上なら非公開ロールも読める。

## 管理するアカウント (bot)

プラグインは、自分が管理するローカルのアカウントを作って動かせる (#3468)。bot のように、人が中に入らずプラグインが投稿や返事をするアカウントのための口。

```go
acc, err := ctx.Accounts().Create(c, "weatherbot")
if errors.Is(err, plugin.ErrUsernameUnavailable) {
	// 既に使われている・予約語・削除済みアカウントの名前
}
name, desc := "天気bot", "毎朝 7 時に天気を投稿します。"
err = ctx.Accounts().UpdateProfile(c, acc.ID, plugin.ProfileUpdate{
	Name:        &name,
	Description: &desc,
	Avatar:      &plugin.Image{Data: pngBytes, Filename: "avatar.png"},
})

// 動かすのは AsUser
_, err = ctx.API().AsUser(acc.ID).Call(c, "notes/create", map[string]any{"text": "おはようございます"})
```

`c` は `context.Context` (ルートなら `req.Context()`、ジョブなら受け取ったもの)。

**作ったアカウントには、本体がどの経路からもログインさせない。** パスワードを持たず、パスワード・パスキー・2FA・パスワードの再設定・MiAuth / OAuth のトークン発行・管理者によるパスワードのリセットは、どれも拒否される (居ない利用者と同じ応答か、`PLUGIN_MANAGED_ACCOUNT`)。普通の利用者として作ると、運営者が知らないうちに認証情報が残り、乗っ取りの入口になるため。

**そのアカウントのトークンは、プロセス内の呼び出しでだけ通る。** `AsUser` はそのアカウントのネイティブトークンを載せて本体の API をプロセスの中から呼ぶ。外から届いた HTTP のリクエストと streaming の接続では、トークンが正しくても `401 AUTHENTICATION_FAILED` になる。トークンはどの API の応答にも出ない。誰もログインしないので、漏れても気付いて作り直す人がいないため。streaming は使えないが、メンションやフォローなどは[通知の handler](#管理するアカウントへの通知) で受け取れる。

ほかに決まっていること:

- **操作できるのは自分が作ったアカウントだけ。** 他のプラグインが管理するアカウントや普通の利用者の ID を `UpdateProfile` / `Delete` に渡すと `plugin.ErrAccountNotFound` になる (存在しないのと区別しない)。`List` も自分のアカウントだけを返す。`AsUser` はこの制限を受けない (どの利用者としても呼べる、今までどおりの口)
- **必ず bot (`isBot: true`) になる。** `i/update` で `isBot: false` を送ると `400 PLUGIN_MANAGED_ACCOUNT_MUST_BE_BOT` で拒否される (黙って無視はしない)。`isBot: true` を含む更新や、`isBot` を含まない更新は通る
- **名前の検査は管理者がアカウントを作るときと同じ。** 最小文字数は見ないが、予約語・禁止語・削除済みアカウントの名前は使えない。形式 (`^[a-zA-Z0-9_]{1,20}$`) が違えば `plugin.ErrInvalidUsername`、使えない名前なら `plugin.ErrUsernameUnavailable`
- **`UpdateProfile` は `i/update` をそのアカウントとして呼ぶのと同じ。** 検査も連合への反映も普通のプロフィール変更と同じに効き、拒否されたら `*plugin.APIError` になる。画像はそのアカウントのドライブにファイルとして置かれ、容量や受け付ける種類の制限もそのアカウントのロールで決まる (画像でなければ `AVATAR_NOT_AN_IMAGE` などで拒否され、置いたファイルはドライブに残る)。文字列の `""` は、表示名なら未設定に、自己紹介なら空に戻す。名前・自己紹介・画像以外の項目は `AsUser(id).Call(c, "i/update", ...)` で変える
- **`Delete` は管理画面から消すのと同じ流れ。** 投稿・ドライブ・フォローは後からジョブで消え、連合先へ `Delete` が届く。消したアカウントの名前は再利用できない
- **凍結・サイレンスは普通のアカウントと同じく効く。** 凍結されると `AsUser` の呼び出しも `403 YOUR_ACCOUNT_SUSPENDED` になり、`UpdateProfile` は画像を置く前に `plugin.ErrAccountSuspended` で断る
- **プラグインを外したり無効にしたりしても、アカウントは消えない。** 過去の投稿やフォロワーを残すため。プラグインが動いていないので、投稿や返事はしなくなる。要らなくなったら外す前に `Delete` すること
- **プラグインの名前を変えると、それまでのアカウントは新しい名前から操作できない。** アカウントには作ったときの名前が記録されているので、新しい名前のプラグインの `List` には出ず、`UpdateProfile` / `Delete` は `ErrAccountNotFound` になる。アカウント自体は残る。要らなければ、名前を変える前に `Delete` するか、管理画面から削除する
- 管理画面のユーザーの詳細 (`admin/show-user` の `managedByPlugin`) に、どのプラグインが管理しているかが出る
- **初回セットアップを妨げない。** 新しいインスタンスでプラグインが起動時にアカウントを作っても、最初の管理者を作る画面 (`admin/accounts/create` の初回セットアップ) はそのまま使える。セットアップの判定は管理するアカウントを数えない。nodeinfo と `/api/stats` の利用者数にも数えない (#3881)

テストでは `plugintest` のフェイクが既定で入っている。本番と同じ理由 (他のプラグインのアカウント・形式・重複) で拒否するので、`SeedAccount` で他のプラグインのアカウントを置き、触れないことを確かめられる。中身は `ManagedAccounts()` で読める。

```go
h := plugintest.New(t).WithName("weather")
theirs := h.SeedAccount("other-plugin", "theirs")
// ... プラグインのコードを動かす ...
require.Len(t, h.ManagedAccounts(), 2)
require.Equal(t, "theirs", theirs.Username) // 他のプラグインのアカウントは残っている
```

## 管理するアカウントへの通知

管理するアカウント宛ての通知を、プラグインの handler で受け取れる (#3469)。bot がメンションに返事をするのに、`i/notifications` を定期的に読みに行かなくて済む。

```go
func notifications(ctx plugin.Context, n plugin.Notifications) error {
	n.Handle(func(c context.Context, ev plugin.Notification) error {
		switch ev.Type {
		case plugin.NotificationMention, plugin.NotificationReply:
			// ダイレクト (specified) に公開の返事をすると、宛先の外へ漏れる
			if ev.NoteVisibility == "specified" {
				return nil
			}
			// 同じ通知がもう一度届いても、返事を二重に投稿しない
			if alreadyReplied(c, ev.ID) {
				return nil
			}
			_, err := ctx.API().AsUser(ev.AccountID).Call(c, "notes/create", map[string]any{
				"text":       "呼びましたか?",
				"replyId":    ev.NoteID,
				"visibility": ev.NoteVisibility, // 元の投稿の公開範囲に合わせる
			})
			if err != nil {
				return retryUnlessClientError(err)
			}
			return markReplied(c, ev.ID)
		case plugin.NotificationFollow:
			// フォローし返す。同じ通知がもう一度届くと「既にフォローしている」の
			// 4xx になるので、それも再試行しない
			_, err := ctx.API().AsUser(ev.AccountID).Call(c, "following/create", map[string]any{"userId": ev.UserID})
			return retryUnlessClientError(err)
		}
		return nil // 知らない種類は無視する
	})
	return nil
}

// retryUnlessClientError は 4xx (429 を除く) を再試行しない失敗にする。投稿が
// 消えた・既にフォローしている、などは繰り返しても直らない。5xx と 429 は
// そのまま返すので、後で再試行される。
func retryUnlessClientError(err error) error {
	var apiErr *plugin.APIError
	if errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500 && apiErr.Status != 429 {
		return plugin.NoRetry(err)
	}
	return err
}
```

`Definition.Notifications` に渡す (`Notifications: notifications`)。`Jobs` と同じく、queue を担うプロセスでだけ呼ばれる。宣言したのに `Handle` を呼ばないと、起動に失敗する。

届くもの:

| `ev.Type` | いつ | `NoteID` |
|---|---|---|
| `NotificationMention` | メンションされた | メンションした投稿 |
| `NotificationReply` | 投稿に返信された | 返信の投稿 |
| `NotificationQuote` | 投稿を引用された | 引用した投稿 |
| `NotificationFollow` | フォローされた | (空) |
| `NotificationFollowRequest` | フォローリクエストが来た (承認制のとき) | (空) |
| `NotificationReaction` | 投稿にリアクションされた (`Reaction` に絵文字) | リアクションされた投稿 |
| `NotificationChatMessage` | 1:1 のチャットでメッセージが来た (`ChatMessageID`) | (空) |
| `NotificationReversiInvited` | リバーシに招待された、またはランダムマッチで対局が組まれた (`GameID`) | (空) |
| `NotificationReversiGame` | 対局者になっている対局が進んだ (`GameID`、`GameEvent`) | (空) |

`UserID` は相手 (メンションした人・フォローした人・送った人。リモートの利用者のこともある)。`NoteVisibility` は mention / reply / quote のときだけ、通知を作った時点の投稿の公開範囲 (`public` / `home` / `followers` / `specified`) が入る (リアクションでは空)。**`specified` (ダイレクト) の投稿に公開の返事をしないこと** — 宛先の外へ本文が漏れる。本文などの中身は渡さないので、要るなら `AsUser(ev.AccountID)` で `notes/show` などを呼んで取る。その時点の可視性で判定されるので、消された投稿は取れない。

決まっていること:

- **届くのは自分が管理するアカウント宛てだけ。** 他のプラグインのアカウントや普通の利用者への通知は届かない。`Notifications` を宣言していないプラグインのアカウントへの通知は、キューに積まれない
- **通知が作られなかったら届かない。** そのアカウントが相手をミュートしている、通知の受信設定 (`notificationRecieveConfig`) やロールで切っている、スレッドをミュートしている、などで通知が作られない場合は handler も呼ばれない。届くのは実際に作られた通知と同じ数で、1 つの投稿がメンションと返信の両方にあたるときは返信の 1 件だけ、引用しながらメンションした投稿は引用とメンションの 2 件になる (`ev.NoteID` は同じ)
- **利用者に見えない相手からは届かない。** 次の相手からの通知とチャットは、プラグインには届けない。bot が、利用者からは見えないものに返事をしないようにするため
  - ブロックしている相手。本体はブロックした相手からのメンションでも通知を作る (本家と同じで、ブロックでは通知は止まらない)
  - ミュートしている相手。チャットは通知を作らないので、ここで落とす
  - 凍結中の相手と、ミュートしたインスタンス (`mutedInstances`) の相手。本体は通知を作るが、`i/notifications` が読むときに落とす
  - 相手が見つからないとき (連合の相手が手元に無いなど) と、確かめられなかったとき (DB の障害など) も届けない
- **削除済み・凍結中のアカウント宛ては届かない。** 凍結中は `AsUser` の呼び出しが `403` になるので、届けても失敗するだけのため
- **ここに無い種類 (リノート、フォローしている人の投稿、アンケートの終了など) は届かない。** 今後足すことがあるので、知らない `ev.Type` は無視すること
- **ルームのチャットは届かない。** 1:1 のメッセージだけ
- **handler は通知を作る処理から切り離して呼ぶ。** 本体は通知を作った後にプラグインの専用キュー `plugin:<name>` へ積むだけで、handler はキューの worker が呼ぶ。handler が遅くても失敗しても、投稿や通知の処理は待たないし失敗もしない。ただし**積む処理そのものは同期**で、リアクション・フォロー・チャットの API (と通知を作る処理) の中で行う。Redis が応答しないと、積むのに最大 5 秒待ってから諦める。諦めた通知は届かない (ログに残る)
- **handler はプラグインのジョブと同じキューで動く。** キュー `plugin:<name>` は `Jobs` のジョブと共有で、同時に動くのはプロセスあたり 2 つまで (`unknownQueueConcurrency`)。時間のかかるジョブが 2 つ走っていると、その間は返事が遅れる。重い処理はジョブを短く分けるか、handler の中では受け付けだけをして後回しにする
- **at-least-once で届く。** handler がエラーを返すと再試行する (初回を含めて 5 回まで、10 秒起点の指数バックオフ。最後まで失敗したら捨てる)。**繰り返しても直らない失敗は `plugin.NoRetry(err)` で包んで返す** と、そこで打ち切る (`errors.Is(err, plugin.ErrNoRetry)` で判定するので、`%w` で包んでもよい)。`Jobs` のジョブでも同じに効く。成功した後でも、worker の再起動などで同じ通知がもう一度届くことがある。**`ev.ID` を見て冪等に書くこと** (再試行しても `ev.ID` は変わらない)。返事を投稿するなら、投稿した `ev.ID` を自分の storage に記録しておく
- **順序は保証しない。** 再試行や並行した worker で前後する
- 1 回の実行の上限はジョブと同じ (既定 1 時間、[ジョブ](#ジョブ)を参照)。`c` を尊重すること
- **bot 同士で返事をし合うと止まらない。** 相手も bot なら返事をしない (`users/show` の `isBot` を見る) など、プラグインの側で止めること

テストは `plugintest` の `Notifications` と `Notify` で、handler へ直接届けられる ([テスト](#テスト))。

### リバーシ

管理するアカウントでリバーシを遊べる (#3942)。招待と対局の進みは通知で届き、手は REST で打つ。管理するアカウントは streaming に繋げないので、本家のクライアントが websocket (`reversiGame` チャンネル) で送る操作を、同じ条件で受ける REST の入口を Elythia が足している。

```go
// onReversi は通知の handler から、リバーシの通知のときに呼ぶ。どの通知でも対局を
// 読み直し、そのとき要ることをする (準備していなければ準備し、自分の番なら打つ)。
// 招待の通知が届かなかったとき (ミュートした相手とランダムマッチで組まれたなど) や、
// bot から招待した対局でも、対局の進みの通知で同じように動ける
func onReversi(c context.Context, ctx plugin.Context, ev plugin.Notification) error {
	bot := ctx.API().AsUser(ev.AccountID)
	game, err := bot.Call(c, "reversi/show-game", map[string]any{"gameId": ev.GameID})
	if err != nil {
		return retryUnlessClientError(err) // 取り消された対局は 4xx
	}
	// 招待された側 (user2Id が自分) なら受ける。ランダムマッチで組まれた対局は、待って
	// いた自分が user1Id なので受けなくてよい (受けると相手への新しい招待を作ることがある)
	if ev.Type == plugin.NotificationReversiInvited && isInvitee(game, ev.AccountID) {
		if _, err := bot.Call(c, "reversi/match", map[string]any{"userId": ev.UserID}); err != nil {
			return retryUnlessClientError(err)
		}
	}
	if needsReady(game, ev.AccountID) { // 始まっていなくて、自分がまだ準備していない
		_, err := bot.Call(c, "reversi/ready", map[string]any{"gameId": ev.GameID, "ready": true})
		return retryUnlessClientError(err)
	}
	pos, ok := chooseMove(game, ev.AccountID) // 始まっていて自分の番なら、置く場所を決める
	if !ok {
		return nil
	}
	_, err = bot.Call(c, "reversi/put-stone", map[string]any{"gameId": ev.GameID, "pos": pos})
	return retryUnlessClientError(err) // 盤面が古くて打てない手は NOT_YOUR_TURN / INVALID_MOVE (4xx)
}
```

使う endpoint:

| endpoint | すること |
|---|---|
| `reversi/match` | 招待を受ける (`userId` に招待した相手)。本家と同じ |
| `reversi/ready` | 準備完了を切り替える (`gameId`、`ready`)。両者がそろうと始まる。Elythia の追加 |
| `reversi/put-stone` | 石を置く (`gameId`、`pos`。`id` は任意で、stream の `log` にそのまま載る)。手番でない・置けない場所は `NOT_YOUR_TURN` / `INVALID_MOVE` で断る。Elythia の追加 |
| `reversi/claim-time-is-up` | 相手の手番の時間切れを申告する (`gameId`)。時間が残っていれば何もしない。Elythia の追加 |
| `reversi/show-game` | 対局を読む。盤面は `logs` と `map` から組み立てる。本家と同じ |
| `reversi/surrender` / `reversi/cancel-match` | 投了 / 始まる前の取り消し。本家と同じ |

`ev.GameEvent` の値 (`plugin.ReversiGame*`) は、対局の stream に出るイベントと同じ:

| 値 | いつ |
|---|---|
| `ReversiGameReadyStates` | どちらかが準備完了を切り替えた |
| `ReversiGameSettings` | 始まる前に設定 (盤面など) が変わった。両者の準備完了は外れる |
| `ReversiGameStarted` | 両者がそろって始まった |
| `ReversiGameLog` | どちらかが石を置いた (自分の手でも届く) |
| `ReversiGameEnded` | 終局した (置ける所が無くなった・投了・時間切れ) |
| `ReversiGameCanceled` | 始まる前に取り消された。対局は消えているので `reversi/show-game` は失敗する |

決まっていること:

- **中身は載せない。** 盤面や手番は `reversi/show-game` で読み直す。通知は順序どおりとは限らず、同じものが二度届くこともあるので、届いた順に手を数えない
- `UserID` は、招待では招待した相手、対局では対局の相手 (自分の手で起きたイベントでも相手)
- **招待は、ミュート・ブロックしている相手からは届かない** (チャットと同じ判定)。対局の進みは、始めた対局なので相手をミュートしていても届く
- 招待はこのサーバーの利用者からのものも、連合で届くものも同じに届く。連合の相手が招待を送り直しても、届くのは対局ごとに 1 回
- 1 手ごとに `log` が届くので、両方の対局者を bot にすると、キューの handler が交互に呼ばれ続ける。手を打つ処理は短く保ち、時間のかかる探索はジョブに分ける ([ジョブ](#ジョブ))
- **同じ対局の手は本体が直列にする。** handler は並行に動く (キューは同時に 2 本) ので、2 つの通知が同じ手番を見て両方が `reversi/put-stone` を呼ぶことがある。本体は対局ごとに手を 1 つずつ処理し、後から来た手は最新の盤面で確かめ直す。手番でなければ `NOT_YOUR_TURN`、置けなければ `INVALID_MOVE` で断る。相手がパスして自分の番が続いていれば、古い盤面で選んだ手でも置ける場所なら通る。投了も同じ順番に並ぶ
- **bot から招待したときは、相手が受けたことを知らせる通知は無い。** 相手が準備すると `ReversiGameReadyStates` が届くので、そこで読み直して準備する (上の例の形)
- **ランダムマッチ (`reversi/match` を `userId` 無しで呼ぶ) は、組まれるまで 10 秒ごとに呼び直す。** 待機列は呼び直し (heartbeat) が 15 秒途切れると消え、個々の待機は 30 秒で古いとみなされる。組まれると、待っていた側に `NotificationReversiInvited` が届く
- **ランダムマッチの相手はミュート・ブロックを見ない** (本家と同じ)。ミュート・ブロックした相手と組まれると、招待の通知は届かないが、対局の進みの通知は届く

## 通報のイベント

通報が作られたこと・解決されたことを、プラグインの handler で受け取れる (#3182)。`admin/abuse-user-reports` を定期的に読みに行かなくて済む。通報の一次整理・外部の窓口への転送・統計などに使う。

```go
type config struct {
	// 通報を読みに行くモデレーター (管理画面の API を呼べるアカウント) の ID
	ModeratorID string `mapstructure:"moderatorId"`
}

func abuseReports(ctx plugin.Context, a plugin.AbuseReports) error {
	var cfg config
	if err := ctx.Config().Unmarshal(&cfg); err != nil {
		return err
	}
	a.Handle(func(c context.Context, ev plugin.AbuseReportEvent) error {
		if ev.Type != plugin.AbuseReportCreated {
			return nil // 知らない種類と、ここで扱わない解決は無視する
		}
		// 同じイベントがもう一度届いても、二重に処理しない
		if alreadyTriaged(c, ev.ID) {
			return nil
		}
		// 本文は載っていないので、モデレーターとして読みに行く
		// (fetchReport は admin/abuse-user-reports を呼んで ev.ReportID を探す)
		report, err := fetchReport(c, ctx.API().AsUser(cfg.ModeratorID), ev.ReportID)
		if err != nil {
			// 一時的な失敗は再試行される。見つからないときも NoRetry にしない
			// (読み取り用のレプリカの遅れで、作られた直後はまだ見えないことがある)
			return err
		}
		return triage(c, ev, report)
	})
	return nil
}
```

`Definition.AbuseReports` に渡す (`AbuseReports: abuseReports`)。`Jobs` と同じく、queue を担うプロセスでだけ呼ばれる。宣言したのに `Handle` を呼ばないと、起動に失敗する。

届くもの:

| `ev.Type` | いつ | 入る値 |
|---|---|---|
| `AbuseReportCreated` | 通報が作られた。このサーバーの利用者の通報 (`users/report-abuse`) と、他のサーバーから届いた通報 (ActivityPub の `Flag`) の両方 | `ReportID`、`TargetUserID`、`ReporterID`、`Remote` |
| `AbuseReportResolved` | モデレーターが通報を解決した (`admin/resolve-abuse-user-report`) | 上に加えて `ResolvedAs` (`accept` / `reject`。選ばなかったときは空)、`ResolvedBy` (解決したモデレーター) |

`Remote` は、他のサーバーから届いた通報なら `true`。そのときの `ReporterID` は `Flag` を送ってきた actor で、個人とは限らない。

決まっていること:

- **観測専用。** handler は通報の受け付けや解決を止められず、内容も書き換えられない。凍結や解決などの操作をしたいなら、API で行う
- **本文や対象の投稿は載せない。** 要るなら、管理画面の API (`admin/abuse-user-reports` など) をモデレーターの権限を持つアカウントとして `AsUser` で呼ぶ。プラグインが管理するアカウント ([管理するアカウント](#管理するアカウント-bot)) はモデレーターではないので、どのアカウントを使うかは運営者に設定してもらう。返るのは呼んだ時点の状態で、イベントの後に解決されていればそれが見える
- **宣言したプラグインのすべてに届く。** 通知と違って宛先は無く、`AbuseReports` を宣言して有効になっているプラグインのそれぞれに同じイベント (同じ `ev.ID`) を積む
- **解決し直すと、そのたびに届く。** 同じ通報でも、作成・解決・解決のし直しは別の `ev.ID` になる
- **handler は通報の処理から切り離して呼ぶ。** 本体は通報を保存した後 (解決を書いた後) にプラグインの専用キュー `plugin:<name>` へ積むだけで、handler はキューの worker が呼ぶ。handler が遅くても失敗しても、通報の API・連合の受信・解決の API は待たないし失敗もしない。ただし**積む処理そのものは同期**で、これらの処理の中で行う。Redis が応答しないと、プラグインごとに最大 5 秒待ってから諦める。諦めたイベントは届かない (ログに残る)
- **handler はプラグインのジョブと同じキューで動く** (通知と同じ。[管理するアカウントへの通知](#管理するアカウントへの通知)を参照)
- **at-least-once で届く。** 再試行は通知と同じで、初回を含めて 5 回まで、10 秒起点の指数バックオフ。繰り返しても直らない失敗は `plugin.NoRetry(err)` で包んで返す。成功した後でも同じイベントがもう一度届くことがあるので、**`ev.ID` を見て冪等に書くこと**
- **順序は保証しない。** 作成より先に解決が届くこともある。順序に頼らず、要るなら API で読み直す
- **今後種類が増えることがある。** 知らない `ev.Type` は無視すること

テストは `plugintest` の `AbuseReports` と `ReportAbuse` で、handler へ直接届けられる ([テスト](#テスト))。

## ジョブ

```go
func jobs(ctx plugin.Context, j plugin.Jobs) error {
	j.Handle("prune", func(c context.Context, payload json.RawMessage) error {
		return nil
	})
	j.Schedule("0 * * * *", "prune", nil)
	return nil
}
```

**ジョブ名は `^[A-Za-z0-9][A-Za-z0-9_-]*$` に合うこと** (英数字で始まり、英数字・ハイフン・アンダースコアだけ)。`_` で始まる名前 (`_peer`・`_notification`・`_abuseReport` など) は本体が peer・通知・通報のイベントの受け渡しに使う予約名で、プラグインは使えない。**規則に合わない名前を `Handle` や `Schedule` に渡すと、プラグインの設定の失敗として起動が失敗する** (#3369。以前は `daily.sync` のような名前でも `Handle` と `Schedule` は通り、`ctx.Queue()` で積むときだけ失敗していた)。同じ名前を `Handle` に 2 回渡しても、同じく起動が失敗する。

task type は `plugin:<name>:<job>` として名前空間が付き、**プラグインごとの専用キュー
`plugin:<name>`** で動く。遅い処理が連合の配送を止めることはないし、他のプラグインの
巻き添えにもならない。admin/queue から per-queue に一時停止・再開もできる (名前が動的なのでヘッダのタブには出ない。概要タブのカードから辿る)。

**`Schedule` を消したり名前を変えたりすると、次の起動で旧いスケジュールは撤去される**
(#3173)。起動時の登録が全部終わった後、登録されなかったスケジュールを消す。ただし
既に積まれている次回分は消えないので、**最大 1 回は旧い名前で発火する** (handler を
消していればその 1 回は失敗する)。完了・失敗の記録は 7 日で刈られる (#3171)。

- **撤去されるのはプラグインが有効なままのときだけ。** 無効化・ビルドから外したプラグインの
  キューは走査しないので、そのスケジュールは残る (worker が居ないので発火もしない)。
- **登録が 1 件でも失敗した起動では撤去しない** (一時的な失敗で正当なスケジュールを消さない)。
- **queue ノードが複数あるときは、ビルドとプラグインの設定を揃えること。** 各ノードは自分が
  登録しなかったものを消すので、`Schedule` を条件付きで呼ぶプラグイン (設定が無ければ
  登録しない、など) を一部のノードでだけ未設定にすると、他のノードの登録を消す。

### 任意のタイミングで積む

`ctx.Queue()` から積める。**`Routes` からも `Jobs` からも呼べる**ので、HTTP ハンドラの
中で重い処理を後回しにできる。

```go
func routes(ctx plugin.Context, r plugin.Router) error {
	r.POST("/refresh", func(req plugin.Request) (any, error) {
		err := ctx.Queue().Enqueue(req.Context(), "prune", map[string]string{"uid": req.UserID()},
			plugin.WithDedup(5*time.Minute),  // 同じ中身の二重起動を抑える
			plugin.WithDelay(10*time.Second), // すぐには走らせない
			plugin.WithMaxAttempts(3),        // 初回を含む回数
		)
		return nil, err
	})
	return nil
}
```

| | |
|---|---|
| 名前 | `Jobs.Handle` に登録したものと同じもの。登録が無い名前で積むと処理者なしとして失敗する (再試行はしない) |
| `Definition.Jobs` | **宣言していないと積めない** (エラーになる)。専用キューを作らないので、積めても誰も処理しないため |
| 再試行 | **既定は無し。** 冪等かどうかはプラグインしか知らないので、`WithMaxAttempts` で明示する。頼むと指数バックオフ (10 秒起点) が自動で付く — 付けないと落ちている取得先を遅延 0 で連打する。handler が `plugin.NoRetry(err)` を返すと、残りの回数があっても打ち切る |
| 重複排除 | `WithDedup` で抑制されたときも `Enqueue` は `nil` を返す。**積めたかどうかは区別できない** |
| ロール | 積むのはどのプロセスからでもできる。処理するのは queue ロールのプロセスだけ |

worker の起動・停止時の待ち合わせ・実行時間の上限は Elythia が持つ。**プラグインが自分で
worker を起こす経路は用意しない** — プラグインの数だけ同じバグを書くことになる。

**ただし 1 回の実行に上限がある。** Elythia は job の handler を既定 1 時間で
打ち切る (#2658、`queueHandlerDeadlineSeconds`)。超えると job は失敗扱いになり、
cron と `WithMaxAttempts` を付けていない enqueue はそこで捨てられる。**打ち切られても
handler 自体は止まらない** (Go では goroutine を殺せない) ので、DB 接続を
掴んだまま走り続ける — 再試行を頼んでいると、**止まらない実行が重なる**ことになる。

1 時間を超えうる処理は**分割して複数回に分ける**こと。この上限は全キュー共通の
設定なので、プラグインのために延ばすと inbox / deliver の保護も一緒に緩む。
`ctx` は必ず尊重すること — 尊重していれば打ち切り時に正常終了でき、goroutine が
残らない。

キューに載せるほどでもない、プロセス内で完結する非同期処理は `ctx.Go()` を使う（recover 付き）。**再起動をまたがない**ので、跨いでほしい処理はキューへ。

起動中に呼んだ`ctx.Go()`は、全pluginのstorage、migration、`EffectivePolicies`、`Routes`、`Jobs`とhost側のroute配線が成功するまで開始されない。起動に失敗した場合は保留した処理を破棄する。起動成功後の呼び出しは直ちに開始する。

`ctx.Go()`で起動したgoroutineは、その`Context`を渡したサーバーの世代が止まるとき (プロセスの終了と、メンテナンスモードに入るとき) に待たれる (#3661)。待つ時間には上限があり (止める側の期限の残りの1/4、最大3秒。期限が切れていれば待たない。下限は無い)、過ぎたものは残したまま止める。長く走る処理は`ctx.GoContext(func(c context.Context) { ... })`を使い、`c`が切れたら戻ること。`c`は待ちの3/4を過ぎた時点で切れ、残りの1/4がその後の戻りのための時間になる。世代が止まった後に呼んだ`ctx.Go()` / `ctx.GoContext()`は走らない。

**`Migrations`・`Peer`・`EffectivePolicies`・`Routes`・`Jobs`は、1つのプロセスの中で何度呼ばれてもよいように書く。** メンテナンスモード (#3463、[deployment.md](../deployment.md#メンテナンスモード)) を抜けるたびに、Elythiaはサーバーを作り直し、これらをもう一度呼ぶ。storageのpoolは古いものが閉じられ、新しいものが渡される。パッケージ変数に前回の`Context`やstorageを持ち続けると、閉じたpoolを使ってエラーになる。`ctx.Go()`で起動した長く走るgoroutineは、作り直しの前に待たれるが、待ちの上限を過ぎると古いものが残る。長く走るものは`ctx.GoContext()`で起動し、受け取った`context.Context`が切れたら戻ること (#3661)。

> **プラグインが素の `go` を書くとプロセスごと落ちる。** Go は他 goroutine の panic を回収できず、Elythia 側の recover では止められない。

## 効果ポリシー

`Definition.EffectivePolicies`で、native policyの解決に参加するproviderを宣言できる。有効なpluginは、全pluginのstorage/migration/provider登録が成功した後にだけ`Routes`と`Jobs`を有効化する。

権限に関わる判定は、既存roleで表現できるなら`admin/roles/assign`などでnative roleとして永続化する方を優先する。providerの寄与はplugin停止・buildからの除外・Misskey TSへの切り戻しで即座に消えるため、停止後も維持すべき昇格・制限には向かない。`EffectivePolicies`はlevelに応じた連続値など、role付与だけでは表現できない解決時の寄与に限定する。`plugins/trustlevel`が引き続きrole付与を使うのは、切り戻し後も確定済みの昇格を残すためである。

```go
func effectivePolicies(ctx plugin.Context, inv plugin.EffectivePolicyInvalidator) (plugin.EffectivePolicyRegistration, error) {
	return plugin.EffectivePolicyRegistration{
		Keys: []string{"driveCapacityMb"},
		Resolve: func(c context.Context, req plugin.EffectivePolicyRequest) ([]plugin.EffectivePolicyContribution, error) {
			return []plugin.EffectivePolicyContribution{
				{Key: "driveCapacityMb", Priority: 1, Value: 1000},
			}, nil
		},
	}, nil
}
```

`Keys`は空・空文字・重複を許さず、hostが持つnative policy keyだけを宣言できる。`Resolve`は必須。resolverは`req.UserID`と、activeなnative role IDをソート・重複除去した`req.RoleIDs`を受け取る。匿名解決では`UserID`が空文字で、`RoleIDs`はnilではない空sliceになる。入力sliceはproviderごとに複製されるが、resolver側でも変更しないこと。

resolverは`req.UserID`のほかに、activeな手動ロールのassignmentを`req.ActiveAssignments`で受け取る。`RoleIDs`は従来どおりconditionalロールを含むが、`ActiveAssignments`は`role_assignment`の行を持つ手動ロールだけなので、`ActiveAssignments`の各`RoleID`は必ず`RoleIDs`に含まれる。ロールごとに高々1件で、並びは`RoleID`順、匿名解決では非nilの空sliceになる。期限切れ・削除済み・`role`行が無いorphanは含まれない。rolesとassignmentはhostの同じ1回の読取から同時に作られるので、両者の間に食い違いの窓は無い。`RoleIDs`は減っていないので、`ActiveAssignments`を読まないproviderの挙動は変わらない。

`AssignmentID`は**不透明なID**として扱う — 内容は解釈せず、plugin storageの行と対応させるだけにする。unassign → re-assignでは別IDになるので、assignmentに紐づく状態を復活させられない。

resolverの実行token取得待ちとresolver実行の期限はそれぞれ1秒。tokenを期限内に取得できないrequestはnative fallbackへ戻るが、providerは無効化されない。token取得後にresolver専用の新しい1秒deadlineが始まり、この実行期限を超えたproviderだけがprocess再起動まで無効化される。resolverへ渡されたcontextをStorage I/Oにも必ず渡すこと。contextを無視する処理はhostから強制終了できないが、hostは同じproviderの実行をcapacity 1に制限するため、timeout後に残留するresolver goroutineはproviderごと最大1本になる。

resolverから本体のpolicy解決を呼び戻してはならない。同じ入力では自分のin-flight結果を待ち、異なる入力では自分が保持しているcapacity 1 tokenを待つため、いずれも外側のresolver deadlineを使い切ってproviderがprocess再起動まで無効化される。

contributionの`Priority`は`0..2`で、大きいpriorityのgroupだけをnative roleと同じ規則で集約する。同じprovider内での重複判定はcontributionの種別で違う — **追加contribution（`ReplaceRoleID`なし）は`Key`と`Order`の組**で一意で、`Order`は同一`Key`の複数寄与の並びを決める。**置換contribution（`ReplaceRoleID`あり）は`Order`を0に固定したうえで`Key`と`ReplaceRoleID`の組**で一意になる（後述）— 置換は`Order`を選べないので、同じ`Key`の別ロール置換を`Order`で区別すると必ず衝突する。`UseDefault: true`では`Value`を無視し、そのkeyのnative defaultを同じpriorityへ参加させる。

`ReplaceRoleID`にロールIDを入れると、そのcontributionは「追加」ではなく**置換**になる — 指定したactive manualロールが`Key`にネイティブに持つcontributionだけを、1対1で差し替える。追加だけだとboolのORや数値のmaxでネイティブの値が生き残ってしまうので、計算した値を対象ロールの値として出したい用途には置換が必要になる。

**置換の契約**（`ReplaceRoleID`が空でない場合）:

- 対象は`req.ActiveAssignments`に現れるロールだけ。conditionalロールは`role_assignment`の行を持たないため置換対象にできない
- 置換後のentryは**元のネイティブentryの`priority`を引き継ぐ**。自分で選ぶと二重定義になるので`Priority`と`Order`はどちらも`0`のまま書く
- 置換後も、他のロールのcontribution・providerの通常contribution・instance / server capと同じpriority cascadeと型集約を行う
- `explicit`も`UseDefault`に従う。`UseDefault: true`の置換は「このロールのoverrideをベース値に戻す」= ネイティブの`useDefault`と同じ扱い
- administrator / moderator判定は対象外のまま

```go
func effectivePolicies(ctx plugin.Context, inv plugin.EffectivePolicyInvalidator) (plugin.EffectivePolicyRegistration, error) {
	return plugin.EffectivePolicyRegistration{
		Keys: []string{"mentionLimit"},
		Resolve: func(c context.Context, req plugin.EffectivePolicyRequest) ([]plugin.EffectivePolicyContribution, error) {
			out := []plugin.EffectivePolicyContribution{}
			for _, a := range req.ActiveAssignments {
				// ロールごとに1件の置換を出す。Priority / Order は 0 のまま渡す =
				// 元のネイティブentryのpriorityを引き継ぐ。
				out = append(out, plugin.EffectivePolicyContribution{
					Key:           "mentionLimit",
					Value:         40,
					ReplaceRoleID: a.RoleID,
				})
			}
			return out, nil
		},
	}, nil
}
```

値はnative keyの型に一致させる。boolはOR、integer-native policyは最大値、`chatAvailability`は`available`、`readonly`、`unavailable`の順で寛容な値、`uploadableFileTypes`はtrim後のset unionを使う。`optOutNotificationTypes`は**set intersectionを使う** — 「受け取らない」一覧なのでunionにすると複数ロールに属するほど通知が減り、他のpolicyが緩い方へ倒れるのと向きが食い違うため (#2898)。ロールに保存された値のうち型不一致の候補は集約から除外し、有効な候補が1件も無ければnative defaultへ戻す。nilでない空のslice(`[]string{}`・`[]any{}`)は有効な候補として数えるので、`uploadableFileTypes`の候補がすべて空なら結果も空になり、アップロードはすべての型で拒否される(本家と同じ)。一覧のポリシー(`uploadableFileTypes`・`optOutNotificationTypes`)に返した型付きのnil(`[]string(nil)`・`[]any(nil)`)は、そのcontributionを出さなかったのと同じに扱う(bool・数値・文字列のポリシーに返すと、下の型不一致になる)。優先度の段にも入らないので、高い`Priority`で返しても低い優先度のロールの値は消えない。`ReplaceRoleID`付きで返しても置換にならず、そのロールの値が残る。providerが返したcontributionの値の型がnative keyと合わないときは、集約から除くのではなく、そのproviderの解決全体を失敗として扱い、宣言したkeyはすべてnativeの結果に戻す。integer-native policyは`int`、host `int`範囲内の`int64`、または有限かつhost `int`範囲内の`float64`を受理する。`float64`の小数部は拒否・切り捨てず、結果のpolicy mapでも小数として維持する。typed integerは`2^53`を超えても`float64`へ変換せず比較する。

受理されたinteger-native policyはpolicy map内ではhost `int`の精度を維持する。consumerが分・MBなどを`time.Duration`、byte数、件数などの固定幅表現へ変換するときにだけ、consumer固有の境界処理を行う。容量・件数などは表現可能範囲へ飽和し、rate limitの最小間隔が正方向overflowする場合は実質的な無期限拒否を避けるため元の間隔へ戻す。大きな正数がwrapして負数・無制限扱いになることはなく、通常範囲の値・単位・instance/server capの優先順位は変わらない。

未宣言key、unknown key、priority範囲外、order重複、型不一致、NaN、infinity、範囲外整数、enum外の値、空または非文字列の配列要素が1件でもあればprovider全体を失敗として扱う。resolverのerrorやpanicも同様。失敗providerが宣言したkeyはnative結果へ戻し、同じkeyに対する他providerの貢献も破棄する。宣言していないkeyには成功providerの貢献を適用し続ける。成功値はproviderごとのLRUへ保存し、evictionまたはinvalidation後のresolver失敗はcacheせずnativeへ戻す。fallbackはproviderごとの累積回数が1、2、4、8...回になった時だけ匿名warningとして記録し、恒常障害でrequestごとにlogを増やさない。診断errorとwarningはplugin名、user/role/policy ID、provider output、panic値を含まない。

**置換が複数providerから重なったときはmalformedではない。** 上に挙げた失敗条件は「provider自身の出力が壊れている」場合で、置換の競合はそうではない。同じ`Key`と`ReplaceRoleID`を複数providerが置換した場合は**競合**になる。hostはそのpairを置換として受け入れず、ネイティブcontributionへ戻す — どちらの値も採らないので、管理者が設定したロールの値が残る。provider全体は失敗扱いにしないので、**ネイティブへ戻るのはそのpairだけで、他のkeyの追加contributionも他のロールの置換も通常どおり効く**。checked解決はこの結果を競合を表す固定errorと伴って返し、unchecked解決は同じ結果を返して競合errorだけを捨てる。provider失敗と併発した場合は両方のerrorが`errors.Is`で辿れる。provider失敗は宣言keyをネイティブへ戻すので、他のproviderの置換も同じkeyなら巻き戻る。

instance/server capはplugin集約の後に適用する。`chunkedUploadMaxConcurrentSessions`と`chunkedUploadMaxPendingMb`へ`0`以下の無制限値を返しても、positiveなcapが設定されていればcap値になる。`maxFileSizeMb`はserver capを超える値だけがcap値に下がり、`0`以下はそのまま残る (本家と同じく、`0`以下は「保存できない」の意味になる。`driveCapacityMb`も同じ)。

`Resolve`は、明示的なinvalidationの間は`UserID`、sorted active `RoleIDs`、`ActiveAssignments`だけで結果が決まる純粋関数として実装する。時刻、request固有情報、未通知の外部状態へ依存してはならない。**同じ`RoleIDs`でも`ActiveAssignments`が違えば結果が違ってもよい**ので、hostはproviderごとの成功結果cache keyにassignment IDを含める（付け外し / 再割り当ての直後に前の結果を返さないため）。cacheはoperator設定`effectivePolicyProviderCacheEntries`（既定10000件、providerごと）のLRUであり、eviction時は同じ入力を再解決する。

plugin独自の書き込みでpolicy入力が変わった場合は、永続化のcommit成功後にだけ`inv.InvalidateUser`または`inv.InvalidateRole`を呼ぶ。provider失敗の結果はcacheしない。in-flightの古いnative role/provider結果はinvalidation後のrequestへ返さず、cacheにも戻さない。conditional roleの対象userはassignment rowから列挙できないため、role invalidationは全userのrole/policy cacheを保守的に破棄する。匿名（空`UserID`）にはper-user invalidationが無いため、匿名結果に影響する状態変更では`InvalidateRole`を使う。

## ノートの配送先を絞る

`Definition.NoteDelivery`で、ローカルのノートを連合する先のホストを、ノートごとに絞れる(#4199)。CherryPickの「連合配送の対象」を移すために足した口で、指定の受け付けと保存はプラグインが持ち、配送と照会への適用は本体が行う。

**絞ることしかできない。** 本体は、今までどおりに配送先と照会の可否を決めたうえで、プラグインが返した条件に合わないホストを外すことにだけ使う。プラグインが配送先を増やしたり、本体が見せない投稿を見せたりする口は無い。

```go
func noteDelivery(ctx plugin.Context) (plugin.NoteDeliveryRegistration, error) {
	db := ctx.Storage().DB()
	return plugin.NoteDeliveryRegistration{
		Prepare: func(c context.Context, req plugin.NoteDeliveryPrepareRequest) error {
			var opt struct {
				Mode  string   `json:"mode"`
				Hosts []string `json:"hosts"`
			}
			if err := json.Unmarshal(req.Option, &opt); err != nil {
				return fmt.Errorf("%w: %w", plugin.ErrBadNoteOption, err)
			}
			_, err := db.ExecContext(c, `INSERT INTO targets (note_id, user_id, mode, hosts) VALUES ($1, $2, $3, $4)`,
				req.NoteID, req.UserID, opt.Mode, strings.Join(opt.Hosts, ","))
			return err
		},
		Targets: func(c context.Context, noteIDs []string) (map[string]plugin.DeliveryTargets, error) {
			out := map[string]plugin.DeliveryTargets{}
			// noteIDs の行を読み、条件のあるノートだけを out に入れる。
			return out, nil
		},
		// 省略できる。要らなくなった行を片付ける。
		ForgetNotes: func(c context.Context, noteIDs []string) error {
			for _, id := range noteIDs {
				if _, err := db.ExecContext(c, `DELETE FROM targets WHERE note_id = $1`, id); err != nil {
					return err
				}
			}
			return nil
		},
		ForgetUser: func(c context.Context, userID string) error {
			_, err := db.ExecContext(c, `DELETE FROM targets WHERE user_id = $1`, userID)
			return err
		},
	}, nil
}
```

- **指定は`notes/create`の`pluginOptions.<プラグイン名>`で受け取る。** 本体は中身を読まずに`Prepare`へ渡す。`Prepare`は**ノートを保存する前**に、保存するIDで呼ばれる。保存の後だと、条件を書く前に配送が走りうるため
- **`Prepare`のエラーはノートを作らない。** `plugin.ErrBadNoteOption`を包んだエラーは400 `INVALID_PARAM`、それ以外は500になる。どちらも、プラグインのメッセージは利用者に返さない。`pluginOptions`に、登録されていないプラグインの名前があっても400になる (絞ったつもりの指定を黙って捨てない)。値が`null`の項目は送られなかったものとして扱い、名前も確かめない。400以外の失敗 (エラー・panic・期限切れ) は、プラグインの名前とノートのIDを付けて本体のログに残す。panicは値とスタックも残す
- **`Targets`は配送と照会のたびに呼ばれる。** 1回に渡すIDは20件まで。条件の無いノートは返す map に入れない。**エラー・panic・5秒の期限切れは「どこにも配らない・誰にも見せない」になる**。どのノートを絞っていたかも読めないので、そのとき渡したノートは、条件を付けていないものも含めて全部が対象になる。プラグインの障害のあいだは、そのサーバーのローカルのノートが1つも連合しない。配送の再試行は無いので、障害のあいだに作られたノートは連合しないまま残る。障害のあいだに止めた引用の承認のUpdateとQuoteRequestも、送り直さない (QuoteRequestは送り直しの予定も作らない)。照会は404ではなく503にする (下を参照)
- **`ForgetNotes` / `ForgetUser`で、`Prepare`が書いた行を片付けられる (#4202)。** どちらも省略できる。`ForgetNotes`は、`Prepare`の後にノートの保存に失敗したとき (行が書かれていないことをDBのprimaryで確かめられたときだけ。読み取りのレプリカは見ない。保存の後で失敗したノートは照会されうるので、条件を残す)と、ローカルのノートを削除したとき (`notes/delete`やモデレーターによる削除など、削除のサービスを通るもの) に、そのノートのIDで呼ばれる。どちらも、作成や削除の応答を待たせないよう、別のgoroutineから呼ぶ。同時に走る呼び出しは8件までで、それを超えた分と、サーバーを止めている途中の分は呼ばずに捨てる (本体のログに残る)。返信先やリノート元の削除に伴ってDBの外部キーで消えるノートには呼ばれない。保存した`localOnly`のノートにも呼ばない (連合はしないが、OGPを隠すのに条件を使う)。`ForgetUser`は、ローカルの利用者の削除のジョブが、その利用者のノートを消し終えた後に呼ぶ。どちらも、エラー・panic・期限切れは本体のログに残すだけで、ノートの作成や削除は止めない。呼ばれなかった行が残っても、IDは使い回されないので他のノートには効かない。片付けは、まだ配送の枠を待っている作成の配送より先に走ることがあり、プラグインが複数あると、1つずつ順に片付ける途中を配送が読むこともある。本体は、条件を読んだ後でノートがまだあるかをDBのprimaryで確かめ、無ければ配らない。読んだ条件が絞っていても確かめる (片付けの途中なら、残った条件は一部のプラグインのものでしかない)。確かめないのは、読んだ条件が誰にも配らないものだったときだけ。このため、プラグインの側で片付けを遅らせる必要はない。**確かめられなかったとき (primaryの一時的な障害など) も配らない。** 条件を付けていないノートも含めてそのノートは連合せず、配送の再試行も無いので、連合しないまま残る (`Targets`の障害と同じ)
- **期限は`Prepare` / `Targets`に渡す`context`でしか伝わらない。** 本体はプラグインの処理を途中で止められないので、`context`を見ない処理は期限を過ぎても戻るまで配送や照会を待たせる。期限を過ぎてから返った結果は、成功でも失敗として扱う
- **ホストは利用者の`host`と比べる。** 配送ではフォロワー・宛先の利用者の`host`を見る。inboxのURLのホストではない (inboxを別のホストに置くサーバーで、判定がずれるため)。比べる前に、本体が両方を利用者の`host`と同じ形 (小文字・punycode・末尾の`.`と既定のポートを外したもの) にそろえる。`Bad.Example`・`bad.example.`・`bad.example:443`・`bad.example:80`・`パイ.example`は、それぞれ`bad.example`・`xn--eckve.example`と同じに扱う (`:80`は、httpのactorの`host`がポートを外した形で持たれるため。#4202)。既定でないポート (`bad.example:8443`) は別のサーバーのまま扱う
- **ホスト名として読めない値は、条件ごと読めないものとして扱う (#4202)。** URL (`https://bad.example`)・パスの付いた値 (`bad.example/`)・ワイルドカード (`*.bad.example`)・空文字などを1つでも含むと、そのノートはincludeでもexcludeでも、どこにも配らず誰にも見せない (照会は404)。そのまま比べると、どの利用者の`host`とも一致せず、excludeでは外したはずのサーバーへ届くため。ホスト名として読めるのは、英数字・`-`・`_`のラベルを`.`でつないだもの (IPアドレスを含む)・括弧で囲んだIPv6のアドレスで、どちらも数字のポートを付けられる。ほかのノートの条件には影響しない
- **ホストは完全一致で比べる。** excludeに`bad.example`と書いても、`sub.bad.example`の利用者には届く (includeでも`sub.bad.example`は許さない)。管理画面のブロック (`blockedHosts`) はサブドメインも含めて止めるので、扱いが違う。サブドメインも外すときは、それぞれ書く
- **フォロワーへの配送は、shared inboxの単位でしか分けられない。** 許すホストと許さないホストの利用者が同じshared inboxを使っていれば (1つのサーバーが複数のドメインの利用者を持つとき)、そのinboxへは送る。送らなければ許したホストにも届かないため。excludeにそのうち片方のドメインだけを入れても、外したドメインのサーバーには届く
- **絞ったノートはrelayへ流さない。** relayは受け取ったものを加盟する全サーバーへ配り直すので、ホストで絞れない
- **照会 (`/notes/:id`・`/notes/:id/activity`・引用の承認 (`/notes/:id/quote-authorizations/:authId`)・outbox・featured) は、照会してきたサーバーのホストで判定する。** 署名を本体が持っている鍵で確かめられれば署名した利用者の`host`、確かめられなければUser-Agentに書かれたホスト (MisskeyとMastodonは自分のURLを入れる。CherryPickと同じ判定) を使う。どちらでも分からない相手 (自分のホストを名乗るUser-Agentを含む) は、ログインしていない閲覧者と同じく自分のホストとして判定する (#4203)。自分のホストを条件に入れていなければ、includeでは見せず、excludeでは見せる。署名は確かめられたが、署名した利用者が凍結・削除されているか、こちらが配送しない相手のときは、絞ったノートを1つも見せない (空文字として扱うと、外したホストが署名を付けるだけでexcludeのノートを照会できるため)。見せないときは`/notes/:id`・`/notes/:id/activity`・引用の承認は404、outboxとfeaturedの一覧からは外す。引用の承認は、承認したノートと、引用したノートがこのサーバーのノートならその両方で判定する。**条件を読めないとき (`Targets`の障害) は、どれも503にする** (#4202)。404を「消えた」と扱う相手で、障害が直っても戻らなくなるため。障害は渡したノートの全部 (条件の無いものも含む) に同じく出るので、503でもどのノートを絞っているかは漏れない
- **`/notes/:id`をWebページ (HTML) として取られたときは、絞ったノートのOGP (要約・添付・作者) を出さない。** 外したサーバーがリンクカードを作るために取ると、署名もUser-Agentも無しに中身を読めるため。条件を読めないときも出さない。条件に自分のサーバーのホストを入れても、OGPは出さないまま (下を参照)
- **条件には自分のサーバーのホストも書ける (#4203)。** ログインしていない閲覧者には、自分のホストからの照会として同じ条件を当てる。includeに自分のホストを入れたら見せ、入れなければ見せない。excludeに入れたら見せず、入れなければ見せる。効くのは、ノートの埋め込み (`/embed/notes/:id`。文脈なしのシェルにする)・フィード (`/@user.rss`・`.atom`・`.json`。載せない)・ログインしていないときの`notes/show` (見られない公開範囲のノートと同じく、本文を伏せて`isHidden`にする)と、署名もUser-Agentのホストも無いActivityPubの照会 (上を参照)。条件を読めないときも見せない。**`Targets`の障害のあいだは、どのノートに条件があるかも読めないので、条件を付けていないノートも含めて、サーバーのローカルのノートをすべてこれらの経路で伏せる。** **ログインしているローカルの利用者と、タイムライン・検索・`users/notes`などのほかのAPI、ユーザーのタイムラインとクリップの埋め込み (`/embed/user-timeline/:user`・`/embed/clips/:clip`) には効かない。** 公開のノートは、これらの経路でWebから読めるので、この機能で隠しきることはできない。リノート元・返信先として別のノートに埋め込まれたときも絞らない。自分のホストを外したノートを引用せずにリノートすると、そのリノートの埋め込みと`notes/show`は、元のノートを本文ごと出す。自分のホストは、設定の`url`のホストを、ほかのホストと同じ形 (小文字・punycode・既定のポートを外したもの) にそろえたもの
- **User-Agentは相手が自由に書ける。** 外したホストはUser-Agentを書き換えれば照会でき、許したホストを名乗ればincludeのノートも照会できる。照会の判定は、信頼しないサーバーへ配送しないための補助と考えること
- 適用するのは、Create・Announce (リノート)・引用の承認に伴うUpdate・投票のUpdate(Question)・QuoteRequestの配送と、上の照会。Deleteは絞らない (中身を持たず、届いていない相手には何も起きない)
- **登録はロールに関係なく行われる。** 条件の保存はAPIのプロセス、投票のUpdateの配送はキューのプロセスで走るため。登録 (`NoteDelivery`の呼び出し) に失敗すると起動を止める
- **プラグインを無効にすると絞り込みも止まる。** 本体は条件を持っていないので、無効にした後は、絞ったノートも今までどおりに配送・照会される。止める前に運営者へ知らせること
- 下書きと予約投稿 (`notes/drafts/create`・`notes/drafts/update`) は`pluginOptions`を受け取れない。`null`以外の値があれば400 `INVALID_PARAM`にする (黙って捨てると、予約の時刻に絞られないまま連合するため)

テストでは`plugintest`の`NoteDelivery`で登録を取り出し、`Prepare` / `Targets`を直接呼ぶ。migrationは本体と同じ実装で適用される。

```go
reg := plugintest.New(t).WithName("targets").WithDB(db).NoteDelivery(Plugin)
if err := reg.Prepare(context.Background(), plugin.NoteDeliveryPrepareRequest{NoteID: "n1", UserID: "u1", Option: json.RawMessage(`{"mode":"include","hosts":["a.example"]}`)}); err != nil {
	t.Fatal(err)
}
```

## 設定

```go
type config struct {
	MaxLength int `json:"maxLength"`
}

c := config{MaxLength: 30}          // 既定値を入れてから渡す
if err := ctx.Config().Unmarshal(&c); err != nil {
	return err
}
```

設定が書かれていなければ `v` は変更されないので、既定値がそのまま残る。

**キーの大文字小文字に注意。** 読み込みに使っている Viper はキーを小文字化する（`apiKey` → `apikey`）。構造体のフィールドは `encoding/json` が大文字小文字を無視して照合するので camelCase のタグで問題ないが、**map で受ける設定はキーの大小が復元されない**。

## 秘密の値

API キーやトークンのように、設定ファイルに書きたくない値を**管理画面から入れてもらい、暗号化して DB に置く**仕組み (#3470)。

```go
var Plugin = plugin.Definition{
	Name:       "mybot",
	APIVersion: plugin.APIVersion,
	Secrets: []plugin.SecretSpec{
		{Name: "apiKey", Description: "外部サービスの API キー"},
	},
	Jobs: jobs,
}
```

`Secrets` で宣言した名前ごとに、コントロールパネルの「サーバープラグイン」に入力欄が出る。値はサーバー側で読む。

```go
func jobs(pctx plugin.Context, j plugin.Jobs) error {
	j.Handle("post", func(ctx context.Context, _ json.RawMessage) error {
		key, err := pctx.Secrets().Get(ctx, "apiKey")
		switch {
		case errors.Is(err, plugin.ErrSecretNotSet):
			// まだ入れられていない。止まらずに案内を出す
			pctx.Logger().Warn("apiKey が未設定です (コントロールパネル > サーバープラグイン)")
			return nil
		case errors.Is(err, plugin.ErrSecretsUnavailable):
			// 運営者が pluginSecretKey を設定していない
			return nil
		case errors.Is(err, plugin.ErrSecretUnreadable):
			// 鍵が変わった。管理画面から入れ直してもらう
			return nil
		case err != nil:
			return err
		}
		return callService(ctx, key)
	})
	return nil
}
```

**呼ぶたびに DB から読んで復号する。** 管理画面で入れ替えた値は次の `Get` から使われ、再起動は要らない。

**値は書き込み専用。** 保存した値は管理画面にも本体の API の応答にも出ず、出るのは「設定済みか」と、20 文字以上の値の末尾 4 文字だけ。**読んだ値を自分のルートの応答に入れないこと** — この約束をプラグインが自分で破ることになる。ログにも出さない。

| | |
|---|---|
| 名前 | 英字で始まり、英数字と `_` `-` だけで 64 文字以内。宣言 (`Validate`) でも保存でも同じ規則で検査する |
| 値 | 1 バイト以上 8 KiB 以下の UTF-8。**管理画面から入れた値は前後の空白・改行を落として保存する** (貼り付けた API キーに付いた改行で認証が失敗するのを防ぐ)。空白だけなら断る。`ctx.Secrets().Set` はバイト列をそのまま置く |
| 範囲 | プラグインごとに分かれる。他のプラグインの同名の値は `ctx.Secrets()` からは見えない。**これは API の範囲であってセキュリティ境界ではない** (#2476、[最初に知っておくこと](#最初に知っておくこと)) — プラグインは本体と同じプロセス・同じ DB で動き、設定ファイルの鍵も読める |
| 管理画面から入れられるもの | **宣言した名前だけ**。宣言していない名前は、プラグインが `Set` で置いたもの (OAuth で受け取ったトークンなど) として一覧に出て、管理画面からは削除だけができる |
| 書き換えられる人 | 管理者だけ (モデレーターは不可)。ブラウザでログインした token に限り、アプリや API の token では一覧も見られない |

`ctx.Secrets().Set` / `Delete` でプラグイン自身が値を置くこともできる。**鍵が設定されていなければ、どの操作も `ErrSecretsUnavailable` を返す** (平文で置く経路は無い)。鍵が無い環境でも起動を止めず、機能を止めて案内を出す作りにすること。

暗号化の形と、鍵の入れ替え・紛失の手順は[運営者向け](operating.md#秘密の値)。

### 独自の管理画面に入力欄を置く

コントロールパネルの「サーバープラグイン」に入力欄が出るので、何もしなくても使える。自分の管理画面にも置きたいときは `MkPluginSecrets` を使う。

```vue
<script setup lang="ts">
import { MkPluginSecrets } from '@/plugin-api.js';
</script>

<template>
<MkPluginSecrets plugin="mybot"/>
</template>
```

管理者でなければ「管理者だけが扱える」と出る。入力口は本体が張る予約パス (`/api/plugin/<name>/_secrets`、`/_secrets/set`、`/_secrets/delete`) で、プラグインが同じパスを登録することはできない。

**入力口が無いと 200 + `{}` が返ることがある。** `Secrets` を宣言していない・無効になっているプラグインには予約パスを張らない。そのプラグインがルートか peer の受け口を持っていれば `POST /api/plugin/<name>/_secrets*` は 404 になるが、どちらも持たないとき・無効なとき・入っていないときは本体の API の catchall に落ち、エラーではなく `200 {}` になる (GET 以外の未登録エンドポイントと同じ扱い)。スクリプトから叩くときは、一覧の応答に `secrets` 配列があるか、保存が 204 で返ったかを見ること。`MkPluginSecrets` はこの形を見分けてエラーとして出す。

## ブラウザの制限を緩める

`Definition.Browser`で、プラグインのフロントエンドに要るブラウザの許可を宣言する(#4477)。本体はSPAの画面にCSPとPermissions-Policyを付けていて、既定では次のことができない。CSPの2つ(`ConnectAnyHTTPS`と`WebAssembly`)が効くのは、運営者がCSPを有効にしている(`frontendContentSecurityPolicy`が`report-only`か`enforce`。既定は`off`)ときだけ。それでも、CSPを有効にした構成で動くよう、要るものは宣言しておく。

| 宣言 | 緩めるもの | 使いどころ |
|---|---|---|
| `ConnectAnyHTTPS` | CSPの`connect-src`に`https:`を足す。任意のHTTPSの宛先へ`fetch`できる | 利用者が接続先を決めるサービスのクライアント(Matrixのhomeserverなど) |
| `WebAssembly` | CSPの`script-src`に`'wasm-unsafe-eval'`を足す。WebAssemblyをコンパイルできる(JavaScriptの`eval`は禁止のまま) | 暗号のライブラリなど、WASMで配られるもの |
| `Microphone` | Permissions-Policyを`microphone=(self)`にする。マイクの許可を利用者に求められる | 通話・録音 |

```go
var Plugin = plugin.Definition{
	Name:       "matrix",
	APIVersion: plugin.APIVersion,
	Browser:    plugin.BrowserAllowances{ConnectAnyHTTPS: true, WebAssembly: true, Microphone: true},
}
```

- **緩むのは、そのプラグインが有効なときだけ。** 有効なプラグインの宣言を合わせて、SPAの画面(SSRのページと、OAuthの同意の画面を含む)に付ける。埋め込みの画面(`/embed/`)は、CSPもPermissions-Policyも緩めない。Permissions-Policyは、それ以外の全応答(APIなど)に付く
- **選べるのはこの3つだけ。** 任意のCSPの文字列は受け付けない。ほかの許可が要るなら、意味と危険を書いて本体に足す
- **インスタンス全体の守りが弱まる。** XSSが起きたとき、`ConnectAnyHTTPS`は読み取ったデータを任意の宛先へ送れるようにし、`Microphone`はマイクへ手を伸ばす余地を作る。要らないものは宣言しない
- 宣言は管理画面のサーバープラグインの一覧に出る。起動のログ(`plugin relaxes the browser policy`)には、有効なプラグインのぶんだけ出る
- カメラと画面の共有は、本体が元から禁止していないので、宣言は要らない
- **ルートやジョブを持たず、`Browser`だけを宣言するプラグインでもよい(#4484)。** フロントエンドだけで動くクライアントのように、許可を宣言するためだけにGoの`Definition`を置く形。許可を1つも立てない`Browser`は、宣言していないのと同じに扱う

## 外へ HTTP を出す

**自分で `&http.Client{}` を作らないこと。** `ctx.HTTP()` が返す client を使う。

```go
hreq, err := http.NewRequestWithContext(req.Context(), http.MethodGet, "https://example.com/api", nil)
if err != nil {
	return err
}
res, err := ctx.HTTP().Do(hreq)
if err != nil {
	return err
}
defer res.Body.Close() //nolint:errcheck // 読み捨て
```

この client は次を既に持っている。

| | |
|---|---|
| SSRF ガード | プライベート IP / 非 http(s) への接続を落とす |
| 運営者の設定 | `proxy` / `outgoingAddress` / `outgoingAddressFamily` |
| timeout | 1 リクエスト 30 秒 |

素の client を使うと、運営者が proxy を設定していても**そのプラグインだけがサーバーの素の IP で外へ出る**。リモートに「このインスタンスの所在」を渡すことになるので、匿名性を期待している運営者の前提が崩れる。

**`Transport` を差し替えないこと。** 差し替えると上の 2 つが消える。

**期限を延ばすときは、client の写しを作る。** `http.NewRequestWithContext` の context で期限を**縮める**ことはできるが、`Client.Timeout` (30 秒) は context とは別に効くので、context では**延ばせない**。長く待つ要求は、返ってきた client を書き換えずに写しを作り、写しの `Timeout` を変える (#3603)。

```go
hc := *ctx.HTTP()
hc.Timeout = 2 * time.Minute
res, err := hc.Do(hreq)
if err != nil {
	return err
}
defer res.Body.Close() //nolint:errcheck // 読み捨て
```

写しも同じ `Transport` を使うので、SSRF ガードと運営者の設定はそのまま効く。返ってきた client そのものの `Timeout` を書き換えると、そのプラグインの他の要求にも効き、並行に走る要求と data race になる。`Timeout` を 0 にすると期限が無くなるので、正の値を入れる (0 にするなら要求の context で必ず期限を付ける)。

これは**セキュリティ境界ではない** — プラグインは `net/http` を直接使えるので、これは「間違えにくい既定」を配るもの。

テストでは `plugintest.Harness.WithHTTPClient` で差し替える。設定しないと `ctx.HTTP()` は必ず失敗する client を返す (既定を素の client にすると、テストが気付かないうちに本物の外部サービスへ出ていくため)。

## フロントエンド

`frontend/index.ts` を置くと Vite のビルドに取り込まれる。

```ts
import { definePlugin } from '@/plugin-api.js';
import MyCard from './MyCard.vue';

export default definePlugin({
	name: 'myplugin',
	setup(host) {
		host.slot('profile:info', { component: MyCard });
	},
});
```

**`setup` では応答を待たない。** クライアントの起動は、すべてのプラグインの `setup` が順に終わるのを、合わせて 5 秒まで待つ。過ぎたら待たずに起動するので、その後に登録したもの (スロット、ノートのバッジ、投稿フォームの指定など) は、画面に出なかったり、覚えておいた指定が外れたりする。登録を先に済ませ、API の呼び出しは待たずに始めるか、コンポーネントの中で行う。

### スロット

| 名前 | 位置 |
|---|---|
| `profile:info` | ユーザーのプロフィール（`ctx.user` が渡る） |
| `settings:profile` | 設定 > プロフィール |
| `admin:federation` | コントロールパネル > 連合（一覧の手前） |
| `admin:instance-info` | インスタンス情報の概要タブ（`ctx.host` が渡る） |
| `admin:user` | ユーザーのモデレーション画面の概要タブ（`ctx.user` が渡る）。`profile:info` と違い**モデレーターにしか見えない**ので、裁く材料はこちらへ置く |
| `admin:abuse-report` | コントロールパネル > 通報の各カード（通報の本文の下。`ctx.report` が渡る）。**畳まれたカードでは描画されず、モデレーターがカードを開いたときに初めて描画される**。閉じて開き直したときに、もう一度描画されることもある（スマートフォンのフォルダのページ表示）ので、描画のたびに初期化しても困らないように書く。渡るのは通報の `id`・`targetUserId`・`reporterId`・`resolved`・`resolvedAs` だけで、本文は渡らない。要るなら `admin/abuse-user-reports` で読む。通報のイベント (#3182) で作った補足を、モデレーターが判断する場所に出すのに使う。枠は表示専用で、解決などの操作は本体のボタンが行う |
| `app:banner` | どの画面にも出る帯（#4493）。ログインしているときだけ、画面の上部に出る（universal と deck はお知らせの下・ステータスバーの上、zen はページの上端。デッキに戻るボタンがあればその下）。ログイン前の画面と別窓には出ない。`ctx` は空。**ページの外（UI の枠）にあるので、画面を移っても作り直されない**。通話中の表示のように、ページをまたいで続く状態を出すのに使う。**全員のすべての画面に出るので、出すものが無いときは何も描かない**こと |

**位置は意味で定義されている。** upstream がコンポーネント名を変えても壊れない。

**描画されることは権限の保証ではない。** `admin:` で始まるスロットはモデレーター
向けのページにしか無いが、それは UI の都合でしかない。バックエンドは
`Request.IsModerator()` (公開面は[一覧](#公開面の一覧)を参照) で必ず自分で守ること。

管理向けのスロットでは、**権限が無いときに何も描かないこと**も考える。空の枠が
挟まると、本体の UI の邪魔になる。

```ts
// 403 は「モデレーターでない」なので黙って消える。それ以外は理由を出す
// (読み込み失敗と権限不足で対応が変わる)。
try {
    data.value = await api('overview', {});
    hidden.value = false;
} catch (err) {
    if ((err as { message?: string })?.message?.includes('権限')) {
        hidden.value = true;
        return;
    }
    error.value = '読み込めませんでした';
}
```

### 独自ページ・管理画面

**`setup` ではなく `definePlugin` で宣言する。**

```ts
export default definePlugin({
	name: 'myplugin',
	pages: [
		{ path: '/', component: TopPage, navTitle: 'マイプラグイン', navIcon: 'ti ti-puzzle' },
		{ path: '/', component: AdminPage, admin: true },
	],
	setup(host) { ... },
});
```

| | パス |
|---|---|
| 通常 | `/plugin/<name><path>` |
| `admin: true` | `/admin/plugin/<name><path>` |

**名前空間を切るのは意図的**で、本体のパスと混ざると upstream が同名のページを足したときに衝突する。

`navTitle` を指定すると**メニューに項目が出る**。

| | 出る場所 |
|---|---|
| 通常のページ | **「もっと」（ランチパッド）**。利用者が設定でサイドバーに常設できる |
| `admin: true` | コントロールパネルの左メニュー（「プラグイン」の節） |

**省くとルートは生えるがメニューには出ない。** 別の画面から遷移させる場合はそれでよいが、管理画面で省くと URL を直打ちするしかなくなる。

> **既定のサイドバーには入らない。** サイドバーの並びは利用者ごとの設定 (`prefer.r.menu`) で決まり、そこに列挙された項目だけが描画される。プラグインが勝手に常設されると、利用者の持ち物を運営者が占領することになるので、そうしていない。欲しい利用者は「ナビゲーションバーを編集」から追加できる。

> **なぜ宣言なのか。** ルーターは**モジュール読み込み時**に現在の URL を解決する。`setup` で登録すると、その時点では未登録なので**直接 URL を開いたときだけ 404 になる**（画面遷移では動くので気付きにくい）。宣言なら読み込み順に依存しない。

管理画面は `/admin` の配下に入るので**モデレーター以上にしか表示されない**。

> **画面を隠すのは UI の都合でしかない。** バックエンドは別途守ること。

```go
r.POST("/admin/stats", func(req plugin.Request) (any, error) {
	if !req.IsModerator() {
		return nil, plugin.Errorf(http.StatusForbidden, "権限がありません")
	}
	...
})
```

`Request.IsModerator()` / `IsAdministrator()` が使える。**未認証・判定不能なときは false** を返す（判定できないときに通すと、権限の穴が「動いているように見える」形で残る）。

### レート制限は一律の既定値

本体の per-endpoint テーブルはプラグインのパスを持たないので、**登録したルートには一律の既定の上限が掛かる**（`internal/server/middleware/ratelimit_defs.go` の `PluginRouteDefaultLimit`、10 分に 600 回）。数えるのはルート（パスの型）ごとに、本体の endpoint と同じ単位（ログインしていれば利用者とIP、していなければIP。ロールの `rateLimitFactor` が 0 以下の利用者は、本家と同じく利用者では数えずIPだけで数える。#4143）。超えると本体と同じ 429 `RATE_LIMIT_EXCEEDED` になる。`plugin.Router` には上限を宣言する口が無いので、ルートごとに値を変えることはできない。peer の受け口（`_peer`）には掛からない（専用の上限がある）。管理者が `disableEndpointRateLimits` で本体の上限を切ると、これも切れる。

**`r.GET` で登録したルートは HEAD にも応える**（本家の Fastify と同じ。#3925）。`plugin.Request` はメソッドを持たないので、handler は HEAD を見分けられず、GET と同じく最後まで動く（返した本文は本体が捨てる）。状態を変える処理は GET に置かず、POST にする。

この値は叩き続けるものを止めるためのもので、重い処理（画像の生成、外部への問い合わせ、集計クエリ）を守るには緩い。そういう処理は自分でも持つこと。素直なのは結果をキャッシュすることで、`Storage()` に置くか、プロセス内に持つ。

`API().AsUser()` 越しに本体のエンドポイントを呼ぶ分には、本体のレート制限がその利用者の枠で効く。**`API().Anonymous()` 越しの呼び出しには事実上掛からない。** プロセス内の呼び出しは実在しない `127.0.0.1` を名乗るので IP の枠から外しており、利用者もいないため数える枠が無い。外からの入力を受けて `Anonymous()` で呼ぶなら、プラグイン側で上限を持つこと。`AsUser()` でも、ロールの `rateLimitFactor` が 0 以下の利用者として呼ぶと、利用者の枠も IP の枠も無いので掛からない。

### 2 つの形式

```ts
host.slot('profile:info', { component: MyCard });        // Vue コンポーネント
host.slot('profile:info', (el, ctx) => { /* ... */ });   // 素の DOM
```

Misskey のコンポーネント（`MkInput` など）を使うなら前者。ホストのアプリ内で描画されるので、テーマも provide/inject も本体と同じものが効く。

### 使えるもの

```ts
import { MkInput, MkButton, MkFolder, MkLoading } from '@/plugin-api.js';
// 2026.10.0-mk.5 から
import { MkSelect, MkSwitch, MkAvatar, MkUserName, MkTime, PageWithHeader, useMkSelect, definePage, getUsers } from '@/plugin-api.js';
// #4405 から
import { MkRadios } from '@/plugin-api.js';
```

`getUsers(ids)` は ID の重複を除き、`users/show` を 100 件ずつ呼んで公開ユーザー情報 (`PluginUser`) を返す。見えないユーザー (存在しない・凍結中など) は結果から黙って消えるので、件数は入力以下になり順序も保証しない。形式が不正な ID が混ざると、その 100 件のまとまりごと失敗する。`PluginUser` は misskey-js の `UserLite` そのままで (MkAvatar / MkUserName にそのまま渡すため)、upstream が型を変えると一緒に変わる。

**ここに出ているものだけが「壊さないと約束する範囲」。** プラグインは同じバンドルに入るので技術的には何でも import できるが、それ以外は upstream のリファクタで黙って壊れる。必要なものがあれば Elythia 側に要求すること。

### npm のパッケージを使う

プラグインの frontend は、自分の npm の依存を持てる(#4481)。`frontend/`に`package.json`と`pnpm-lock.yaml`を置くと、本体の frontend をビルドするとき(`build-pre`)に、その場所へ入る。Vite は、import したファイルの場所から`node_modules`を探すので、プラグインのコードからそのまま`import`できる。

```
plugins/<名前>/frontend/
  index.ts
  package.json      # dependencies に使うパッケージ
  pnpm-lock.yaml    # pnpm install --lockfile-only で作る
```

- **入れ方の規則は本体が決める。** lockfile で固定し(`--frozen-lockfile`)、install script を動かさず(`--ignore-scripts`)、公開から 7 日たっていない版は入れない(本体の`minimumReleaseAge`)。本体の依存より厳しく、本体が許している install script と、7 日を待たない例外の一覧は引き継がない。lockfile が無い、`package.json`と合わない、新しすぎる版を含む、のどれかならビルドが落ちる
- **7 日を待てないとき(依存のセキュリティの修正版など)は、本体の`frontend/plugin-deps.yaml`に版を限って書く(#4486)。** 書けるのは`名前@x.y.z`だけで、名前だけ・範囲・`*`を書くとビルドが落ちる。書いた版だけが例外になり、次の版はまた 7 日待つ。プラグインの側から例外を足す方法は無い(本体の運営者が決める)。公開から 7 日たったら、その行は外してよい
- その版で lockfile を作るときは、同じ版だけを例外にする。`--config.minimum-release-age=0`で作ると、ほかの依存まで 7 日たっていない版に上がる
- **lockfile は、同じ規則で作る。** 規則を付けずに作ると、7 日たっていない版を選んだ lockfile になり、ビルドで落ちる

```bash
cd plugins/<名前>/frontend
pnpm install --lockfile-only --ignore-scripts --ignore-workspace --config.minimum-release-age=10080
# plugin-deps.yaml に書いた版を入れるときは、その版だけを例外にする
pnpm_config_minimum_release_age_exclude='["<名前>@<版>"]' pnpm install --lockfile-only --ignore-scripts --ignore-workspace --config.minimum-release-age=10080
```

- **依存はレジストリの版だけにする。** git・tarball の URL・`file:`・`link:`の依存には公開時刻が無く、7 日の規則で判定できないので、lockfile にあればビルドを落とす。lockfile の`resolution`が`integrity`だけでない依存(`jsr:`の依存など、レジストリの標準と違う場所から取るもの)も落とす
- **`pnpm-workspace.yaml`・`.npmrc`・`.pnpmfile.*`を、`frontend/`にもプラグインのディレクトリ(`plugins/<名前>/`)にも置かない。** `package.json`に`packageManager`・`devEngines`・`pnpm`を書かない。どれも入れ方を変えられるので、あればビルドを落とす。`pnpm init`で作ると`packageManager`が入るので、消しておく
- **`node_modules`はプラグインのリポジトリで gitignore する。** ビルドが入れる
- **`make frontend-check`(型の検査)は依存を入れない。** 先に`node scripts/install-plugin-deps.mjs`(`frontend/`で)を流して、プラグインの側に`node_modules`を作っておく。`pnpm dev`は起動のときに入れる。動かしている間に`package.json`を変えたら、起動し直す
- **`vue`は依存に書かない。** 本体のものを使う(`@vitejs/plugin-vue`が本体の`vue`にそろえる)。書くとビルドを落とす
- **大きなパッケージは遅延読み込みにする。** プラグインの入口(`index.ts`)は起動時に全員が読み込む。入口から静的に import すると、そのプラグインを使わない利用者も起動のたびに読み込むことになる。画面は`defineAsyncComponent(() => import(...))`で、パッケージはその画面の中で import する
- 型は、パッケージが持っていればそのまま使える。本体の型チェック(`vue-tsc`)も、プラグインの側の`node_modules`から読む

### API 呼び出し

```ts
const res = await host.api<T>('plugin/myplugin/me', { ... });

const controller = new AbortController();
const abortable = host.api<T>('plugin/myplugin/preview', { url }, {
	signal: controller.signal,
});
```

**POST 固定。** 利用者のセッションがそのまま使われる。第3引数の`signal`へ
`AbortSignal`を渡すと、画面の破棄などに合わせてリクエストを中止できる。

ブラウザからプラグインのHTTP routeを呼ぶ場合は `host.fetch` を使う。
パスは `/api/plugin/<自分のプラグイン名>/...` に限られ、同一オリジンと利用者の
セッションを使う。外部URLへの通信には使えない。

```ts
const response = await host.fetch(`/api/plugin/${host.name}/media/${id}`, {
	signal,
});
if (!response.ok) throw new Error(`media request failed: ${response.status}`);
const blob = await response.blob();
await host.openMedia([{ id, type: 'image', blob, alt: 'Preview' }], id);
```

`openMedia` はブラウザで表示できる画像・音声・動画MIMEだけを受け取り、ホストの
メディアビューアへ渡す。表示用URLはビューアを閉じたときに解放される。
`PluginMediaItem`の`isSensitive`を真にすると、ビューアの中では利用者の設定どおりに隠す。

### 自分のページへ移る (`host.navigate`)

処理の結果に応じて自分のページを開くときは、`host.navigate`を使う (#4502)。
パスはページの登録の`path`と同じ書き方で、`/plugin/<自分のプラグイン名>`の下へ移る。

```ts
await host.navigate('/call'); // /plugin/<name>/call へ移る
```

**自分の名前空間の外へは移れない。** `/`で始まらないパス、`.`や`..`の区切り、`//`、
`\`、`%`、`?`、`#`、空白を含むパスは投げる。

- **本体のメインのルーターで移る。** ページウィンドウの中から呼んでも、そのウィンドウは移らない(`MkA`はウィンドウの中ではウィンドウを移る)。デッキで「ウィンドウで開く」設定のときと、メインのカラムが無いときは、新しいページウィンドウで開く。利用者が押して移るだけなら、`MkA`のリンクを使う
- 管理画面のページ(`admin: true`、`/admin/plugin/<name>`の下)へは移れない
- 登録していないパスを渡しても投げない。見つからない画面になる(メインの画面ならページ全体を読み直し、ページウィンドウなら別のタブで開く)

### センシティブなメディアの表示 (`MkSensitiveMedia`)

カードの中に外部の画像や動画を並べるときは、`MkSensitiveMedia`で包む (#4191)。
本体のメディア表示と同じ規則 (`nsfw`の設定、データセーバー、表示前の確認、
センシティブの強調の枠) で隠し、押されたら出す。

```vue
<template>
<div :class="$style.cell">
	<MkSensitiveMedia :isSensitive="post.sensitive" type="image" :size="image.size">
		<template #default="{ hide }">
			<img :src="image.url" :alt="image.alt" :class="$style.image" @dblclick="hide()">
		</template>
	</MkSensitiveMedia>
</div>
</template>

<script lang="ts" setup>
import { MkSensitiveMedia } from '@/plugin-api.js';
</script>

<style lang="scss" module>
.cell { aspect-ratio: 16 / 9; }
.image { width: 100%; height: 100%; object-fit: cover; }
</style>
```

- **隠している間は既定のslotを描画しない。** 中身の画像や動画は、表示が押されるまで取得されない。slotがmountされたことが「表示された」ことなので、取得や再生はslotの中の部品のmountで始めればよい
- 根の要素は親の幅と高さに従う。隠している間も格子の高さを変えたくなければ、親に`aspect-ratio`か高さを付ける
- `isSensitive`か利用者の設定 (`nsfw` / データセーバー) が変わると、表示した後でも既定の状態に戻す
- props: `isSensitive` (必須)、`type` (`'image' | 'video' | 'audio'`、既定は`'image'`。隠している間の文言とアイコンに使う)、`size` (バイト数。データセーバーが有効なときに出す)、`controls` (表示した後に隠し直すボタン。既定は`true`)
- slotには隠し直す関数`hide`を渡す
- 表示したメディアを`host.openMedia`で開くときは、`initiallyRevealed: true`を渡す。渡さないと、ビューアの中でセンシティブなものを改めて隠し、設定によっては確認を求める
- 確認のダイアログを待つ間に`isSensitive`か設定が変わったら、その確認では表示しない

部品で足りないときは、同じ判定を`host`から呼べる。

```ts
host.shouldHideSensitiveMedia(isSensitive);        // 既定で隠すか (同期)
await host.canRevealSensitiveMedia(isSensitive);   // 表示してよいか (確認のダイアログが出ることがある)
```

`plugin-api.ts`の最上位ではなく`host`に置いているのは、判定が設定とダイアログを読み、
`plugin-api.ts`を読み込むだけでそれらを初期化しないためである。

### プレビュー provider

ノート内のURLカードをプラグイン独自の表示へ差し替える場合は、`setup`で
`host.preview.register`を呼ぶ。

```ts
host.preview.register({
	id: 'post-card',
	priority: 100,
	requiresDetail: true,
	match: input => input.kind === 'url' && new URL(input.href).hostname === 'example.com',
	load: async (input, context, signal) => {
		if (input.kind !== 'url') throw new Error('URL only');
		return host.api('plugin/myplugin/preview', { url: input.href }, { signal });
	},
	component: MyCard,
});
```

- `match`は同期かつI/Oなしで判定する。複数が一致した場合は`priority`の降順、同値なら名前空間付きIDの昇順で1つに決まる。
- `id`はプラグイン内の名前で、hostが`<plugin名>:<id>`へ名前空間化する。同じ名前空間付きIDを二重登録すると例外になる。
- `requiresDetail: true`に一致したURLは、タイムラインでは既存カードを取得せず元URLのリンクとして表示する。詳細画面かつCW展開済み・active・表示領域内になってから`load`を呼ぶ。
- `load`には中止用の`AbortSignal`を渡す。取得中に非active・画面外・unmountになった場合は中止される。取得済みの表示は同じノートが所有する間、非activeや画面外になっても保持される。
- `load`、読み込み表示、または本表示の描画に失敗した場合、`presentation`のあるproviderは既存カードと再試行ボタンに戻り、それ以外は元URLのリンクへ閉じる。失敗したproviderを自動では再試行しない。所有キーが変わる、CWを閉じて再展開する、再mountされる、または利用者が再試行ボタンを押すと、もう一度取得する。

`preferenceKey` を指定すると、既存のユーザー設定値を `context.preferenceValue` として
受け取れる。`presentation` は `automatic`（既定）、`manual`、`disabled` のどれかを
返す関数で、manualならユーザーが押すまで取得せず、disabledならproviderを呼ばない。
再試行はホスト側のボタンから行われる。`manualLabel` は手動表示ボタンの文言を指定する。
`disabled`では安全な元URLリンクを表示し、既存URLカードの取得も行わない。標準URLカードを残して展開操作を待つ場合は`manual`を使う。manualでは標準URLカードと展開ボタンを表示し、押された後にproviderを取得する。

### 貼り付け変換

投稿フォームへ貼り付けられたプレーンテキストに同期変換を登録できる。
登録IDはプラグイン内で一意にし、変換は同期的に文字列を返すこと。

```ts
host.postForm.registerPasteTransform('normalize-example', text => text.trim());
```

複数登録は名前空間付きIDの順に適用する。変換が例外を投げる、または文字列以外を
返した場合は、その変換前のテキストを保って貼り付けを続ける。`enabledPreferenceKey`
で既存のboolean設定値を指定でき、設定が明示的にfalseの場合は変換を飛ばす。
`notification`にはローカライズ済みメッセージを返す関数を渡せる。テキストが変わった
貼り付け時に関数を呼ぶため、現在の言語設定に合わせられる。関数が失敗しても貼り付けは続く。

現在providerを接続しているのは`MkNote` / `MkNoteDetailed`のURLだけで、チャット、
URLプレビューポップアップ、ページ本文などは対象外。`PreviewInput`の`file`は将来の
接続用に型だけを定義しており、現時点でfile入力を渡す画面は無い。

### 投稿フォームの指定

投稿フォームのフッターにボタンを足し、ノートごとの指定を入力させられる(#4199)。
値は`notes/create`の`pluginOptions.<プラグイン名>`としてそのまま送られ、バックエンドの
[`NoteDelivery`](#ノートの配送先を絞る)の`Prepare`が受け取る。登録はプラグインごとに1つで、
キーはプラグインの名前になる。

```ts
host.postForm.registerNoteOption({
	icon: 'ti ti-world-share',
	label: () => 'Delivery targets',
	component: TargetsEditor,
	isSet: value => value != null,
});
```

`component`はホストのダイアログの中に置かれ、`modelValue`を受け取って`update:modelValue`を
出す。未設定のときの`modelValue`は`null`。`isSet`が偽を返す値は送らず、ボタンも強調しない
(省略すると`null` / `undefined`以外を設定済みとみなし、`isSet`が例外を投げたときも設定済みに倒す)。
下書きと予約投稿は`pluginOptions`を受け取れないので、指定があるままメニューから下書きに
保存しようとしたときと、予約しようとしたときは、フォームが止めて知らせる。指定は投稿の後も
フォームに残り、メニューの「リセット」では消える。端末に残る書きかけの投稿には指定も残り、
開き直すと戻る。そのときに入っていないプラグインの指定は外し、外したことを知らせる。
設定の「公開範囲を記憶する」(`rememberNoteVisibility`) がオンなら、送信に成功した指定を端末に
覚え、公開範囲と同じく次に開くフォームの初期値にする (#4205)。初期値にするときは、今入っている
プラグインの、設定済みとみなす値だけを残す。外した値があれば、書きかけの投稿と同じく外したことを
知らせ、覚えた指定からも外す (知らせるのは一度だけ。#4202)。書きかけの投稿や削除して編集の元の
ノートで初期値を置き換えたフォームでは、覚えた指定から外すだけで知らせない。返信・引用・チャンネルのフォームにも
入るので、たとえば返信先のサーバーを含まない`include`の指定が残っていると、返信が相手に届かない。
状態は、ボタンの強調でしか示さない。

覚えた指定を使わないのは、呼び出し元が公開範囲を渡したとき (AiScriptのUIのフォームや共有のページで、
公開範囲を指定したとき) と、削除して編集のときだけ。AiScriptのフォームでも共有のページでも、
公開範囲を指定しなければ覚えた指定が入る。書きかけの投稿や下書きを復元したときは、その値
(下書きは空) で置き換える。メニューの「リセット」では、覚えた指定も消える。

覚えた指定から始まったフォームは、自分で指定を付けていなくても、下書きへの保存と予約投稿が
上と同じく止まる。指定を外す (またはリセットする) と保存・予約できる。

覚えるのは投稿フォームから送ったときだけで、フォームを開かない通常のリノートには指定を付けない
(公開範囲の記憶は、リノートにも使われる)。フォームのアカウントの切り替えで別のアカウントとして
投稿したときも覚えない。覚える先はログイン中のアカウントの記憶なので、別のアカウントで付けた
指定が、今のアカウントの初期値に入ってしまうため (公開範囲の記憶は、本家と同じく覚える)。

**値の形を変えるときは、古い形の値も受け付けるようにする。** 覚えた値は、初期値にするときに
「設定済みか」(`isSet`) だけを見て、今のプラグインが受け付けるかは確かめない。プラグインを更新して
値の形を変え、`Prepare`が古い形を`ErrBadNoteOption`で断ると、覚えた値が入ったフォームから投稿する
たびに`notes/create`が400になる。失敗した投稿では記憶を書き換えないので、利用者が指定を外すか
リセットするまで続く。古い形を受け付けられないなら、`isSet`で古い形を設定済みとみなさないように
すると、初期値から外れる (外したことは利用者に知らせる)。

**ボタンを出すのは、サーバーで有効なプラグインだけ** (#4202)。frontendはビルドに含めたプラグインを
全部起動するが、サーバーで無効にした (`enabled: false`) プラグインは`pluginOptions`を受け取らないので、
`/api/meta`の`noteDeliveryPlugins`に名前の無いプラグインの指定は、登録しても出さない。端末に残る
書きかけの投稿と覚えた指定にそのプラグインの指定があれば、入っていないプラグインと同じく外して知らせる。
`label`が例外を投げたときは、ボタンの説明とダイアログの題にプラグインの名前を出す。

`summary`を渡すと、値が設定されているあいだ、投稿フォームの引用の表示と同じ並びに1行を出す(#4405)。
押すと指定のダイアログを開き、横の外すボタンで値を消す。

`footer`を渡すと、指定のダイアログのクリアのボタンの横に、編集中の値の説明を2行まで出す (`\n`で改行し、超えた分は切る。値が変わるたびに呼び直す)。未設定の値 (`null`) でも呼ぶので、「何も絞らない」ことの説明にも使える。省略すると、値があるときだけ`summary`を出す。省略したときと、`null`か空文字を返したとき、
例外を投げたときは行を出さない(投稿は止めない)。

```ts
host.postForm.registerNoteOption({
	// ...
	summary: value => `Delivery limited to ${(value as { hosts: string[] }).hosts.length} servers`,
});
```

`registerNoteOption`は`PluginHost`の必須のメソッドとして足したので、テストなどで`PluginHost`を
手で組み立てているプラグインは、`postForm`に`registerNoteOption() {}`を足さないと`vue-tsc`が
落ちる。

### ノートのヘッダーのバッジ

ノートのヘッダーの、公開範囲とローカル限定のアイコンの隣に、バッジを出せる(#4405)。出る場所は、
タイムラインのノートのヘッダー、リノートのヘッダー、ノートの詳細のヘッダーとそのリノートのヘッダー。
登録はプラグインごとに1つで、並びはプラグインの名前の昇順。

```ts
host.note.registerHeaderBadge({ component: TargetsBadge });
```

`component`は`note`(`BadgeNote`)だけをpropとして受け取る。`BadgeNote`は
`{ id, userId, userHost, visibility, localOnly }`で、misskey-jsの`Note`はそのまま渡さない
(上流が形を変えても約束が変わらないようにするため)。ローカルのノートでは`userHost`が`null`になる。
出すものが無いノートでは空の要素を描けばよい。登録はノートを描いた後でもよく、描画済みのノートにも出る。
バッジが例外を投げても、ノートの描画は止まらない。

**ノートごとにAPIを呼ばないこと。** タイムラインには一度に多くのノートが並ぶので、IDをまとめて1回で
問い合わせ、結果を覚えておく。

`note`も`PluginHost`の必須のプロパティとして足したので、`PluginHost`を手で組み立てている
プラグインは`note: { registerHeaderBadge() {} }`を足さないと`vue-tsc`が落ちる。

### checked role policy

HTTP routeでは `plugin.CheckedRolePolicyRequest`、バックグラウンド処理では
`plugin.CheckedUserRolePolicyContext` に型アサーションして使う。指定したpolicy keyだけが
返り、認可に関わるroleやproviderの解決に失敗した場合はerrorになる。認可判断に使うときは
errorを許可扱いせず、fail closedにすること。

条件付きロール評価の入力取得に失敗したsnapshotは、DB読み出しの連続を抑えるため最大1秒だけnegative cacheされる（best-effort）。成功分を含むrole cache全体が1024件以上なら、新しいerror entryは保存しない。既存キーの更新は許可される。飽和時は読み直しが残る場合がある。checked resolverはcache hitでも元の入力エラーを返し、providerを実行しない。入力が回復すればcache expiry後に再試行し、`InvalidateUser` / `InvalidateRole`による明示的な無効化はすぐ反映される。部分入力から得たprovider出力はcacheされない。

```go
checked, ok := req.(plugin.CheckedRolePolicyRequest)
if !ok {
	return nil, plugin.Errorf(http.StatusServiceUnavailable, "role policy check unavailable")
}
policies, err := checked.CheckedRolePolicies("policyKeyUsedByThisRoute")
if err != nil {
	return nil, plugin.Errorf(http.StatusServiceUnavailable, "role policy check unavailable")
}
if policies["policyKeyUsedByThisRoute"] != true {
	return nil, plugin.Errorf(http.StatusForbidden, "not allowed")
}
```

## 他のインスタンスとやりとりする

同じプラグインを入れている **Elythia 同士**でだけ通信できる (#2537)。wire の形は
[peer プロトコル](../plugin-peer-protocol.md) にある。

```go
var Plugin = plugin.Definition{
    Name:       "demo",
    Version:    "1.0.0",
    APIVersion: plugin.APIVersion,
    Peered:     true,   // ← 宣言したものだけが使える

    // **登録は Peer の中で。** ロールに関係なく呼ばれる。
    Peer: func(ctx plugin.Context, peer plugin.Peer) error {
        // 相手から届いたとき。from は署名で確定したホスト。
        peer.Handle(func(c context.Context, from string, payload json.RawMessage) (any, error) {
            var req struct{ User string `json:"user"` }
            if err := json.Unmarshal(payload, &req); err != nil {
                return nil, err
            }
            return map[string]any{"score": lookup(req.User)}, nil
        })

        // Send の応答が返ってきたとき。
        peer.OnReply(func(c context.Context, from, id string, reply json.RawMessage) error {
            return save(from, reply)
        })
        return nil
    },

    Routes: func(ctx plugin.Context, r plugin.Router) error {
        r.POST("/ask", func(req plugin.Request) (any, error) {
            id, err := ctx.Peer().Send(req.Context(), "other.example", map[string]any{"user": "alice"})
            if err != nil {
                return nil, err
            }
            return map[string]any{"id": id}, nil
        })
        return nil
    },
}
```

**`Handle` と `OnReply` を `Routes` の中で登録しない (#2819)。** `Routes` は server
ロールでしか走らないのに、送信の POST は queue ロールで走る。ロールを分割した構成
(`MK_ONLY_SERVER` / `MK_ONLY_QUEUE`) では応答が届かなくなる。登録が無いロールでは
起動時に warn が出る。

**ActivityPub には出ない。** AP に載せると不具合の症状が他人のサーバー側に出るうえ、
一度公開した形は後から塞げないため、Elythia 専用の経路に閉じてある。相手が Misskey や
Mastodon でも影響しない代わりに、**相手も同じプラグインを持っていることが前提**になる。

Elythia が面倒を見るもの:

| | |
|---|---|
| 宛先 | ブロック / 連合の許可設定 / 停止 (`suspensionState`) / SSRF / 自分自身への送信を弾く。判定は AP の deliver と同じなので、運営者が相手を停止すれば peer も止まる。ホストは既定ポートを剥がした正規形で比べる (`example:443` は `example` へのブロック指定に当たる) |
| 送信元 | HTTP Signature で確定する。`from` は名乗りではない |
| 大きさ | 要求も応答も `Definition.PeerMaxBody` まで (既定 64 KiB) |
| 再送 | 数回まで自動で試す (`429` / 5xx / 接続エラーのみ。それ以外の 4xx は 1 回で止める)。**キューに載るので再起動をまたぐ** |
| 回数 | 受け口は毎秒 6 / バースト 60 で throttle する (超過は `429`)。**全 peered プラグインで 1 つの表を共有**し、IP 側の枠も同時に消える |
| 相手の確認 | nodeinfo に同じプラグインの宣言が無ければ送らない |

プラグインが面倒を見るもの:

- **payload の中身と値域**。相手は同じプラグインを持っているだけで、善良とは限らない。
  不正な payload は `fmt.Errorf("%w: user が空です", plugin.ErrBadPeerPayload)` のように
  `plugin.ErrBadPeerPayload` を包んで返す。payload が JSON として読めないときも
  `fmt.Errorf("%w: %w", plugin.ErrBadPeerPayload, err)` と包む。Elythia は `400` を返して
  Debug で記録し、送信側は再送しない。包まないエラー (解読エラーをそのまま返したものも
  含む) はこちらの障害として `500` + ERROR で記録し、送信側が再送する。HTTP ルートの
  `plugin.Errorf` (StatusError) を返しても同じく `500` になる
- **payload の版**。Elythia は中身を解釈しないので、形を変えたときの互換は自分で保つ
- **`OnReply` の冪等性**。キューに載るので、worker が途中で落ちれば同じ交換が
  積み直される。**複数回呼ばれうる**ので、加算や追記はそのままでは二重になる
- **取り直し**。`OnReply` は**届かないことがある** (相手が落ちている / 再送の上限)。
  「いつか必ず届く」ことは保証しない。期限を持って要求し直すこと

送信そのものは裏で走るので、相手の遅さはこちらに伝播しない。ただし `Send` が
**即座に返るとは限らない** — 相手の nodeinfo がキャッシュに無いと、その取得
(最大 10 秒) だけは呼び出し元で待つ。戻り値の id が `OnReply` に渡るので、要求と
応答を対応づけられる。

`OnReply` が呼ばれるのは**その POST の HTTP 応答**が返ったとき。別のリクエストで
返ってくるわけではないので、相手が `Send` を呼び返す必要は無い。status やエラーの
形など wire の詳細は[peer プロトコル](../plugin-peer-protocol.md)。

### 取り寄せた結果をキャッシュする

リモート利用者のプロフィールにプラグインの情報を出すなら、**非同期取り寄せ + TTL +
空振りの記憶 + 初回は空**という型が要る。`Send` は応答が返るまで待てず、失敗すると最大 105 秒かけて再送するので、描画に
そのままは使えない。

`plugin/peercache` がこの型を持っている。**キャッシュはプラグイン自身の schema に
置く**ので、プラグインを消せばデータも消える。

```go
cache, err := peercache.New(peercache.Options{
    Context: ctx,
    DB:      ctx.Storage().DB(),
    Request: func(key string) any { return map[string]string{"username": key} },
    // 省略すると DefaultTTL / DefaultNegativeTTL。
})
if err != nil {
    return nil, err
}

// 初回は nil。取り寄せは裏で走り、次の表示から出る。
profile, err := cache.Lookup(req.Context(), "other.example", "alice")
if err != nil {
    return nil, err
}
_ = profile
```

| | |
|---|---|
| テーブル | `Migrations(n)` が返す DDL を自分の migration に混ぜる。**消費する version は常に 1 つ**で、`peer_cache` / `peer_cache_pending` / `peer_cache_ask` が予約 |
| 読む | `Lookup(ctx, host, key)`。**初回は nil**、取り寄せは裏で走る。期限切れでも古いものは返る |
| 書く | `OnReply` から `Store(ctx, id, payload, found)`。`found` が false なら否定 TTL で覚える |
| 掃除 | cron から `Sweep(ctx)` |

**空振りを覚えるのが要点。** 覚えないと、そのプラグインを使っていない利用者の
プロフィールを開くたびに相手へ問い合わせることになる。相手のサーバーが
プラグインを持っていないと分かったときも、同じ否定 TTL で覚える (#4590)。相手が
後から入れたときに気付くのは、この長さに、本体が相手の宣言を覚えている時間
(1 つも宣言していない相手は 30 分、ほかのプラグインを宣言している相手は 6 時間) を
足した分まで遅れる。

応答が届く前に大勢が同じプロフィールを開いても、問い合わせは **1 分に 1 回**まで。
判定は 1 文の `INSERT ... ON CONFLICT ... WHERE ... RETURNING` で取るので、同時に
走っても勝つのは 1 つだけ。**取り寄せに失敗しても印は残る**ので、相手が落ちて
いる場合も繰り返し接続しない。

`plugintest` からは `h.Peer(def)` で登録し、`h.PeerSends()` で出た問い合わせを、
`h.DeliverPeerReply(host, id, ...)` で応答を試せる。

### リモート利用者を引くときは `AsUser` で

**踏みやすい。** 相手のホストを知るために `users/show` を呼ぶことになるが、
`Anonymous()` で呼ぶと `ugcVisibilityForVisitor` が `local` (既定) のインスタンス
では**リモート利用者が `NO_SUCH_USER` になる** (#2106 のゲート)。ホストが引けない
ので `Send` にも辿り着けず、「相互にプラグインを入れたのに永久に何も出ない」という
形で現れる。

```go
// 閲覧者として引く。匿名だとリモート利用者が見えない。
caller := ctx.API().Anonymous()
if req.UserID() != "" {
    caller = ctx.API().AsUser(req.UserID())
}
raw, err := caller.Call(req.Context(), "users/show", map[string]any{"userId": id})
if err != nil {
    return nil, err
}
return raw, nil
```

未ログインの閲覧者では引けないままだが、それは「未ログインにリモートの情報を
見せない」という運営者の設定どおりの挙動なので、**無理に権限を上げないこと**。

受信側 (`Handle` の中) で**自分のところの**利用者を引くのは匿名でよい。ゲートが
効くのはリモート利用者を引くときだけ。

### 相手が返した URL をそのまま使わない

画像などの URL を payload に載せる場合、受け取った側は**そのまま `<img>` に
渡さない**。本体の CSP は `img-src` を自オリジン中心に絞っている (#2892) ので表示できないうえ、閲覧者の
接続先が相手のサーバーになる。名前だけを取り出して自分のプロキシ経由に組み直し、
**想定した命名規則から外れていれば捨てる** (相手が渡した文字列をそのまま URL に
しない)。

`Peered` を立てると nodeinfo の `metadata.elythiaPlugins` にプラグイン名が出る (#3400 より前は `mkGoPlugins`)。宣言して
いないプラグインは名前も出ない (入れている拡張を全部晒さないため)。

`_` で始まるパスは Elythia の予約なので、プラグインからは登録できない (受け口を奪えない
ようにするため)。

### テストする

`plugintest` から両方向を叩ける。**実際には送らない**ので、テストが外に出ない。

```go
h := plugintest.New(t).WithPeers("other.example")
h.Peer(def)          // Handle / OnReply の登録 (本番はロールに関係なく呼ばれる)
routes := h.Routes(def)

// 送信側: Send した内容を検査する
_, err := routes.Call(t, "POST /ask", plugintest.Request{UserID: "u1", Body: `{}`})
require.NoError(t, err)
sends := h.PeerSends()
require.Len(t, sends, 1)
assert.Equal(t, "other.example", sends[0].Host)

// 受信側: 相手から届いたことにする
_, err = h.DeliverPeer("other.example", map[string]any{"user": "alice"})
require.NoError(t, err)

// 応答が返ってきたことにする
err = h.DeliverPeerReply("other.example", sends[0].ID, map[string]any{"score": 1})
```

`WithPeers` に無いホストへの `Send` は本番と同じくエラーになる。宣言を忘れたテストが、
本番では通らない経路を試していることに気付ける。

## MFM を読む

ノートの本文などの MFM を構文木にしたいときは、本体と同じ解析器 `github.com/elythia-network/mfm` (MIT、#3514) をプラグインの `go.mod` へ `go get` で足して、直接 import する。本体の `internal/` は import できないが、この解析器は独立したモジュールなので使える。`mfm.Parse` / `mfm.ParseSimple` が mfm-js と同じ形の構文木を返し、`mfm.CollectHashtags` / `mfm.CollectEmojiCodes` / `mfm.ExtractCustomEmojis` で、ハッシュタグ・カスタム絵文字を取り出せる。

- **信頼できない入力は、長さを切ってから渡す。** 解析器のメモ表の上限は 16MiB と入力長の 64 倍の大きい方なので、長い入力ほど多く確保する。本体はリモートの本文からハッシュタグを拾うとき、断片ごとに先頭 256KiB だけを解析している (そのため、それより長い本文では本体の抽出結果と一致しない)

- **本体は、ローカルの利用者の文で直後に半角英数字が続くカスタム絵文字 (`:blob:abc`) を、登録済みの名前なら絵文字として読む** (#4604)。上の関数は `mfm-js` と同じく文字として読むので、本体が保存した `note.emojis` と違うことがある。揃えたいときは、`mfm.Parser{HasEmoji: f}` に、名前の絵文字があるかを答える関数を渡し、そのメソッド (`Parse` / `ParseSimple` / `CollectHashtags` / `CollectEmojiCodes`) で読む。`mfm.ExtractCustomEmojis` には、その `Parse` / `ParseSimple` の結果を渡す
- **このモジュールは「公開面の一覧」に入らない。** 版は Elythia-Network/mfm のリリースで決まり、`plugin` パッケージの互換の約束の外にある
- ビルドで使われる版は、本体の `go.mod` と同じか新しい版になる (Go の版の選び方による)。本体と同じ木を得たいなら、本体の `go.mod` と同じ版を書く
- 連合向けの HTML への変換 (`ToHTML`) と、HTML から MFM への変換 (`FromHTML`) は本体の `internal/activitypub/mfm` にあり、プラグインからは使えない

## テスト

`plugin/plugintest` でルートとジョブを直接叩ける。

```go
h := plugintest.New(t).
	WithDB(db).
	WithConfig(map[string]any{"maxLength": 50}).
	WithAPI(&stubAPI{}).
	Routes(Plugin)

res, err := h.Call(t, "POST /me/set", plugintest.Request{UserID: "u1", Body: `{"text":"x"}`})
require.NoError(t, err)
require.NotNil(t, res)
```

```go
jobs := plugintest.New(t).WithDB(db).Jobs(Plugin)
require.NoError(t, jobs.Run(t, "prune", ""))
```

**DB はフェイクにしない。** SQL の挙動を模した偽物は本物とずれ、通ったのに本番で落ちるテストになる。`plugintest` も migration の適用は Elythia 本体と同じ実装を使っている。

秘密の値は `WithSecrets` で入れておく。置き場所はメモリだが、暗号化と検査 (名前の規則・値の長さ) は本番と同じ実装を通る。

```go
h := plugintest.New(t).WithName("mybot").WithSecrets(map[string]string{"apiKey": "test-key"})
res, err := h.Routes(Plugin).Call(t, "POST /connect", plugintest.Request{Administrator: true})
require.NoError(t, err)
require.NotNil(t, res)

// プラグインが Set したものを確かめる
token, ok := h.Secret("oauthToken")
require.True(t, ok)
assert.NotEmpty(t, token)

// pluginSecretKey の無いインスタンスでも、止まらずに案内を返せるか
noKey := plugintest.New(t).WithName("mybot").WithoutSecretKey()
_, err = noKey.Routes(Plugin).Call(t, "POST /connect", plugintest.Request{Administrator: true})
require.NoError(t, err)
```

通知の handler (#3469) は `Notifications` で登録させ、`Notify` で届ける。宛先は本番と同じく確かめる — このプラグインが管理するアカウント (`ctx.Accounts().Create` で作ったか、`SeedAccount("<プラグイン名>", ...)` で置いたもの) でないとテストが落ちる。`ID` を省くと連番が入る。同じ `ID` で 2 回呼ぶと、再試行で同じ通知がもう一度届いた場合を試せる。

```go
h := plugintest.New(t).WithName("mybot").WithAPI(&stubAPI{})
h.Notifications(Plugin)
acc := h.SeedAccount("mybot", "mybot")
n := plugin.Notification{ID: "n1", Type: plugin.NotificationMention, AccountID: acc.ID, UserID: "u1", NoteID: "note1", NoteVisibility: "public"}
require.NoError(t, h.Notify(n))
require.NoError(t, h.Notify(n)) // 2 回目は返事を二重にしないこと
```

通報のイベントの handler (#3182) は `AbuseReports` で登録させ、`ReportAbuse` で届ける。`Type` と `ReportID` は必須 (本番では必ず入る)。`ID` を省くと連番が入る。同じ `ID` で 2 回呼ぶと、再試行で同じイベントがもう一度届いた場合を試せる。

```go
h := plugintest.New(t).WithName("triage").WithAPI(&stubAPI{})
h.AbuseReports(Plugin)
ev := plugin.AbuseReportEvent{ID: "e1", Type: plugin.AbuseReportCreated, ReportID: "r1", TargetUserID: "u2", ReporterID: "u1"}
require.NoError(t, h.ReportAbuse(ev))
require.NoError(t, h.ReportAbuse(ev)) // 2 回目は二重に処理しないこと
```

## 公開面の一覧

以下が「壊さないと約束する範囲」のすべて。`plugin` パッケージの分は**手で書いているが、`internal/entitycompat/testdata/golden_plugin_surface.txt` の `plugin:` 行と突き合わせる gate が CI で回る** (`TestPluginDoc_*`)。見るのは識別子の有無・宣言の有無・interface の method の署名・トップレベル func / const の行・struct のフィールドの型。**`type X func(...)` の署名だけは対象外** — golden が `type Handler func` としか出さず、照合する相手が無いため。

`plugin/plugintest` の分はこの一覧に入れていない (テストの書き方は[テスト](#テスト)の節)。

**gate が照合するのは `plugin` パッケージの分だけ。** `plugin/peercache` と
`plugin/plugintest` は golden (`TestPluginSurfaceDrift`) の対象ではあるが、doc との
突き合わせは行われない — この 2 つは **golden の diff をレビューで見ること**。

### Go (`github.com/elythia-network/elythia/plugin/peercache`)

```
const DefaultTTL
const DefaultNegativeTTL

type Options struct
  Context plugin.Context
  DB *sql.DB
  Request func(key string) any
  TTL time.Duration
  NegativeTTL time.Duration

type Cache struct

func New(Options) (*Cache, error)
func Migrations(int) []plugin.Migration
func (*Cache) Lookup(context.Context, string, string) (json.RawMessage, error)
func (*Cache) Store(context.Context, string, any, bool) error
func (*Cache) Sweep(context.Context) error
```

### Go (`github.com/elythia-network/elythia/plugin/imagedecode`)

取得した画像を本体と同じ上限でデコードする。**`plugin` 本体とは別パッケージ**
なので、使うプラグインだけが画像ライブラリの依存を持つ (`plugin/peercache` が
`pgx` を持つのと同じ切り方)。

```
func MaxImagePixels() int64
func DecodeImage([]byte) (image.Image, error)
func DecodeImageWithPixelCap([]byte, int64) (image.Image, error)
```

### Go (`github.com/elythia-network/elythia/plugin`)

```
const APIVersion

type Definition struct
  Name       string
  Version    string
  APIVersion int
  Peered     bool
  PeerMaxBody int64
  Peer       func(Context, Peer) error
  Migrations []Migration
  Routes     func(Context, Router) error
  Jobs       func(Context, Jobs) error
  Notifications func(Context, Notifications) error
  AbuseReports func(Context, AbuseReports) error
  EffectivePolicies func(Context, EffectivePolicyInvalidator) (EffectivePolicyRegistration, error)
  Secrets    []SecretSpec
  NoteDelivery func(Context) (NoteDeliveryRegistration, error)
  Browser    BrowserAllowances

func (Definition) Validate() error

type BrowserAllowances struct
  ConnectAnyHTTPS bool
  WebAssembly     bool
  Microphone      bool

type NoteDeliveryRegistration struct
  Prepare     func(ctx context.Context, req NoteDeliveryPrepareRequest) error
  Targets     func(ctx context.Context, ids []string) (map[string]DeliveryTargets, error)
  ForgetNotes func(ctx context.Context, ids []string) error
  ForgetUser  func(ctx context.Context, userID string) error

type NoteDeliveryPrepareRequest struct
  NoteID string
  UserID string
  Option json.RawMessage

type DeliveryTargetsMode string

const DeliveryTargetsInclude
const DeliveryTargetsExclude

type DeliveryTargets struct
  Mode  DeliveryTargetsMode
  Hosts []string

func (DeliveryTargets) Allows(string) bool

var ErrBadNoteOption error

type SecretSpec struct
  Name        string
  Description string

type Secrets interface
  Get(context.Context, string) (string, error)
  Set(context.Context, string, string) error
  Delete(context.Context, string) error

var ErrSecretNotSet error
var ErrSecretsUnavailable error
var ErrSecretUnreadable error

type ActiveRoleAssignment struct
  RoleID string
  AssignmentID string

type EffectivePolicyRequest struct
  UserID string
  RoleIDs []string
  ActiveAssignments []ActiveRoleAssignment

type EffectivePolicyContribution struct
  Key string
  Priority int
  UseDefault bool
  Value any
  Order int
  ReplaceRoleID string

type EffectivePolicyResolver func(context.Context, EffectivePolicyRequest) ([]EffectivePolicyContribution, error)

type EffectivePolicyRegistration struct
  Keys []string
  Resolve EffectivePolicyResolver

func (EffectivePolicyRegistration) Validate() error

type EffectivePolicyInvalidator interface
  InvalidateUser(context.Context, string) error
  InvalidateRole(context.Context, string) error

type Context interface
  Name() string
  Logger() *slog.Logger
  API() API
  Storage() Storage
  Config() Config
  Accounts() Accounts
  Secrets() Secrets
  Peer() Peer
  Queue() Queue
  HTTP() *http.Client
  Go(func())
  GoContext(func(context.Context))

type CheckedUserRolePolicyContext interface
  Context
  CheckedUserRolePolicies(string, ...string) (map[string]any, error)

type Peer interface
  Send(context.Context, string, any) (string, error)
  Handle(PeerHandler)
  OnReply(PeerReplyHandler)
  Has(context.Context, string) (bool, error)

type PeerHandler func(context.Context, string, json.RawMessage) (any, error)
type PeerReplyHandler func(context.Context, string, string, json.RawMessage) error
var ErrBadPeerPayload error

type Queue interface
  Enqueue(context.Context, string, any, ...EnqueueOption) error

type EnqueueOptions struct
  Delay time.Duration
  MaxAttempts int
  DedupTTL time.Duration

type EnqueueOption func(*EnqueueOptions)

func WithDelay(time.Duration) EnqueueOption
func WithMaxAttempts(int) EnqueueOption
func WithDedup(time.Duration) EnqueueOption

type Router interface
  GET(string, Handler)
  POST(string, Handler)

type Request interface
  Context() context.Context
  Bind(any) error
  BindStrict(any) error
  Param(string) string
  Query(string) string
  UserID() string
  IsModerator() bool
  IsAdministrator() bool

func BindStrict(Request, any) error

type CheckedRolePolicyRequest interface
  Request
  CheckedRolePolicies(...string) (map[string]any, error)

type InternalCallerRequest interface
  Request
  InternalCaller() (string, bool)

func InternalCaller(Request) (string, bool)

type Storage interface
  DB() *sql.DB
  Migrate(context.Context, []Migration) error

type API interface
  Anonymous() Caller
  AsUser(string) Caller

type Caller interface
  Call(context.Context, string, any) (json.RawMessage, error)

type Accounts interface
  Create(context.Context, string) (Account, error)
  List(context.Context) ([]Account, error)
  UpdateProfile(context.Context, string, ProfileUpdate) error
  Delete(context.Context, string) error

type Account struct { ID string; Username string }
type ProfileUpdate struct { Name *string; Description *string; Avatar *Image; Banner *Image }
type Image struct { Data []byte; Filename string }

var ErrAccountNotFound
var ErrInvalidUsername
var ErrUsernameUnavailable
var ErrAccountSuspended

type Jobs interface
  Handle(string, JobHandler)
  Schedule(string, string, any)

var ErrNoRetry error
func NoRetry(error) error

type Config interface
  Unmarshal(any) error

type Notifications interface
  Handle(NotificationHandler)

type NotificationHandler func(context.Context, Notification) error

type NotificationType string

const NotificationMention
const NotificationReply
const NotificationQuote
const NotificationFollow
const NotificationFollowRequest
const NotificationReaction
const NotificationChatMessage
const NotificationReversiInvited
const NotificationReversiGame

const ReversiGameReadyStates
const ReversiGameSettings
const ReversiGameStarted
const ReversiGameLog
const ReversiGameEnded
const ReversiGameCanceled

type Notification struct
  ID            string
  Type          NotificationType
  AccountID     string
  UserID        string
  NoteID        string
  Reaction      string
  NoteVisibility string
  ChatMessageID string
  GameID        string
  GameEvent     string
  CreatedAt     time.Time

type AbuseReports interface
  Handle(AbuseReportHandler)

type AbuseReportHandler func(context.Context, AbuseReportEvent) error

type AbuseReportEventType string

const AbuseReportCreated
const AbuseReportResolved

type AbuseReportEvent struct
  ID           string
  Type         AbuseReportEventType
  ReportID     string
  TargetUserID string
  ReporterID   string
  Remote       bool
  ResolvedAs   string
  ResolvedBy   string
  CreatedAt    time.Time

type Handler func(Request) (any, error)
type JobHandler func(context.Context, json.RawMessage) error
type Migration struct { Version int; SQL string }
type Blob struct { ContentType string; Body []byte; CacheControl string; WriteTimeout time.Duration }
type StatusError struct { Status int; Message string }
type APIError struct { Endpoint string; Status int; Body json.RawMessage }

func (*StatusError) Error() string
func (*APIError) Error() string

func Errorf(int, string, ...any) *StatusError
func ExtractStatusError(error) (*StatusError, string)
func NewCodedStatusError(int, string, string) error
func ErrNotFound(string, ...any) *StatusError
func Register(Definition)
func Registered() []Definition
```

### TypeScript (`@/plugin-api.js`)

```
definePlugin(def)
host.name / host.me
definePlugin({ name, pages?, setup })
host.slot(name, renderer)
host.preview.register(provider)
host.api<T>(endpoint, params, { signal? })
host.fetch(path, options?)
host.openMedia(items, initialId?)
host.navigate(path)
host.shouldHideSensitiveMedia(isSensitive)
host.canRevealSensitiveMedia(isSensitive)
host.postForm.registerPasteTransform(id, transform, options?)
host.postForm.registerNoteOption(option)
host.note.registerHeaderBadge(badge)

PluginPage: { path, component, navTitle?, navIcon?, admin? }

型: SlotName / SlotUser / SlotAbuseReport / SlotContext / SlotMount / SlotComponent / SlotRenderer
    PluginPage / PageRegistration / PluginUser / PreviewInput / PreviewContext
    PreviewPresentation / PreviewProvider / PreviewRegistration
    PasteTextTransform / PasteTextTransformOptions / PluginMediaItem
    NoteOptionDefinition / NoteHeaderBadgeDefinition / BadgeNote
関数: getUsers(ids)
再公開: MkInput / MkButton / MkFolder / MkLoading
        MkSelect / MkSwitch / MkRadios / MkAvatar / MkUserName / MkTime / PageWithHeader
        MkA / MkUrl
        useMkSelect / definePage
        MkPluginSecrets (秘密の値の入力欄。props: plugin)
        MkSensitiveMedia (センシティブなメディアを隠す枠。props: isSensitive / type / size / controls)
```

## やってはいけないこと

| | 理由 |
|---|---|
| ActivityPub に関わるものを触る | 公開していない。不具合の症状が他人のサーバー側に出て、自分では気づけない |
| Elythia 本体のテーブルを読む | 可視性判定を迂回する。非公開ノートが混ざる |
| `plugin-api.ts` に無いコンポーネントを import する | upstream のリファクタで黙って壊れる |
| 取得元の `Content-Type` をそのまま `Blob` に流す | 本体が allowlist で矯正するので XSS にはならないが、画像のつもりが `application/octet-stream` になってダウンロードになる |
| 素の `go` で goroutine を起動する | panic でプロセスごと落ちる。`ctx.Go()` を使う |
| 管理用の API を `IsModerator()` で守らない | 画面を隠しても API は誰でも叩ける |
| `ctx.Secrets()` で読んだ値を応答やログに出す | 値は書き込み専用という約束をプラグインが破ることになる |
| API キーを自分の storage に平文で置く | DB のバックアップと一緒に漏れる。`ctx.Secrets()` を使う |

## 公開と互換性

`plugin/` は semver に従う。破壊的変更では `APIVersion` が上がり、合わないプラグインは**ビルド時にエラーになる**（黙って動かない状態にはならない）。

**interface への method の追加は `APIVersion` を上げない。** `plugin.Context` などは本体が実装してプラグインへ渡すもので、プラグインが呼ぶ側である限り追加で壊れることは無い。ただし**プラグインが自分で実装している場合 (テスト用のフェイクなど) は、method が足りずにコンパイルできなくなる** (例: #3468 で `Context.Accounts()` を足した)。**`Definition` への項目の追加 (例: #3469 の `Notifications`) も上げない** — 宣言しないプラグインには何も変わらない。フェイクを自分で書かず、`plugin/plugintest` の `Harness.Context()` を使うこと。こちらは本体と同じ版で追従する。

詳細は[互換性ポリシー](compatibility.md)を参照。
