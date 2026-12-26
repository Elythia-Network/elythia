# 中継Worker(#4304)

Cloudflare Workersで動かす、外向きの要求の中継です。Elythiaの`proxies`に`workers`と書くと、HTTPプロキシと並ぶ経路の1つになります。HTTPプロキシが止まっても、既定では配送をこの中継で送れます。設定のキーは[docs/configuration.md](../../docs/configuration.md)の`workersRelay`の行にあります。

依存は持ちません。`src/index.ts`がWorkerの本体で、テストは`node --test`(Node 22.18以上)で流します。

```bash
make workers-relay-test
```

## 置き方

1. `wrangler.toml`の`name`を、推測できないものに変える(例: `elythia-relay-`の後に`openssl rand -hex 8`の出力)。WorkerのURLは公開しない。知られると、1日の件数を他人の要求に使われることがある
   - より確実にするなら、自分のゾーンのカスタムドメインに置いて`workers_dev = false`にし、WAFのルールで自分のサーバーの出口のIP(`viaProxy: true`ならプロキシのIP。IPv6で出るならその範囲も)以外を断る。ドメインは`wrangler.toml`に`routes = [{ pattern = "<ドメイン>", custom_domain = true }]`と書いて割り当て、手順4と5のURLはそのドメインに読み替える。手順4の確認は、許可したIPから流す
   - 置いた後で`name`を変えると、別のWorkerになる。シークレットを入れ直し、Elythiaの設定の`endpoint`を書き換え、古いWorkerを消す
2. Cloudflareにログインする。ブラウザの無いサーバーでは`npx wrangler login`がブラウザを開けずに止まるので、ダッシュボードの「My Profile → API Tokens」でテンプレート「Edit Cloudflare Workers」のトークンを作り、環境変数で渡す。アカウントが複数あるときは、同じように`CLOUDFLARE_ACCOUNT_ID`も渡す

   ```bash
   printf 'token: '; read -rs CLOUDFLARE_API_TOKEN && export CLOUDFLARE_API_TOKEN; echo
   ```

3. Workerを置いてから、シークレットを入れる。Workerが無いうちに`secret put`を流すと止まる(対話で作るかを尋ねる版もある)。シークレットを入れる前のWorkerは、どの要求も401で断るので、間が空いても危なくない

   ```bash
   cd tools/workers-relay
   mkdir -p node_modules
   npx wrangler deploy
   S=$(openssl rand -hex 32)
   printf %s "$S" | npx wrangler secret put RELAY_SECRET
   ```

   - `node_modules`を作るのは、wranglerが上の階層の`node_modules`にキャッシュを書こうとするため。リポジトリ直下の`node_modules`が書けない(別のユーザーが作った)と、権限のエラーで止まる。`node_modules/`と`.wrangler/`はgitignore済み
   - シークレットは手で打たず、作った値を`printf`でそのまま渡す。手で写すと、打ち間違いや余計な文字が入りやすい
   - `$S`は、Elythiaの設定に書くまで同じシェルに残しておく。Cloudflareからは読み戻せないので、失ったら手順3の`S=`からやり直す

4. Workerが動いているかを確かめる。URLは`wrangler deploy`が出したもの(`https://<name>.<workers.devのサブドメイン>.workers.dev`)を使う。何も出なければ`$S`が空になっている。`{"version":"1"}`と`200`が出れば、シークレットも合っている。`401`ならシークレットが違うか、`secret put`がまだ反映されていない(少し待って流し直す)。シークレットはcurlの引数に載せず、標準入力から渡す

   ```bash
   URL='https://<name>.<workers.devのサブドメイン>.workers.dev'   # wrangler deployが出したURLに書き換える
   [ -n "$S" ] && printf 'X-Elythia-Relay-Auth: %s\n' "$S" | curl -sS -H @- -w ' %{http_code}\n' "$URL/health"
   ```

5. Elythiaの設定に書いて再起動する。`secrets`には`$S`と同じ値を書く(`printf '%s\n' "$S"`で表示して写し、写したら`clear`で画面を消す。tmuxやscreenのスクロールバックには残るので、その中で流すときは履歴も消す)。書き終えたら、`unset S CLOUDFLARE_API_TOKEN`で消す

   ```yaml
   proxies:
     - http://proxy-a.example:3128
     - workers
   workersRelay:
     endpoint: https://<name>.<workers.devのサブドメイン>.workers.dev
     secrets:
       - <RELAY_SECRETと同じ値>
   ```

   取得(`fetch`)にも使うときは、`purposes: [deliver, fetch]`を足す。用途ごとに中継を先に使うかは`preferFor`で選ぶ(#4413)。たとえば上の設定の`workersRelay`に`purposes: [deliver, fetch]`と`preferFor: [deliver]`を足すと、配送は中継が先、取得はプロキシが先で中継が予備になる

無料プランの上限は1日10万リクエストで、UTCの0時に戻ります。Elythiaは自分で数え、`dailyLimit`(既定は90,000)を超えたら0時まで使いません。上限を超えたWorkerには、Cloudflareが要求を届けません(Error 1027)。Elythiaはこれを見分けて次の経路へ回します。止めたときの警告には、Elythiaが数えた件数(`sent`)も出ます。数え損ねの警告が出ていないのに上限よりずっと少なければ、同じCloudflareアカウントの別のWorkerか、Elythia以外からの要求で使われています。

### シークレットの入れ替え

止めずに入れ替えるには、次の順で行います。`secret put`は1回ごとに反映されるので、古い値を先に`RELAY_SECRET_PREVIOUS`へ入れておきます。逆の順にすると、2回の`put`の間はWorkerが新しい値しか受け付けず、古い値しか持たないElythiaは断られて中継を30秒止めます。

1. `tools/workers-relay`で、置き方の手順2のとおりログインしてから、Workerの`RELAY_SECRET_PREVIOUS`に今の値(Elythiaの`workersRelay.secrets`にある値)を入れる。Cloudflareからは読み戻せないので、Elythiaの設定から写す

   ```bash
   printf 'old: '; read -rs OLD; echo
   printf %s "$OLD" | npx wrangler secret put RELAY_SECRET_PREVIOUS; unset OLD
   ```

2. Workerの`RELAY_SECRET`に新しい値を入れる。値の作り方と入れ方は、置き方の手順3の`S=`と`printf`の2行と同じ
3. Elythiaの`workersRelay.secrets`を新しい値にして再起動する。値の写し方と消し方は、置き方の手順5と同じ
4. Workerの`RELAY_SECRET_PREVIOUS`を消す(`npx wrangler secret delete RELAY_SECRET_PREVIOUS`)

Elythiaの`secrets`に新旧の2つを書いておくと、2と3はどちらを先にしても止まりません。Elythiaは断られたほうと違うシークレットで送り直し、以後はそちらを使います。

## 取り決め

要求は`GET /relay`か`POST /relay`で、1件を中継します。

| ヘッダー | 中身 |
|---|---|
| `X-Elythia-Relay-Auth` | 共有シークレット |
| `X-Elythia-Relay-URL` | 宛先のURL。httpsで、名前で書いたものだけ(IPアドレスと`localhost`は断る) |
| `X-Elythia-Relay-Accept` | 宛先へ送る`Accept`。Worker自身への`Accept`は、Cloudflareのエラーを受けるため`application/problem+json`にする |

Workerは宛先のURLを`new URL()`で読むので、WHATWGのURLの形に直して送ります(大文字のホスト、`:443`、`/../`、`%2e`、クエリの`'`など)。直ると署名した`host`と`(request-target)`が実際の要求とずれるので、Elythiaは、署名した要求のうち、直すと変わるURLのものは中継へ渡さず、次の経路で送ります(#4578)。署名の無い要求は、直しても同じものを指すので渡します。

宛先へ送るヘッダーは、`accept-language`・`content-type`・`date`・`digest`・`if-modified-since`・`if-none-match`・`range`・`signature`・`user-agent`だけです。`Host`は宛先のURLから決まります。署名(HTTP Signatures)に入れるヘッダーは書き換えません。リダイレクトは追わず、3xxをそのまま返します。POSTのbodyは`Content-Length`が要り、`MAX_BODY_BYTES`(既定は4 MiB)を超えると断ります。宛先を待つのは`TIMEOUT_MS`(既定は15秒)までで、bodyの読み出しもこの時間で打ち切ります。そのため、Elythiaの`workersRelay.purposes`には配送(`deliver`)とAPの取得(`fetch`)だけを書けます。

応答は次のどれかです。

| 応答 | 意味 | Elythiaの扱い |
|---|---|---|
| `X-Elythia-Relay: ok`付き | 宛先の応答。bodyはストリームのまま返す。宛先が付けた`X-Elythia-Relay*`は消す | そのまま使う |
| `X-Elythia-Relay-Error: auth`(401) | シークレットが違う | もう1つのシークレットで送り直す。無ければ中継を30秒止め、次の経路へ |
| `X-Elythia-Relay-Error: protocol`(404・405) | パスかメソッドが取り決めに合わない(Elythiaの`endpoint`にパスを付けた、Workerの版が違う) | 中継を30秒止め、次の経路へ |
| `X-Elythia-Relay-Error: input`(4xx) | その要求を断った(宛先の形、bodyの大きさ)。宛先へ送っていない | 次の経路へ。中継は止めない(要求ごとの理由なので) |
| `X-Elythia-Relay-Error: unreachable`(502) | 宛先へつながらなかった(Cloudflareが`cf-error-type`を付けて返す521・522・523・525・526・530) | 次の経路へ。中継は止めない |
| `X-Elythia-Relay-Error: unknown`(502) | `fetch`の例外(接続が切れた、時間切れなど)か、宛先の応答を組み立て直せなかった。届いたか分からない | 送り直さない。中継は止めない |
| 目印なし | Cloudflareの基盤の応答。Workerが動かなかったか、例外で止まった | `error_code`が1027(1日の上限)なら次の経路へ回し、UTCの0時まで使わない。それ以外は送り直さず、中継を30秒止める |

`GET /health`は、認証の後に`{"version":"1"}`を返します。

Workerが出すログには、宛先のホスト、ステータス、所要時間、失敗の種類だけを書きます。body、署名、シークレットは書きません。ログは`npx wrangler tail`で見られます。Workers Logs(`wrangler.toml`の`observability`)は既定で切ってあります。有効にすると、要求のヘッダー(シークレットと署名を含む)が記録されるかもしれません。

## 確かめたこと

- この中継を通した配送を、Misskeyの相手が署名の検証で受け付ける。2026-12-01に、中継を先にした`proxies`で投稿を配送し、本家Misskey(3つ)・CherryPick・Cheripiaのサーバーに、そのノートが保存されたことを確かめた(Misskeyは署名の検証が通ってから保存する)。その間、Redisの当日の件数(`workersRelay:count:<日付>`。前に`redis.prefix`が付く)は配送の数だけ増え、中継を止めたという警告は出なかった。プロキシはその間も動いていたが、先に並べた中継で送れた要求はプロキシへ回らない

## 確かめていないこと

次の2つは、その状況が起きるまで分かりません。

- 宛先へつながらなかったときに、subrequestの応答にも`cf-error-type`が付くか。付かなければ、その失敗は`unreachable`にならず宛先の応答として返り、送り直されない(安全な側に倒れる)
- 1日の上限を超えたときの応答が、`error_code: 1027`のJSONになるか
