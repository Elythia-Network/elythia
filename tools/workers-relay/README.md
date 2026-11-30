# 中継Worker(#4304)

Cloudflare Workersで動かす、外向きの要求の中継です。Elythiaの`proxies`に`workers`と書くと、HTTPプロキシと並ぶ経路の1つになります。HTTPプロキシが止まっても、既定では配送をこの中継で送れます。設定のキーは[docs/configuration.md](../../docs/configuration.md)の`workersRelay`の行にあります。

依存は持ちません。`src/index.ts`がWorkerの本体で、テストは`node --test`(Node 22.18以上)で流します。

```bash
make workers-relay-test
```

## 置き方

1. `wrangler.toml`の`name`を自分のものに変える
2. シークレットを入れる。Elythiaの`workersRelay.secrets`と同じ値にする

   ```bash
   cd tools/workers-relay
   npx wrangler secret put RELAY_SECRET
   npx wrangler deploy
   ```

3. Elythiaの設定に書いて再起動する

   ```yaml
   proxies:
     - http://proxy-a.example:3128
     - workers
   workersRelay:
     endpoint: https://elythia-relay.<アカウント>.workers.dev
     secrets:
       - <RELAY_SECRETと同じ値>
   ```

4. 動いているかを確かめる。版が返れば、シークレットも合っている

   ```bash
   curl -H 'X-Elythia-Relay-Auth: <シークレット>' https://elythia-relay.<アカウント>.workers.dev/health
   ```

無料プランの上限は1日10万リクエストで、UTCの0時に戻ります。Elythiaは自分で数え、`dailyLimit`(既定は90,000)を超えたら0時まで使いません。上限を超えたWorkerには、Cloudflareが要求を届けません(Error 1027)。Elythiaはこれを見分けて次の経路へ回します。

### シークレットの入れ替え

止めずに入れ替えるには、次の順で行います。

1. Workerに新しい値を`RELAY_SECRET`として入れ、古い値を`RELAY_SECRET_PREVIOUS`に移す
2. Elythiaの`workersRelay.secrets`を新しい値にして再起動する
3. Workerの`RELAY_SECRET_PREVIOUS`を消す

Elythiaの`secrets`に新旧の2つを書いておくと、1と2はどちらを先にしても止まりません。Elythiaは断られたほうと違うシークレットで送り直し、以後はそちらを使います。

## 取り決め

要求は`GET /relay`か`POST /relay`で、1件を中継します。

| ヘッダー | 中身 |
|---|---|
| `X-Elythia-Relay-Auth` | 共有シークレット |
| `X-Elythia-Relay-URL` | 宛先のURL。httpsで、名前で書いたものだけ(IPアドレスと`localhost`は断る) |
| `X-Elythia-Relay-Accept` | 宛先へ送る`Accept`。Worker自身への`Accept`は、Cloudflareのエラーを受けるため`application/problem+json`にする |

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

## 確かめていないこと

次の3つは、Cloudflareに置いて測るまで分かりません。

- 宛先へつながらなかったときに、subrequestの応答にも`cf-error-type`が付くか。付かなければ、その失敗は`unreachable`にならず宛先の応答として返り、送り直されない(安全な側に倒れる)
- 1日の上限を超えたときの応答が、`error_code: 1027`のJSONになるか
- この中継を通した配送を、Misskeyの相手が署名の検証で受け付けるか
