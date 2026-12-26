# デプロイ

## PostgreSQL 16 → 18 への移行 (既存環境)

compose群とCIはPostgreSQL 18に統一した(#2513)。**既存の16のdata volumeは、imageを上げるだけでは開けない。** メジャーバージョンを上げるには、古いサーバーから取ったdumpを新しいサーバーへ戻す(または`pg_upgrade`する)必要があり、そのまま起動すると`database files are incompatible`でcrash loopになる。

さらに`postgres:18`のimageは**data layoutが変わった**(既定のPGDATAが`/var/lib/postgresql/18/docker`、`VOLUME`の宣言が親の`/var/lib/postgresql`)。compose群のマウント先はこれに合わせて`/var/lib/postgresql`に変えてある。旧パス(`/var/lib/postgresql/data`)のままimageだけ上げると、**新規デプロイでは匿名volumeの側にinitdbされ、`down`で全データが静かに消える**。自前のcomposeを使っているなら、マウント先を確かめること。

この手順は、`elythia backup take`で取ったバックアップ([DBのバックアップ](backup.md))と`elythia backup restore`([バックアップから戻す](#バックアップから戻す-restore))を使う。18より後の版へ上げるときも、版の数字を読み替えれば同じ手順になる。

- **上げる前に、新しい版で戻せることを確かめる。** バックアップ用のimageは`postgres:18-alpine`を元にしているので、`backup verify`([確かめる](backup.md#確かめる)、#3459)は18の`initdb`で立てた使い捨てのサーバーへ戻して確かめる
- **古いvolumeは消さない。** 新しい版のサーバーは新しいvolumeで立てるので、composeを古い版に戻せば元に戻る
- バックアップ用のimageの`pg_dump`は18で、16のサーバーから取れる(pg_dumpは自分より古いサーバーから取れる)。16のサーバーから18の`pg_dump`で取り、18の空のDBへ戻して`elythia doctor`の検査が通ることは、`internal/backup`のテスト(`TestRestoreEmptyFromPostgres16`)で確かめている
- **逆に、18の`pg_restore`では16のサーバーへ戻せない。** 16が知らない設定(`transaction_timeout`)を流して落ちるので、`backup restore`は何も作る前に止まる。16のまま`-mode swap`で前の状態へ戻すことはできないので、先に18へ上げる

**この手順は、`backup restore`(#3461)を持つ版のElythiaで動いていることが前提。** `backup`サービスや`backup restore`が無い古い版で16のまま動いているなら、まずDBを16のまま、[アップデート](#アップデート)の手順でElythiaをこの版以上へ上げ、起動して動くことを確かめてから、この手順を流す。このとき、`docker-compose.yml`の`db`の`image`と`volumes`は16のもの(`postgres:16-alpine`と`db_data:/var/lib/postgresql/data`)のまま残す。取ってきた版の`docker-compose.yml`の`db`は18を指しているので、そのまま`up`すると、16のvolumeを18で開こうとして起動しない(上の段落)。`db`を18に書き換えるのは手順4。

止まる時間は、最後のバックアップを取り始めてから、戻し終わるまで。サービス名は`docker-compose.yml`(TCP構成)のもの(`app` / `db` / `backup`)。UDS構成の読み替えは、手順の後に書く。`backup`サービスの設定(保存先と、暗号化するなら鍵)は、先に[DBのバックアップ](backup.md)に従って済ませておく。

```bash
# 0. バックアップ用の image を、動いている app と同じ版から作る。db はまだ 16 のまま
#    動かしておく (db の image と volume は手順 4 で書き換える。backup は run --no-deps
#    で呼ぶので、db を作り直さない)
#    restore は同梱の migration を当てるので、app より新しい版の image で戻すと、
#    app の起動時の migrate が知らない番号で止まる。今の版より新しい版へ上げるのは、
#    この手順を終えてからにする (backup restore の無い版からは、上の段落のとおり
#    先にこの版へ上げておく)
MKGO_COMMIT=$(git rev-parse --short HEAD) docker compose build backup

# 1. 書き込みを止める (db と redis は動かしたまま)。backup-daemon (定期実行) も止める
docker compose stop app backup-daemon

# 2. 最後の世代を取る。出力の世代 ID (例: 20261010T030000Z) を控える
docker compose run --rm --no-deps backup take

# 3. 新しい版 (18) で戻せることを確かめる。通らなければ、ここで止めて
#    docker compose start app で再開する (backup-daemon を使っているなら、
#    docker compose start backup-daemon も)
docker compose run --rm --no-deps backup verify <世代ID>

# 4. db を 18 の新しい volume で立てる。docker-compose.yml の db を
#      image: postgres:18-alpine   (pg_bigm を使っているなら、その入った image)
#      volumes: [db_data_pg18:/var/lib/postgresql]
#    にし、末尾の volumes: に db_data_pg18: を足す。古い db_data は消さない
docker compose stop db
docker compose up -d db          # postgres:18 が新しい volume に initdb し、空の DB を作る

# 5. 空の DB へ戻す。-mode empty は既定で Redis を消さない (下の説明)
docker compose run --rm --no-deps backup restore -id <世代ID> -mode empty -confirm <DB名>

# 6. 統計を取り直す。pg_restore は表の統計を持ってこないので、取り直すまで
#    planner が見当違いの plan を選ぶことがある
docker compose exec db vacuumdb -U <DBのユーザー> -d <DB名> --analyze-in-stages

# 7. 起動して確かめる
docker compose up -d
docker compose exec app /app/elythia doctor
# backup-daemon を使っているなら再開する (.env の COMPOSE_PROFILES に backup-daemon を
# 書いていれば、上の up -d で起動している)
docker compose start backup-daemon
```

**`backup-daemon`は手順1で止め、手順7まで動かさない。** 動かしたままだと、手順4で立てた空のDBの世代を定期実行で取り、`keep`を超えた古い世代を整理で消しうるため。

**この手順では、Redisを消さない。** `-mode empty`は、`-redis`を渡さず(`auto`)、戻す世代が保存先の最新の世代(`meta.json`のある世代のうち最も新しいもの)のときは、Redisの後始末をしない。手順1で本体を止めてから手順2で取るので、戻すDBは止めた時点のDBそのもので、Redisの中身と食い違わない。消すと、届いていない配送(`Delete`の再試行を含む。消すと、こちらで消した投稿が相手に残る)や、DBへ未反映のリアクション数(`reaction-buffer:*`。本体を止めるときには反映しない)を失うだけになる。

戻す世代が最新でないとき(`-id latest`が、検証していない新しい世代を飛ばして古い世代を選んだときや、古い世代を名指ししたとき)は、`-redis`を明示するよう表示して、何もせずに止まる。Redisの方がDBより新しいかもしれないため。DBを失って古い世代から作り直すときなど、Redisの方が新しいときは`-redis clean`を、Redisもその世代と同じ時点だと分かっているときは`-redis keep`を渡す。

UDS構成(`compose.uds.yaml`)では、次のように読み替える。

- `docker compose`に`-f compose.uds.yaml`を付け、`app`を`mkgo`に、`db`を`postgres`にする。`backup-daemon`は同じ名前のまま止めて、手順7の後で再開する
- `postgres`は`build: deploy/postgres-bigm`(pg_bigm入り)で、`PGDATA`を`/var/lib/postgresql/data/pgdata`に明示し、volumeを`pg_data:/var/lib/postgresql/data`にmountしている。手順4では、`deploy/postgres-bigm/Dockerfile`の`FROM`が新しい版であることを確かめて`docker compose -f compose.uds.yaml build postgres`し、volumeを`pg_data_pg18:/var/lib/postgresql/data`に変えて、末尾の`volumes:`に`pg_data_pg18:`を足す。`PGDATA`はそのままでよい
- 手順6は`docker compose -f compose.uds.yaml exec postgres vacuumdb -h /var/run/postgresql -U <DBのユーザー> -d <DB名> --analyze-in-stages`
- 元に戻すときは、16で動いていたimage(ビルドしたものが手元に残っていればそのtag)と`pg_data`に戻す。`deploy/postgres-bigm/Dockerfile`は新しい版を指しているので、作り直すと16にはならない

元に戻すには、`docker compose stop app db`の後、`docker-compose.yml`の`db`を16のimage(`postgres:16-alpine`)と元のマウント(`db_data:/var/lib/postgresql/data`)に戻して`docker compose up -d`する。戻した後は、上げようとしていた間に18の側で作られた投稿などは無い。

**手順7で本体を18で動かした後に16へ戻すときは、本体を起動する前にRedisを片付ける。** Redisには18で動いていた間のタイムライン・配送待ちのjob・リアクション数の差分が残り、16のDBより新しくなっているため。戻すコマンドを通さないので、[Redisの後始末](#redisの後始末)の「消すもの」の表のkeyを手で消す(`bull:deliver:meta`と`bull:deliver:repeat`は残す)。例えばタイムラインは次の形で消す。`<prefix>`は表の説明のとおり。

```bash
docker compose exec -T redis sh -c "redis-cli --scan --pattern '<prefix>list:*' | xargs -r redis-cli del"
```

18で本体を起動していなければ(手順5か6で止めたなら)、Redisは16のDBと同じ時点のままなので、片付けは要らない。

### DBが大きいとき(`pg_upgrade`)

dumpから戻す方法は、DBの大きさに比例して止まる時間が延びる。止まる時間が長くなりすぎるサーバーでは、`pg_upgrade`で上げる方法がある。data volumeを新しい版の形式へその場で変換するので、表の中身を書き直さず、`--link`を付ければコピーもしない。ただし、両方の版のサーバーのプログラムが同じ場所に要り、`--link`で上げた後は古い版では開けなくなる。手順はPostgreSQLの文書(`pg_upgrade`)に従い、**上げる前に上の手順2・3でバックアップを取って確かめておく**。

## systemd の PostgreSQL と Docker の PostgreSQL の間で移す

ホストにsystemdで入れたPostgreSQLと、composeの`db`(DockerのPostgreSQL)の間でDBを移す手順(#4250)。どちらの向きも、`elythia backup take`で移行元から世代を取り、`elythia backup restore -mode empty`で移行先の空のDBへ戻す。**既定はDockerのPostgreSQL**(同梱のcompose)で、systemdは、すでにホストで動かしているPostgreSQLを使いたいときのための構成。

手順は、上の[PostgreSQL 16 → 18 への移行](#postgresql-16--18-への移行-既存環境)と同じ流れで、取る側と戻す側で別の設定ファイルを使うところだけが違う。`backup`サービスの設定(保存先と、暗号化するなら鍵)は、先に[DBのバックアップ](backup.md)に従って済ませておく。

### 前提

- **取る側と戻す側の設定ファイルは、`db:`の節だけを変え、`backup:`の節(保存先)は同じにする。** 保存先が違うと、戻す側から世代が見えない。設定ファイルはDBのパスワードを含むので、誰でも読める権限にせず、`backup`のコンテナ(UID 70)から読めるようにする(例: `chown root:70`と`chmod 640`。composeで動かす本体(UID 991)にもmountするなら、そちらからも読めるようにする)
- **戻す先のサーバーは、取ったサーバーと同じか新しい版にする(マイナー版も含む。`SELECT version()`で比べる)。** 版を下げて戻す道は無い。`backup`のimageの`pg_restore`は18で、それより古いサーバーへ戻すと`pg_restore is 18 but the server is 16`で止まる(何も作る前に止まる)。PG18で動いているDBをsystemdの側へ移すなら、systemdのPostgreSQLを18以上(同じか新しいマイナー版)にする
- **systemdのPostgreSQLから取るのは、古い版(16など)からでもよい。** `pg_dump`は自分より古いサーバーから取れる。逆に、`backup`のimageの`pg_dump`は18なので、19以降のサーバーからは取れない。手順の`backup verify`は`backup`のimageのPostgreSQLへ戻して確かめるので、systemdのPostgreSQLの方が新しいマイナー版だと止まりうる([確かめる](backup.md#確かめる))
- **移行元で`pg_bigm`の拡張を使っているなら、移行先にも入れる。** 無いと`lacks extensions the backup uses: pg_bigm`で止まる。Dockerの側は、[pg_bigm](#pg_bigm-日本語の部分一致検索を高速化)のimage(`deploy/postgres-bigm`)を使う。systemdの側は、下の[pg_bigmをソースから入れる](#pg_bigmをソースから入れる)で入れる
- 戻す先には、空のDBと、そのDBの持ち主のロールを先に作っておく。**文字コードとロケールが世代と違うと止まる**(`backup restore`の検査。止めたときは、合うDBを作る`CREATE DATABASE`の文を表示する)。世代のロケールは、保存先の世代の`meta.json`の`databaseLocale`にある

### 接続先の書き方

systemdのPostgreSQLにUnixソケットで繋ぐときは、`db.host`にソケットのディレクトリを書く(`port`はソケットのファイル名の数字)。

```yaml
db:
  host: /var/run/postgresql
  port: 5432
  db: misskey
  user: misskey
  pass: <パスワード>
```

コンテナ(`backup`サービスや、composeで動かす本体)からソケットで繋ぐときは、`-v /var/run/postgresql:/var/run/postgresql`でソケットのディレクトリをmountする。コンテナの中のユーザーはホストのユーザーと違うので、`pg_hba.conf`に、Elythiaのユーザーをパスワードで通す`local`の行を、既定の`peer`の行より上に書き、PostgreSQLを読み直す。DBは絞らない。Elythiaは、本体のDBのほかに、メンテナンスモードの判定で`maintenance.maintenanceDb`(既定`postgres`)へ、`backup restore -mode swap`で`<DB名>_restore_<日時>`へ繋ぐ。

```text
# pg_hba.conf (local all all peer より上)
local   all   <ユーザー>   scram-sha-256
```

```bash
sudo systemctl reload postgresql
```

TCPで繋ぐなら、`db.host`はコンテナから見たホストの宛先にする(コンテナの中の`127.0.0.1`はコンテナ自身を指す)。たとえば、composeのサービスに`extra_hosts: ["host.docker.internal:host-gateway"]`を足して`host.docker.internal`を書く。PostgreSQLの側は、`listen_addresses`でその宛先を待ち受け、`pg_hba.conf`にコンテナの網からの`host`の行を足す。

### 手順

`.config/systemd.yml`(systemdのPostgreSQLを指す)と`.config/docker.yml`(composeの`db`を指す)の2つの設定を用意する。`backup`サービスは`.config/docker.yml`を`/app/.config/default.yml`にmountしているので、もう一方は別の名前でmountして`-config`で選ぶ。

systemd → Docker:

```bash
# 1. 書き込みを止める (Elythia の本体と backup-daemon)
sudo systemctl stop elythia          # ユニットの名前は環境に合わせる。compose で動かしているなら docker compose stop app
docker compose stop backup-daemon    # 使っているなら
# 2. systemd の PostgreSQL から取る。出力の世代 ID を控える
docker compose run --rm --no-deps \
  -v "$PWD/.config/systemd.yml:/app/.config/systemd.yml:ro" -v /var/run/postgresql:/var/run/postgresql \
  backup take -config .config/systemd.yml
docker compose run --rm --no-deps backup verify <世代ID>
# 3. compose の db を空で立て、戻す
docker compose up -d db
docker compose run --rm --no-deps backup restore -id <世代ID> -mode empty -confirm <DB名>
docker compose exec db vacuumdb -U <DBのユーザー> -d <DB名> --analyze-in-stages
# 4. 本体と backup-daemon の設定の db: を compose の db に向けて起動し、確かめる
docker compose up -d
docker compose exec app /app/elythia doctor
```

- 手順3で`restore`がロケールの違いで止まったときは、表示された`CREATE DATABASE`の文で、composeの`db`のDBを作り直してから流し直す(`docker compose exec db psql -U <DBのユーザー> -d postgres`で、空のDBを`DROP DATABASE`してから作る)。systemdのクラスタは、ホストのロケール(`C.UTF-8`や`ja_JP.UTF-8`など)で作られていることが多く、composeの`db`が作るDBと合わないことがある
- composeの`db`はホストにポートを公開していない。本体をホストのバイナリのまま動かすなら、`db`のポートを`127.0.0.1`へ公開するなどして、本体から届くようにする

Docker → systemd(systemdのPostgreSQLは、取ったサーバーと同じか新しい版):

```bash
# 1. systemd の PostgreSQL に、ロールと空の DB を作る。ロケールは世代の meta.json の
#    databaseLocale の collate / ctype (provider が libc のとき) に合わせる
sudo -u postgres createuser -P <ユーザー>
sudo -u postgres createdb -O <ユーザー> -T template0 -E UTF8 \
  --locale-provider=libc --lc-collate=<collate> --lc-ctype=<ctype> <DB名>
# 2. 書き込みを止める
docker compose stop app backup-daemon
# 3. compose の db から取る
docker compose run --rm --no-deps backup take
docker compose run --rm --no-deps backup verify <世代ID>
# 4. systemd の PostgreSQL へ戻す
docker compose run --rm --no-deps \
  -v "$PWD/.config/systemd.yml:/app/.config/systemd.yml:ro" -v /var/run/postgresql:/var/run/postgresql \
  backup restore -config .config/systemd.yml -id <世代ID> -mode empty -confirm <DB名>
sudo -u postgres vacuumdb -d <DB名> --analyze-in-stages
# 5. 本体と backup-daemon の設定の db: を systemd の PostgreSQL に向けて起動し、確かめる
```

- 手順1の`createdb`が`invalid locale name`で落ちるときは、ホストにそのロケールを作る(`locale-gen`)。どの値を渡すか迷ったら、一度`restore`を流すと、合うDBを作る`CREATE DATABASE`の文を表示して止まる
- **手順5では、本体と`backup-daemon`の両方を向け直す。** `backup`・`backup-daemon`サービスは`.config/docker.yml`を読むので、その`db:`をsystemdのPostgreSQLへ向け、ソケットで繋ぐならこれらのサービス(composeで動かす本体も)に`/var/run/postgresql`のmountを足す(`compose.uds.yaml`がPostgreSQLのソケットをmountしているのと同じ形)。向け直さないまま`backup-daemon`を再開すると、composeの古い`db`を取り続け、`keep`を超えた世代の整理も進む。向け直したことを確かめてから再開する
- 移す間に止まる時間は、書き込みを止めてから、戻し終わって起動するまで
- Redisは消さない(`-mode empty`で最新の世代を戻すときの既定)。止めた時点のDBを戻すので、Redisと食い違わない。理由は上の16 → 18の手順の説明と同じ。**これは、本体が使うRedisを移す前後で変えないときに限る。** 本体をホストからcomposeへ(またはその逆へ)移してRedisも替えるなら、元のRedisに残った配送待ち(`Delete`の再試行など)は届かなくなる。移した先のRedisに以前の中身が残っているなら、`restore`に`-redis clean`を渡して片付ける
- 移行元のDBとvolumeは、移した先で動くことを確かめるまで消さない。元に戻すときは、本体と`backup-daemon`の設定の`db:`を移行元へ向け直して起動する(移行先で起動した後に戻すなら、上の16 → 18の手順と同じくRedisを片付ける)

### pg_bigmをソースから入れる

PGDGのaptリポジトリ(Debian・Ubuntu向けにPostgreSQLを配っているもの)には、`pg_bigm`のパッケージが無い(Debian bookwormで確かめた)。同梱のimage(`deploy/postgres-bigm/Dockerfile`)と同じcommitを、ソースからビルドして入れる。`pg_config`は、動かしている版のものを名指しする(複数の版の開発用のパッケージが入っていると、別の版を指すことがある)。

```bash
sudo apt install build-essential postgresql-server-dev-18 curl
commit=735dceba0ecdd8ac1aaaaa207226a7102b6bbd71   # deploy/postgres-bigm/Dockerfile の PG_BIGM_COMMIT
curl -fsSL "https://github.com/pgbigm/pg_bigm/archive/$commit.tar.gz" | tar xz
cd "pg_bigm-$commit"
make USE_PGXS=1 with_llvm=no PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config
sudo make USE_PGXS=1 with_llvm=no PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config install
```

世代に`pg_bigm`の拡張が含まれていれば、`backup restore`が戻すときに拡張を作る。戻すのは設定のDBユーザーで、拡張を作れるのはそのDBの持ち主かsuperuserに限られることがある。手順どおりにそのユーザーをDBの持ち主にしておくか、作れなければ、superuserで先に`CREATE EXTENSION pg_bigm`を流してから戻す。

### 確かめた範囲

隔離した環境で、Debianの`postgres:<版>-bookworm`のimageをsystemdの代わりにし(Unixソケットで接続)、`pg_bigm`入りのPG18をDockerの側にして、両方の向きを試した(2026-11-23)。`backup`のimageを直接動かし、取る側と戻す側で設定ファイルを分けて流した。この環境では、両側のDBのロケールの名前が既定で一致していた(実際のsystemdのクラスタでは、上のとおり合わないことがある)。名前が同じでも、glibc(Debian)とmusl(alpine)では文字列の並び順が違う。索引は戻すときに作り直されるので壊れないが、並び順に依る結果は変わりうる。

| 向き | 移行先 | 結果 |
|---|---|---|
| systemd(PG16)→ Docker | PG18 | 成功。行の数が一致し、トークン・サインイン・投稿・リアクションがそのまま使えた |
| Docker → systemd | PG16 | `pg_restore is 18 but the server is 16`で、書き込む前に止まった |
| Docker → systemd | PG18、`pg_bigm`無し | `lacks extensions the backup uses: pg_bigm`で、書き込む前に止まった |
| Docker → systemd | PG18、`pg_bigm`をソースからビルド | 成功 |

## バックアップから戻す (restore)

`elythia backup restore`は、保存先の世代からDBを戻す(#3461)。同じサーバーで今のDBと入れ替える形は、管理画面からも行える([画面から戻す](backup.md#画面から戻す-3463)。本体を止めずに、バックアップ用のサービスがメンテナンスに入れて行う)。バックアップ用のimage(`pg_restore`を持つ)の中で動かす。戻す先によって2つの形がある。

| 形 | 使う場面 | 何をするか |
|---|---|---|
| `-mode swap` | 同じサーバーで、今のDBを前の状態へ戻す | `<DB名>_restore_<日時>`へ戻し、確かめてから、今のDBを`<DB名>_before_restore_<日時>`へ、戻したDBを`<DB名>`へ名前を変える。今のDBは消さない |
| `-mode empty` | PostgreSQLのメジャーバージョンを上げる、別のホストへ引っ越す | 表が1つも無い`<DB名>`へ戻す。DBは、設定ファイルのDBのユーザーを持ち主にして先に作っておく(`CREATE DATABASE <DB名> OWNER <DBのユーザー>`。postgresのimageなら、`POSTGRES_DB`が`POSTGRES_USER`の持ち物として作る) |

`<DB名>`は設定ファイルの`db.db`。`<日時>`はUTCの`YYYYMMDDhhmmss`。戻す世代は`-id <世代ID>`で選ぶ。世代IDは`backup list`で見る。`-id latest`は、`meta.json`とdumpが揃っていて(`backup list`の`STATUS`が`complete`)、検証(`backup verify`、[確かめる](backup.md#確かめる))に通った世代(`verify.json`の`ok`が`true`で、その`id`と`dumpSha256`が今の`meta.json`と合うもの。`dumpSha256`を持たない古い`verify.json`は`id`だけで見る)のうち、最も新しいものを選ぶ。それより新しい世代の`meta.json`か`verify.json`が読めないときは、古い世代へ進まずに止まる(一時的に読めなかっただけで、意図より古い時点へ戻さないため)。そのときは`-id`で名指しする。検証していない世代を`-id`で名指ししたときは、警告を出して戻す。

### 戻す前に止める条件

次のどれかに当たると、DBに何もせずに止まる。

- **`-confirm <DB名>`が無いか、`db.db`と違う。** 設定ファイルを取り違えたまま、別のインスタンスのDBを入れ替えないため
- **戻す先のDBに、ほかの接続が残っている**(`pg_stat_activity`で見る)。本体・workerのプロセスを全て止めてから流す。配送を別ノードに分けている構成では、そちらも止める
- **バックアップの管理表の番号が、バイナリの同梱の番号より新しい。** 管理表が進みすぎていると、戻した後に`elythia migrate`も本体の起動も通らない。バックアップを取った版以上のバイナリで戻す。管理表がdirtyのバックアップも戻さない
- **`-mode swap`で、DBのユーザーにDBを作る権限が無い。** DBを作るには`CREATEDB`が、今のDBの名前を変えるにはそのDBの持ち主であることが要る(superuserはどちらも要らない)。足りなければ、管理者のユーザーで権限を足すか、`-mode empty`で管理者が作った空のDBへ戻す

  ```bash
  docker compose exec db psql -U <管理者のユーザー> -d postgres -c 'ALTER ROLE <DBのユーザー> CREATEDB;'
  ```

  composeの既定(`POSTGRES_USER`で作ったユーザー)はsuperuserなので、足さなくてよい

- **`pg_restore`の版が、戻す先のサーバーより新しい。** 新しい`pg_restore`は、古いサーバーが知らない設定を流して落ちる(18の`pg_restore`から16のサーバーへ戻すと`transaction_timeout`で落ちる)
- **バックアップのDBに入っていた拡張(メタ情報の`extensions`)が、戻す先のサーバーに無い**(`pg_available_extensions`で見る)。dumpは`CREATE EXTENSION`を含むので、無いと`pg_restore`が落ちる

`-mode empty`では、ほかに次の3つを確かめる。

- **戻す先のDBに表が1つも無いこと**
- **DBのユーザーが`public` schemaに表を作れること。** PostgreSQL 15からは`public`の持ち主がDBの持ち主になったので、管理者の持ち物として作ったDBへは、アプリのユーザーでは戻せない
- **戻す先のDBのencodingとlocale(`LC_COLLATE` / `LC_CTYPE` / locale provider / ICUかbuiltinのlocale)が、バックアップを取ったDB(メタ情報の`databaseLocale`)と同じこと。** 照合順序が違うと、戻した後の並び順や、一意制約の判定が変わる。違えば、作り直すための`CREATE DATABASE`の文を表示して止まる。16より前のサーバーで取ったバックアップは、locale providerを`libc`として比べる。postgresの公式imageの16と18(alpine)は既定の値が同じで、そのまま通る

### 戻すときに行うこと

1. `backup.integrityKeyFile`を設定していれば、メタ情報の署名を確かめる。署名の無い世代は`-allow-unsigned`を付けて`-id`で明示したときだけ戻し、署名の合わない世代は戻さない([署名](backup.md#署名))
2. 保存先からdumpを一時ファイルへ落とし、大きさとsha256をメタ情報と突き合わせる。暗号化した世代は、`backup.encryption.identityFile`の鍵で復号する。**書き込む前に全部を確かめる**
3. `pg_restore --exit-on-error --single-transaction --no-owner --no-privileges`で戻す。1つのトランザクションなので、途中で落ちたら何も残らない。`-mode swap`では、`<DB名>_restore_<日時>`を、バックアップに記録したencodingとlocale(メタ情報の`databaseLocale`)、今のDBの持ち主で作ってから戻す。記録が今のDBと違うとき(取った後にDBを作り直した、など)は、そのことを表示して、記録の値で作る
4. 表ごとの行数を、メタ情報の行数(dumpと同じsnapshotで数えたもの)と突き合わせる
5. `pg_dump`に入らないDB単位の設定(`ALTER DATABASE ... SET`)を、メタ情報の`databaseSettings`から入れ直す。取るときに`pg_db_role_setting`のうちDB単位のもの(ロール単位でないもの)を`名前=値`の形で記録しているので、`search_path`のような一覧の設定は要素ごとに分けて入れる。superuserにしか入れられない設定(`log_min_duration_statement`など)が付いていたら、superuserでないDBのユーザーではここで止まる
6. `elythia migrate`と同じく、同梱のmigrationを当てる(本体の系列、forkの系列の順)。バイナリより古い版で取ったバックアップは、ここで追いつく
7. `-mode swap`では、名前を1つのトランザクションで入れ替える。入れ替える直前に、今のDBと入れ替える側のDB(戻したDB。`-rollback`では退避したDB)の両方に、ほかの接続が無いことを確かめる。3〜7のどこかで落ちたら、作ったDBを消して止まる。今のDBには触らない。`-mode empty`で4〜6のどこかで落ちたら、戻した中身がDBに残るので、DBを作り直してから流し直す
8. Redisの後始末(下の表)をし、`elythia doctor`のうち本体が動いていなくても回せる検査(DBの管理表、rootの利用者、Redis)を流す。後始末は、`-mode swap`と`-rollback`では既定で行う。`-mode empty`では、戻す世代が保存先の最新の世代なら既定で行わず、最新でなければ`-redis`の明示を求めて止まる(`-redis clean|keep`で変えられる。理由は[版を上げる手順](#postgresql-16--18-への移行-既存環境)の後の説明)
9. 名前の入れ替えがサーバーの側で済んだ後に、接続が切れるなどしてエラーが返ったときは、`pg_database`を引き直して、入れ替わっていれば戻し終えたものとして8へ進む(`-rollback`の入れ替えも同じ)。どちらか分からなければ(繋がらない、両方の名前がある、など)、作ったDBを消さずに、確かめるべき2つのDBの名前を表示して終了コード1で止まる。そのときは、本体を起動する前に`pg_database`(`SELECT datname FROM pg_database`)を見て、次のどちらかを手で行う
   - `<DB名>_before_restore_<日時>`があり、`<DB名>_restore_<日時>`が無い(入れ替わっている): [Redisの後始末](#redisの後始末)のkeyを消し、`vacuumdb --analyze-in-stages`を流してから起動する
   - `<DB名>_restore_<日時>`があり、`<DB名>_before_restore_<日時>`が無い(入れ替わっていない): `DROP DATABASE <DB名>_restore_<日時>`で作ったDBを消す。今のDBはそのまま使える

**[pg_bigm](#pg_bigm-日本語の部分一致検索を高速化)などの拡張を入れたDBは、戻す先のサーバーにも同じ拡張が要る。** dumpは`CREATE EXTENSION`を含むので、拡張の無いサーバー(素の`postgres:18-alpine`)へは戻らない。戻す前に止まる。バックアップ用のimageにpg_bigmが入っているのは`backup verify`のためで、戻す先はDBのサーバー(UDS構成なら`deploy/postgres-bigm`のimage)になる。拡張を作るにはsuperuserが要ることがある。

**戻す先のサーバーは、バックアップを取ったときのDBのサーバーと同じか、新しい版にする。** マイナー版が上がっただけでも、新しいサーバーのdumpは古いサーバーに戻せないことがある(18.7のサーバーは列に`pg_attver`を付け、18.6はそれを戻せない。#4152)。戻せる版のずれのほうが多いので、戻す前には比べない。`pg_restore`が落ちたときに、メタ情報の`postgresVersionNum`が戻す先のサーバーより新しければ、取ったときの版と戻す先のサーバーの版、戻す先のサーバーを取ったときの版以上に上げる手立てを、誤りの先頭に出す(#4155)。`pg_restore`は1つのトランザクションで動くので、ほかの失敗と同じく何も残らない。止まったら、戻す先のサーバーの版を上げてから流し直す。

dumpは、戻す前に一時ファイルへ落とす(暗号化した世代は復号したもの。持ち主だけが読める0600で作る)。`backup`サービスではコンテナの`/tmp`に置くので、dumpの大きさの空きが要る。別の場所に置くときは`-tmp-dir <ディレクトリ>`を渡す。一時ファイルは終わったときと中断(`SIGINT` / `SIGTERM`)のときに消すが、`SIGKILL`やOOMで落ちたときは残る。**バイナリを直接実行すると、ホストの`/tmp`に平文のdumpが残りうる。** 利用者のtokenや秘密鍵が入るので、暗号化したディスクの上のディレクトリを`-tmp-dir`で渡すか、落ちたときに`elythia-restore-*.pgc`を消す。

**戻すのはDBだけで、ドライブのファイル(ローカルの`drive-files`とオブジェクトストレージ)は戻らない。** [DBのバックアップ](backup.md)はファイルを含まないため。バックアップより後に消したファイルは、戻したDBに行があるのに中身が無く、画像が切れる。バックアップより後に上げたファイルは、DBに行が無いまま保存先に残り、どこからも指されない。ファイルも同じ時点へ揃えたいときは、保存先の側(オブジェクトストレージのversioningやスナップショットなど)で戻す。 ドライブのファイルをオブジェクトストレージへ移してローカルを消した(purge-local)後に、移す前の世代へ戻すと、移したファイルが表示できなくなる([有効化前に保存したファイル](#有効化前に保存したファイル))。

`-mode swap`は、一時的にDBの約2倍のディスクを使う。退避した`<DB名>_before_restore_<日時>`は自動では消さない。戻した結果に問題が無いと確かめてから、`DROP DATABASE`で消す。

### Redisの後始末

DBを戻しても、Redisにはバックアップより後のDBの行を指すものが残る。`FLUSHDB`は使わない。既定の構成では5つの用途(`redis` / `redisForPubsub` / `redisForJobQueue` / `redisForTimelines` / `redisForReactions`)が同じRedisの同じDBを共有しているので、キューと、総当たりや再送を止める記録まで消えるため。消すkeyは名前で決めて、`SCAN`で探して消す。`<prefix>`は、そのクライアントの`prefix`(既定は`url`のホスト名)に`:`を付けたもの。

| 消すもの | 理由 |
|---|---|
| `<prefix>list:*`(timelines) | タイムライン。戻したDBに無い投稿のIDが残る |
| `<prefix>ephNote:*` / `ephNoteURI:*` / `ephUser:*` / `ephUserURI:*` / `ephFile:*`(timelines) | リレーだけの投稿。`ephFile:`はdrive_fileの行を掃除から守る印で、その行が戻したDBに無いか、別のものになっている |
| `<prefix>cleanRemoteNotes:cursor` | リモートの投稿の掃除が次に読むnoteのID。戻したDBより先を指す |
| `antennaTimeline:*` / `featuredGlobalNotesRanking:*` / `featuredInChannelNotesRanking:*` / `featuredPerUserNotesRanking:*` / `featuredGalleryPostsRanking:*` | noteのIDの集合 |
| `reaction-buffer:*`(reactions。以前の版が書いた分のため、既定の`redis`でも消す) | DBへ未反映のリアクション数の差分。反映すると、戻したnoteの数に後の差分が足される |
| `userSwSubscriptions:*` | `sw_subscription`の行のキャッシュ |
| `reversi:fed:*` / `reversi:game:*` / `reversi:matchAny` / `bubbleVersus:*` | 対局と利用者のIDを持つ途中の状態 |
| `apFederationRule:*` | 連合のルールのIDごとの集計 |
| `oauth:*` | 認可の途中の状態。発行したtokenのID(DBの行)を持つ |
| `bull:deliver:*`(jobQueue。`bull:deliver:meta`と`bull:deliver:repeat`を除く) | 配送を待つjob。下の「連合への影響」 |

| 消さないもの | 理由 |
|---|---|
| `<prefix>notificationTimeline:*` / `<prefix>latestReadNotification:*` | 通知はRedisにしか無い(本家と同じ)。消すと、バックアップより前の通知も失われる。noteや送り主がDBに無い通知は、読むときに落とすので、戻したDBに無い投稿は出ない |
| `passwordguard:*` / `mk:2fa:totp:used:*` / `mk:ap:inbox:seen:*` / `mk:signupform:nonce:*` / `limit:*` | 総当たり・再利用・再送・連投を止める記録。消すと、その窓が開き直る |
| `<prefix>elythia:maintenance*` | メンテナンスの状態(#3463) |
| `apDelivery*` / `apInboxHealth:*` / `ed25519:*` / `reversi:federation:version:*` / `<prefix>url-preview:*` | 相手のサーバーや外部のURLについての記録で、DBから作ったものではない |
| `bull:`の`deliver`以外のqueue、`bull:deliver:meta` / `bull:deliver:repeat` | バックアップより後に届いた連合のactivity(inbox)は、戻した後も当てる価値がある。`meta`には管理画面のキューの一時停止が入る。消えた行を指すjobは失敗して捨てられるが、**戻したDBにも行がある操作は成功する。** 例えば、待っていた相手からのフォロー解除(`Undo`)や、こちらの利用者がバックアップより後に行ったフォローの操作(relationship)が、戻したDBに当たる |

ユーザーやmetaなどのメモリ上のキャッシュはRedisに無いので、本体を止めてから戻せば、起動し直したときに作り直される。

Redisに繋がらずに後始末が失敗したときは、DBはもう切り替わった後なので、終了コード1で止まり、その旨を表示する。上の表のkeyを消すまで、本体を起動しない。

**`redisForReactions`を`redis`と違う接続先にしていて、そこにだけ繋がらないときは、止めずに警告を出して続ける**(CLIは標準エラー出力の`WARNING`、管理画面からのリストアは進み具合の記録の`warning:`)。そこに`reaction-buffer:*`が残っていると、後で繋がったときに、戻したnoteのリアクション数へ足されることがある。接続先の誤りなら設定を直し、止まっているだけなら、本体を起動する前にそのRedisの`reaction-buffer:*`を消す。

### 連合への影響

戻すのはこのサーバーのDBだけで、連合の相手が受け取ったものは戻らない。

- バックアップより後の投稿・リアクション・フォローなどは、相手のサーバーに残る。こちらのDBには無いので、取り消しの`Delete`や`Undo`も出せない
- 配送を待っていたjob(`bull:deliver:*`)は捨てる。ほとんどがバックアップより後の行のactivityで、配ると相手にだけ存在する投稿を増やすため。バックアップより前のactivityの再試行も一緒に消えるので、一部の相手には届かないままになる
- 相手からのフォロー・フォロー解除・ブロックのうち、バックアップより後に届いて処理を終えたものは、こちらに無い。相手は、こちらが受け取ったと思っている。まだ処理を待っていたもの(inboxのjob)は、戻したDBに当たる
- `-mode empty`で版を上げる・引っ越すときは、本体を止めてから取った世代を戻すので、上のことは起きない。配送を待つjobも既定で残すので、止める前に出した`Delete`なども、起動した後に届く

### 手順

compose(TCP)。`backup`はバックアップ用のサービスで、設定ファイルと保存先は取るときと同じものを使う([DBのバックアップ](backup.md))。暗号化した世代を戻すときは、`backup`サービスの`volumes`のコメントを外して秘密鍵を渡し、`backup.encryption.identityFile`にそのパスを書く。

```bash
# 1. 本体と worker、backup-daemon (定期実行) を止める (db と redis は動かしたまま)
docker compose stop app backup-daemon

# 2. 戻す (今の DB は <DB名>_before_restore_<日時> として残る)
docker compose run --rm --no-deps backup restore -id latest -mode swap -confirm <DB名>

# 3. 統計を取り直す (pg_restore は表の統計を持ってこない)
docker compose exec db vacuumdb -U <DBのユーザー> -d <DB名> --analyze-in-stages

# 4. 起動して確かめる。backup-daemon を使っているなら再開する
docker compose up -d app
docker compose exec app /app/elythia doctor
docker compose start backup-daemon
```

**`backup-daemon`は、戻し終わって確かめるまで動かさない。** 動かしたままだと、戻している途中や戻したばかりのDBの世代を定期実行で取り、`keep`を超えた古い世代を整理で消しうるため。

UDS構成は、`app`を`mkgo`に読み替え(`backup-daemon`はそのまま)、`docker compose`に`-f compose.uds.yaml`を付ける(`docker compose -f compose.uds.yaml run --rm --no-deps backup restore ...`)。`compose.uds.yaml.example`の`backup`サービスは、DBのソケット(`pg_sock`)と、Redisの後始末のためにvalkeyのソケット(`valkey_sock`)をmountしている。`compose.uds.yaml`に複製しているなら、`valkey_sock`の行も足す。`mkgo`は起動のたびに`elythia migrate`を流す(`deploy/uds/mkgo-entrypoint.sh`)が、戻すときに当て終えているので、何も起きない。

バイナリ直接実行では、サーバーと、常駐させているなら`elythia backup daemon`を止めてから(daemonは確かめ終わってから再開する)、`pg_restore`があるホストで、本体と同じ設定ファイルを渡して流す。`pg_restore`の版は、バックアップを取った`pg_dump`以上で、DBのサーバー以下にする(バックアップを取った`pg_dump`も戻す先のサーバーも18なら、18の`pg_restore`)。戻す先のサーバーは、バックアップを取ったときのDBのサーバーと同じか新しい版にする(マイナー版も含む。[戻すときに行うこと](#戻すときに行うこと)の後の説明)。`pg_restore`の場所は`backup.tools.pgRestore`で変えられる。

```bash
sudo systemctl stop elythia
./elythia backup restore -config .config/default.yml -id latest -mode swap -confirm <DB名> -tmp-dir /var/lib/elythia/restore-tmp
vacuumdb -h <DBのホスト> -U <DBのユーザー> -d <DB名> --analyze-in-stages
sudo systemctl start elythia
./elythia doctor
```

`migration/`があるディレクトリで流す(同梱の番号との比較とmigrationに使う)。別の場所にあるなら`-migrations <ディレクトリ>`で渡す。

### 元に戻す(ロールバック)

`-mode swap`で戻した後に元の状態へ戻すには、本体を止めてから、退避したDBの名前を渡す。

```bash
docker compose stop app backup-daemon
docker compose run --rm --no-deps backup restore -rollback <DB名>_before_restore_<日時> -confirm <DB名>
docker compose up -d app
docker compose start backup-daemon   # backup-daemon を使っているなら
```

戻したDBは`<DB名>_rolled_back_<日時>`として残り、退避していたDBが`<DB名>`に戻る。Redisの後始末と検査は、戻すときと同じく流す。ロールバックを取り消すには、`-rollback <DB名>_rolled_back_<日時>`を渡す。

管理画面からも、本体を止めずに同じことを行える([退避したDBへ戻す](backup.md#退避したdbへ戻すロールバック3463-6d))。ただし、再認証をその時点の`<DB名>`のDBで行うので、戻した後に設定したパスワードや二段階認証が今のDBに無いときは、このコマンドで戻す。

## pg_bigm (日本語の部分一致検索を高速化)

pg_bigm は 2-gram の GIN インデックスで `LIKE` 部分一致を加速する PostgreSQL 拡張。Elythia の `sqlLike` 検索 (デフォルト) は upstream と同じ `lower(text) LIKE ...` 形なので、**拡張とインデックスを作るだけで provider の変更なしに** インデックスが効く (#2514)。

1. pg_bigm 入りイメージを使う。UDS 構成 (`compose.uds.yaml.example`) は既定でこれをビルドする。他の構成では postgres サービスを差し替える:

```yaml
  db:
    build:
      context: deploy/postgres-bigm   # postgres:18-alpine + pg_bigm
```

既存の稼働環境で postgres サービスをこのイメージへ差し替えると、コンテナが recreate される (data volume は残るが短い停止を伴う)。

2. 拡張とインデックスを作る (**インデックス作成は opt-in。migration には入れない** — 拡張の無い環境で落ちるため、pgroonga と同じく operator 責務)。`CREATE INDEX CONCURRENTLY` はトランザクション内で実行できないので、**2 文を別々に実行する** (`psql -c "A;B"` や `-1` でまとめると単一トランザクション扱いになりエラー):

```sql
CREATE EXTENSION IF NOT EXISTS pg_bigm;
CREATE INDEX CONCURRENTLY idx_note_text_bigm ON note USING gin (lower(text) gin_bigm_ops);
```

3. 効いていることを確認:

```sql
EXPLAIN SELECT id FROM note WHERE lower(text) LIKE '%検索語%';
-- → Bitmap Index Scan on idx_note_text_bigm が出れば OK
--   (小さいテーブルでは planner が seq scan を選ぶこともある)
```

`fulltextSearch.provider` は `sqlLike` のままでよい。拡張を外す場合はインデックスを落とすだけで検索自体は動き続ける (seq scan に戻る)。

## pg_stat_statements (重い SQL を測る)

`pg_stat_statements` は PostgreSQL に付いている拡張で、実行された SQL を形ごとにまとめて、回数・合計時間・読んだブロック数を数え続ける。本番で 1 週間ほど取れば、1 回は速いが回数が多くて合計で重い SQL や、本番の行数で初めて遅くなる SQL を、数字で選べる (#3909)。

**使うのは、PostgreSQL の設定に足して再起動するだけ。** `shared_preload_libraries` で `pg_stat_statements` が読み込まれていれば、Elythia が DB に繋ぐとき (起動のときと、メンテナンスの後に繋ぎ直すとき) に、その DB に拡張を作る (`CREATE EXTENSION pg_stat_statements WITH SCHEMA public`。同時に起動した別のプロセスが先に作っていれば、作られているとみなす)。読み込まれていなければ何もしない。migration には入れていない (拡張の作成には superuser が要り、migration は 1 回しか走らず、本体の migration は全員の DB で走るため)。

1. `shared_preload_libraries` に足す。Docker Compose では PostgreSQL のサービス (UDS 構成の `compose.uds.yaml` では `postgres`、`docker-compose.yml` などでは `db`) に `command:` を足す。UDS 構成の `compose.uds.yaml.example` には、コメントで添えてある

```yaml
  postgres:   # docker-compose.yml などでは db
    command: ["postgres",
              "-c", "shared_preload_libraries=pg_stat_statements",
              "-c", "pg_stat_statements.track_utility=off"]
```

   `postgresql.conf` で設定するなら `shared_preload_libraries = 'pg_stat_statements'` (ほかのライブラリがあればカンマで並べる)。`track_utility=off` の理由は下の「記録されるもの」

2. PostgreSQL のコンテナを作り直す (UDS 構成なら `docker compose -f compose.uds.yaml up -d postgres`、`docker-compose.yml` なら `docker compose up -d db`)。**この設定は PostgreSQL を再起動しないと効かない**
3. Elythia を再起動する。ログに `created the pg_stat_statements extension` が出れば作られている

- **DB の利用者が superuser でないと、拡張を作れない。** 作れなかったときは、起動を止めずに警告を出し、superuser で実行する SQL をログに書く。superuser でこの DB に接続して `CREATE EXTENSION IF NOT EXISTS pg_stat_statements WITH SCHEMA public;` を実行する。拡張は `public` に作るので、`public` の schema を消した DB では作れない (その場合は schema を指定して作り、`elythia doctor` で確かめる)
- 読み込まれているかは、`pg_settings` に `pg_stat_statements.max` があるかで見る (読み込まれたときにだけ定義される)。`shared_preload_libraries` そのものは superuser か `pg_read_all_settings` の一員しか読めないが、こちらは誰でも読める
- `elythia doctor` と管理画面の `admin/self-check` の `pg-stat-statements` が、読み込みと拡張の食い違い (読み込まれているのに拡張が無い、拡張はあるのに読み込まれていない) を警告する。後者のときは `pg_stat_statements` の view を読むとエラーになる

**読み方。** 合計時間の長い順に 20 件を出す (`psql` などで、Elythia の DB に接続して実行する):

```sql
SELECT calls,
       round(total_exec_time::numeric, 1) AS total_ms,
       round(mean_exec_time::numeric, 2) AS mean_ms,
       rows,
       shared_blks_hit + shared_blks_read AS blocks,
       left(query, 160) AS query
FROM pg_stat_statements
WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
ORDER BY total_exec_time DESC
LIMIT 20;
```

測り始めをそろえるときは、`SELECT pg_stat_statements_reset();` で数字を 0 に戻す (superuser か、実行の権限を与えた利用者だけが実行できる)。

**記録されるもの。**

- `SELECT` / `INSERT` / `UPDATE` / `DELETE` の値は記録されない。`WHERE id = 'abc'` は `WHERE id = $1` の形にまとめて記録される。SQL の形そのもの (表と列の名前) は残る
- **それ以外の文 (`CREATE ROLE ... PASSWORD '...'`、`ALTER ROLE ... PASSWORD` など) は、既定 (`pg_stat_statements.track_utility=on`) では値ごと記録される。** パスワードを含む文を DB で実行することがあるなら、上の例のように `track_utility=off` にする。記録は既定でサーバーの再起動をまたいで残る (`pg_stat_statements.save=on`)。消すには `pg_stat_statements_reset()` を実行する
- **他の利用者の SQL の本文を読めるのは、superuser と `pg_read_all_stats` の一員だけ。** それ以外の利用者には `<insufficient privilege>` と表示される

**ほかに知っておくこと。**

- 拡張を作ると、DB の `public` に `pg_stat_statements` の view と関数が増える。Misskey の表には触れない
- **バックアップには入れない。** 取るときに `pg_dump --exclude-extension=pg_stat_statements` を付ける (この拡張が入っているときだけ)。superuser でない DB の利用者では、戻すときに作れないため。戻した後に Elythia が DB に繋ぐとき、読み込まれていれば作り直す。`--exclude-extension` は pg_dump 17 からなので、それより前の pg_dump で取るときは従来どおり dump に入れ、警告のログを出す ([バックアップ](backup.md#拡張))
- **やめるときは、`shared_preload_libraries` から外して PostgreSQL を再起動し、superuser で `DROP EXTENSION pg_stat_statements;` を実行する。** 外すだけでは拡張が残り、`elythia doctor` が警告する

**あわせて `auto_explain` を使う。** 一定時間を超えた SQL の実行計画を PostgreSQL のログに出す。拡張を作らなくてよく、読み込むだけで効く:

```yaml
  postgres:
    command: ["postgres",
              "-c", "shared_preload_libraries=pg_stat_statements,auto_explain",
              "-c", "pg_stat_statements.track_utility=off",
              "-c", "auto_explain.log_min_duration=500ms"]
```

`auto_explain.log_analyze` を `on` にすると実際の行数と時間も出るが、すべての SQL に計測の負荷が掛かるので、本番では既定 (`off`) のままにする。

## PostgreSQLの設定の目安

**同梱のcomposeの例は、PostgreSQLに設定を何も渡していない。** そのままだと`shared_buffers`は既定の128MB、コンテナの`/dev/shm`はDockerの既定の64MBで動く。小さな構成ではそれで動くが、メモリに余裕があるなら次を目安に上げる(#4336)。値はサーバーのメモリと、同じ機械で動かすもの(Elythia、Redis、Meilisearchなど)を見て決める。**メモリの少ない機械(2GB前後で全部を同居させるなど)では、既定のままでよい。**

| 設定 | 既定 | 目安 | 理由 |
|---|---|---|---|
| `shared_buffers` | 128MB | PostgreSQLに使わせるメモリの1/4程度 | 表と索引をメモリに置く量。足りないと、よく読む表もOSのキャッシュとの往復になる。**再起動しないと変わらない** |
| `effective_cache_size` | 4GB | PostgreSQLに使わせるメモリの1/2〜3/4 | plannerが「キャッシュに載っている」と見込む量で、メモリを確保するものではない。実際より大きいと、索引を使う計画を選びすぎる |
| `random_page_cost` | 4 | SSDなら1.1 | 既定は回転するディスクを前提にしている。SSDで既定のままだと、索引を使う方が速い問い合わせでも表を全部読む計画を選びやすい |
| `shm_size`(composeの設定) | 64MB | 256MB以上 | `/dev/shm`は、並列の問い合わせ(`max_parallel_workers_per_gather`、既定2)や並列の索引作成(migrationを含む)が使う共有メモリの置き場(`dynamic_shared_memory_type=posix`)。足りないと`could not resize shared memory segment`で落ちる。`shared_buffers`は`/dev/shm`を使わない(`shared_memory_type=mmap`) |

Docker Composeでは、PostgreSQLのサービス(UDS構成の`compose.uds.yaml`では`postgres`、`docker-compose.yml`などでは`db`)に足す。次は**メモリ4GBをPostgreSQLに使わせる例**で、値は上の目安で計算し直す。composeの例にもコメントで添えてある。

```yaml
  db:   # compose.uds.yaml では postgres
    shm_size: 256mb
    command: ["postgres",
              "-c", "shared_buffers=1GB",
              "-c", "effective_cache_size=3GB",
              "-c", "random_page_cost=1.1"]
```

- **`command:`は1つにまとめる。** 上の[pg_stat_statements](#pg_stat_statements-重い-sql-を測る)の`-c`と一緒に使うときは、同じ配列に並べる(`command:`を2つ書くと、composeが`mapping key "command" already defined`で読み込めない)
- 変えたらPostgreSQLのコンテナを作り直す(`docker compose up -d db`、bundled imageの構成なら`docker compose -f docker-compose.image.yml up -d db`、UDS構成なら`docker compose -f compose.uds.yaml up -d postgres`)。効いているかは`SHOW shared_buffers;`などで確かめる
- **Elythiaは自分の接続でJITを切っている**(#4327)。Elythiaの問い合わせの多くは数十行で止まるのに、見積もりの費用がJITの閾値を超えやすく、そのたびにコンパイルが乗るため。サーバーの`jit`を変える必要は無い。PgBouncerのように起動時の`options`を受け付けない経路では、設定の`db.jit: true`で送らないようにする([configuration.mdの「PostgreSQLのJIT」](configuration.md#postgresqlのjit-dbjit))

### 接続の数

PostgreSQLの`max_connections`の既定は100で、そのうち3本(`superuser_reserved_connections`)はsuperuser用に残る。Elythiaが張りうる接続の上限は次のとおりで、DBのサーバーごとに数える(実際に張るのは、混み具合に応じてこれ以下)。25本は`db.maxOpenConns`の既定(`internal/db/db.go`)、4本はプラグインの保存先のプールの上限(`internal/pluginstore`の`defaultMaxConns`)。

| 張るもの | 主のDB | レプリカ(`dbReplications`を使うとき) |
|---|---|---|
| Elythiaのプロセス(`serve`)1つ | 25本(`db.maxOpenConns`、既定25) | レプリカそれぞれに25本(同じ値) |
| 有効なプラグイン1つ | 4本(プラグインの保存先。起動のときに開く。プロセスごと) | 0本 |
| バックアップのdaemon | 取るあいだ2本(snapshotを持つ接続と`pg_dump`)。戻すあいだも数本 | 0本 |
| `elythia migrate`/`backfill`などのコマンド | 動かしているあいだだけ | 0本 |

このほか、メンテナンスモードの判定や、プラグインの保存先のschemaを作るとき、バックアップの前の疎通の確認で、短い接続を1本ずつ張る。

- **プロセスを増やすと掛け算になる。** [Webと配送を別ノードに分ける](#web-と配送を別ノードに分ける)ときや、`MK_ONLY_QUEUE`/`MK_ONLY_SERVER`のプロセスを並べるときは、プロセスの数だけ25本(と、プラグインの分)が増える。例: Webと配送の2プロセスで、プラグインが3つなら、主のDBに`2 × (25 + 3 × 4) = 74`本(バックアップのdaemonを動かすなら、取るあいだはさらに2本)
- **超えたときのエラーは2つある。** superuserでないロールは、`max_connections`から予約の3本を引いた数(既定97)を超えると`remaining connection slots are reserved for roles with the SUPERUSER attribute`、100本に達すると`sorry, too many clients already`で失敗する。**同梱のcomposeでは、Elythiaは`POSTGRES_USER`(公式のimageではsuperuser)で繋ぐので、予約の3本もElythiaが使い切りうる。** そうなると、運営者が`psql`で入って調べることもできない。Elythiaの合計に一時的な接続を足しても、`max_connections`から予約の3本を引いた数(既定97)を超えないようにする(superuserでない専用のロールで繋げば、予約の3本は運営者に残る)
- 足りなくなるときは、`max_connections`を上げる(PostgreSQLの再起動が要り、1本ごとにメモリを使う)か、`db.maxOpenConns`を下げる。**レプリカ(物理レプリケーション)を使っているなら、レプリカの`max_connections`も主と同じかそれ以上にする**(下回るとレプリカが起動しない)。**上げるときはレプリカを先に、下げるときは主を先に変える。** 逆の順にすると、動いているレプリカは値の変更をWALで受け取った時点でWALの適用を止め、Elythiaが読みに行くレプリカが古い内容を返し続ける。`db.maxOpenConns`を下げると、混んでいるときにGoの側で接続の空きを待つ。多くは応答が遅くなるだけだが、期限のある処理では待っているあいだに時間切れになりうる

## Docker Compose (TCP)

最も簡単な起動方法。PostgreSQL、Redis、Elythiaの3サービスをTCPで接続する。

```bash
git clone https://github.com/Elythia-Network/elythia.git
cd elythia

# フロントエンドビルド (初回のみ、3-10分)
make e2e-frontend-build

# 起動
docker compose up -d

# http://localhost:3000 でアクセス
```

`.config/docker.yml.example` が Dockerfile に焼き込まれ、`docker-compose.yml` の DB/Redis 既定値と整合した状態で起動するため、**初期設定なしで `docker compose up` だけで動く**。

設定をカスタマイズしたい場合は example をコピーして編集 + volume mount で上書き:

```bash
cp .config/docker.yml.example .config/docker.yml
# .config/docker.yml を編集 (URL / mediaProxy / etc.)
# docker-compose.yml の volumes コメントを外す:
#   - ./.config/docker.yml:/app/.config/default.yml:ro
docker compose up -d
```

`docker-compose.yml`の構成:
- **app**: Elythiaコンテナ (ポート3000)
- **db**: PostgreSQL 18 Alpine
- **redis**: Redis 7 Alpine

ファイルストレージは`./files`にマウントされる。

> **注意**: コンテナは **UID/GID 991** (Misskey TS と同じ) で起動するため、ホスト側の `./files` ディレクトリは UID 991 が書き込めるパーミッションでなければならない。Misskey TS から移行する場合は既に 991 所有なのでそのままで OK。**今まで Elythia の旧 root 構成で運用していて初めて 991 化に追従する場合は、一度だけ `sudo chown -R 991:991 ./files` で所有権を揃える必要がある**。

## Docker Compose (bundled image / ビルド不要)

フロントエンドアセットを同梱した `bundled` イメージを pull するだけで起動できる。**フロントエンドのビルドもイメージのビルドも要らない。**

動かすだけならソースを clone する必要は無い。compose と設定のひな形だけを置いた
[`docker` ブランチ](https://github.com/Elythia-Network/elythia/tree/docker)を使う (数十 KB)。

```bash
git clone --depth 1 -b docker https://github.com/Elythia-Network/elythia.git mk
cd mk

mkdir -p files && sudo chown -R 991:991 files
docker compose up -d
```

更新は `git fetch --depth 1 origin docker && git reset --hard FETCH_HEAD` の後に `docker compose pull && docker compose up -d`。`docker` ブランチは更新のたびに履歴を持たない 1 コミットで作り直されるので、**`git pull` は使えない**。`reset --hard` はブランチのファイルへの手元の変更を捨てるので、手元の変更は `docker-compose.override.yml` に置く (詳しくはブランチの `README.md`)。

ソースを持っている場合は Makefile から同じことができる。

```bash
mkdir -p files && sudo chown -R 991:991 files

make image-up          # 起動 (docker-compose.image.yml)
make image-logs        # ログ
make image-down        # 停止
```

`url` を設定する場合は `.config/docker.yml` を用意し、`docker-compose.image.yml` の **`app` と `migrate` 両方**の volumes コメントを外す。マイグレーションは one-shot の `migrate` サービスが自動適用する。

手元の変更を反映したい場合は先にイメージを作る。

```bash
make image-build       # ghcr.io/elythia-network/elythia:bundled をローカルにビルド
```

ソースからビルドする従来の構成 (`docker-compose.yml` / `make docker-*`) はそのまま使える。こちらは置き換えではなく並立する選択肢。

### prebuilt imageについて

イメージは 2 種類ある。

| イメージ | 内容 | 用途 |
|---|---|---|
| `ghcr.io/elythia-network/elythia:bundled` | Goバイナリ + マイグレーション + [後始末バッチ](#後始末バッチ) + **フロントエンドアセット同梱** | pull して即起動 |
| `ghcr.io/elythia-network/elythia:latest` | Goバイナリ + マイグレーション + [後始末バッチ](#後始末バッチ) | アセットを別途用意する構成 |

`bundled` / `latest` は develop の最新を指す **可変タグ**。本番ではバージョンを固定する。**古い版に固定するときは、その版の compose を使う** (compose は同じ版の image の呼び方に合わせてある。2.0.0 で実行バイナリを `elythia` にまとめた、#3394)。

```bash
MK_IMAGE=ghcr.io/elythia-network/elythia:2.4.0-bundled docker compose up -d
```

**2.0.0 より前の版は、以前の置き場所 `ghcr.io/shiroha-a/mk` にある** ([タグの一覧](https://github.com/users/shiroha-a/packages/container/package/mk)。リポジトリを `Elythia-Network/elythia` へ移した 2.0.0 から、イメージの置き場所も変わった。#3394)。

リリースタグを push すると `<version>` と `<version>-bundled` が publish される
(`.github/workflows/docker.yml`)。過去のリリースを後追いで publish したい場合は
develop に対して dispatch し、タグを input で渡す。

```bash
gh workflow run docker.yml -f tag=1.1.0
```

> `1.0.0` に `-bundled` は存在しない。アセット同梱イメージは 1.1.0 で追加された機能で、
> 1.0.0 のツリーには `Dockerfile.bundled` が無いため。

同梱アセットは本体の `frontend/` を image の中でビルドしたもので (#3379)、**Elythia 独自のフロントエンド変更を含む**。

> **注意**: 下記のように upstream の `misskey/misskey` イメージからアセットをコピーする方法もあるが、その場合 **Elythia 独自のフロントエンド変更が失われる** (チャット・リバーシの連合が UI 上で「非対応」表示に戻る等)。drop-in 互換の検証目的でなければ `bundled` イメージを使うこと。

`ghcr.io/elythia-network/elythia:latest`等のprebuilt imageにはGoバイナリとマイグレーションSQLのみが含まれ、フロントエンドアセットは同梱されていない。prebuilt imageを使用する場合は以下の環境変数でアセットディレクトリを指定する必要がある:

- `MISSKEY_FRONTEND_DIR` — viteビルド出力
- `MISSKEY_FRONTEND_DIST_DIR` — dist出力 (locales, fonts)
- `MISSKEY_FRONTEND_EMBED_DIR` — embed 用の vite 出力。**既定は `MISSKEY_FRONTEND_DIR` の sibling として解決される**ので通常は不要。既定から外れた配置のときだけ指定する (指定を忘れると `/embed_vite/*` が 404 になる。dev モード以外では dev server へ proxy しない)
- `MISSKEY_SW_DIST_DIR` — service worker の出力。既定値の解決は embed と同じ
- `MISSKEY_TWEMOJI_DIR` — twemoji SVG
- `MISSKEY_FLUENT_EMOJI_DIR` — fluent-emoji (実績バッジ / 通知アイコン)
- `MISSKEY_CLIENT_ASSETS_DIR` — クライアントアセット
- `MISSKEY_STATIC_DIR` — 静的ファイル (favicon等。本家の `packages/backend/assets`、本体の `frontend/assets`)
- `MISSKEY_REPO_ASSETS_DIR` — 本家のリポジトリ直下の共通アセット (ai.png, banner等。本体の `frontend/repo-assets`)

TS版Misskeyのイメージからアセットをコピーすることも可能:

```dockerfile
FROM misskey/misskey:2026.12.0 AS misskey-assets
FROM ghcr.io/elythia-network/elythia:latest
COPY --from=misskey-assets /misskey/built /frontend
COPY --from=misskey-assets /misskey/packages/frontend/assets /client-assets
COPY --from=misskey-assets /misskey/packages/backend/node_modules/@misskey-dev/emoji-assets/built/twemoji /twemoji
COPY --from=misskey-assets /misskey/packages/backend/node_modules/@misskey-dev/emoji-assets/built/fluent-emoji /fluent-emoji
COPY --from=misskey-assets /misskey/packages/backend/assets /static
COPY --from=misskey-assets /misskey/assets /repo-assets
ENV MISSKEY_FRONTEND_DIR=/frontend/_frontend_vite_
ENV MISSKEY_FRONTEND_DIST_DIR=/frontend/_frontend_dist_
ENV MISSKEY_TWEMOJI_DIR=/twemoji
ENV MISSKEY_FLUENT_EMOJI_DIR=/fluent-emoji
ENV MISSKEY_CLIENT_ASSETS_DIR=/client-assets
ENV MISSKEY_STATIC_DIR=/static
ENV MISSKEY_REPO_ASSETS_DIR=/repo-assets
```

## Docker Compose (UDS)

本番向け構成。UNIX Domain Socketのみで通信し、TCPポートの露出を最小化する。

```
nginx:80 → /run/mkgo/mkgo.sock → Elythia → /var/run/postgresql + /run/valkey/valkey.sock
```

```bash
# フロントエンドビルド
make uds-frontend-build

# 起動
make uds-up

# 確認
curl -i http://localhost/
```

詳細は[UDSデプロイ](docker-uds.md)を参照。

## コンテナログの上限

配布する compose 3 つは、全サービスに **50 MB × 3 世代**の上限を掛けている
(`x-logging` アンカー)。1 サービスあたり最大 150 MB。

**`max-size` は decimal で読まれる。** json-file は `units.FromHumanSize` を使うので
`50m` は 50,000,000 バイト (= 47.7 MiB)。`50mib` と書いても同じで、MiB は表現できない。

**Docker 既定の `json-file` はローテーションしない。** 指定しないとコンテナが
動いているあいだログが増え続け、ディスクを埋める。

```bash
# 効いているか確認する
docker inspect <コンテナ名> --format '{{.HostConfig.LogConfig.Config}}'
# → map[max-file:3 max-size:50m]   効いている
# → map[]                          効いていない (作り直しが要る)
```

**既存のコンテナには効かない。** ログの設定はコンテナ生成時に固定されるので、
`docker compose up -d` で作り直すまで反映されない。上限を変えるときも同じ。

**この設定を初めて取り込む `up -d` は全サービスを作り直す。** 全部に同時に入る
ので config hash が全部変わる — DB も一度止まるので、通常のアップデートのつもりで
実行しないこと。

値を変えるなら compose の `x-logging` を書き換える。ホスト全体に掛けたいなら
`/etc/docker/daemon.json` の `log-opts` でもよいが、**compose 側の指定が優先される**。

**anchor はファイルローカル。** `-f` で override ファイルを重ねる運用をしている
場合、override 側で `*default-logging` は参照できない (`unknown anchor` で起動
できない)。override 側には値を直接書くこと。

## バイナリ直接実行

```bash
# 設定ファイルを example から複製 (初回のみ)
cp .config/default.yml.example .config/default.yml
# 必要に応じて .config/default.yml を編集

# ビルド
make build

# マイグレーション適用 (接続先は .config/default.yml から読む)
make migrate-up

# 起動
./built/elythia serve -config .config/default.yml
```

前提条件: Go 1.27+ (ビルド時)、PostgreSQL 18推奨 (16以降で動作、CI検証は18)、Redis 7+。libwebp (`libwebp.so.7`。Debian / Ubuntu は `libwebp7`、Alpine は `libwebp`) があると画像の処理が速くなる (下の「WebP のエンコード」)。

設定ファイルの詳細は[設定リファレンス](configuration.md)を参照。

### WebP のエンコード (libwebp、#4468)

アップロードした画像の webpublic とサムネイル、メディアプロキシの変換は WebP で出力する。このエンコードは、**libwebp を読めればそれを、読めなければ WASM に組み込んだ libwebp を使う**。形式と設定 (quality・method) は同じで、違うのは速さ (3000x2000 の写真を webpublic の 2048x1365 に縮めたもののエンコードで、約 290ms → 76ms。libwebp 1.3.2 で実測)。出力のバイト列は、libwebp の版によって少し変わる。

- **公開している image (`Dockerfile` / `Dockerfile.bundled`) は libwebp を入れてある。** 実行環境は `gcr.io/distroless/base-debian13` (glibc) で、libwebp は Debian 13 のパッケージから入れている。image のビルドの中で、実行環境から libwebp を読めることを確かめている (読めなければビルドが落ちる)。#4468 より前の image は `distroless/static` で、エンコードも WASM だった
- **どちらを使っているかは、起動のログで分かる。** `starting Elythia server` の行の `webpEncoder` が `libwebp 1.5.0` のようなら libwebp、`wasm (...)` なら WASM で、括弧の中に読めなかった理由が出る
- **自分でビルドするときは、`make build` が公開する image と同じ build tag (`nodynamic webpnative`) を付ける。** バイナリは静的ではなく、libc の動的リンカを要る (`CGO_ENABLED=0` のままでよい。libwebp は cgo を使わずに開く)。tag を付けずに `go build` したバイナリは、エンコードも WASM で動く
- **libwebp が使うメモリは Go の heap の外にある。** 1 回のエンコードで十数 MB を C の側で確保して返す。`GOMEMLIMIT` はこの分を数えないので、コンテナのメモリの上限はその分の余裕を見る
- **ネイティブで動くのはエンコードだけ。** 外から来た画像 (リモートのファイル、メディアプロキシが取ってくる画像) のデコードは、これまでどおり WASM と pure Go で行う。エンコードに渡すのは Elythia がデコード・縮小した画素だけなので、外から来たバイト列を libwebp が読むことは無い

## データ整合性チェック (fsck)

非正規化カウンタが実データとずれていないかを検査する。

```bash
./built/elythia fsck -config .config/default.yml        # 検査のみ (既定)
./built/elythia fsck -config .config/default.yml -fix   # カウンタを直す
```

```
  カウンタのずれ: 1343 件
    user.followersCount      1 件
    user.notesCount          1342 件 (集めたのは先頭の 1000 件)

    user.followersCount  id=9xk2a1b3c4  記録 7 → 実際 0
    user.notesCount  id=9xk2a1b3d0  記録 41 → 実際 42
    user.notesCount  id=9xk2a1b3d1  記録 41 → 実際 42
    user.notesCount  id=9xk2a1b3d2  記録 41 → 実際 42
    user.notesCount  id=9xk2a1b3d3  記録 41 → 実際 42
    ... 他 1338 件

  修正するには -fix を付けて再実行してください。
```

**既定は読み取り専用**で、`-fix` を付けたときだけ書き戻す。ずれがあれば exit 1 を返す
(`-fix` で全部直せば 0)。

**集めるのは種類ごとに先頭の 1000 件まで** (id の順)。内訳の件数は上限とは別に数えた総数で、
上限を超えた種類には「集めたのは先頭の N 件」と付く。`-fix` が直すのも集めた分だけなので、
上限を超えていれば「残りの N 件は、もう一度 -fix を付けて実行すると直します」と出て exit 1 を
返す。残りが無くなるまで繰り返す。

実件数で上書きするカウンタは、検査してから書き戻すまでの間に値が変わっていれば書かない
(サーバーを動かしたまま流しても、その間の増減を消さない)。書かなかった分も「残りの N 件」に数える。

### 検査するもの

カウンタは数え方で 2 種類に分かれる (#3927)。

| 対象 | 突き合わせ先 | 報告するずれ | `-fix` |
|---|---|---|---|
| `user.followersCount` / `followingCount` | `following` の件数。相手が移行済み (`movedToUri` がある) の行は数えない。移行済みの利用者自身は検査しない | 大きい・小さいの両方 | 実件数で上書き |
| `note.repliesCount` | `note.replyId` の件数 (列は smallint なので 32767 で頭打ち) | 大きい・小さいの両方 | 実件数で上書き |
| `note.clippedCount` | `clip_note` の件数 (列は smallint なので 32767 で頭打ち) | 大きい・小さいの両方 | 実件数で上書き |
| `note.pageCount` | ページの content が参照する件数 (同上) | 大きい・小さいの両方 | 実件数で上書き |
| `user.notesCount` | `note.userId` の件数 | 記録が小さいときだけ | 実件数まで上げる (下げない) |
| `note.renoteCount` | `note.renoteId` の件数のうち、対象の作者自身のリノートと bot のリノートを除いたもの (引用は数える。列は smallint なので 32767 で頭打ち) | 記録が小さいときだけ | 実件数まで上げる (下げない) |
| 孤児行 | 存在しない user を参照する `note` / `drive_file` / `following` | 件数 | 消さない |

これらのカウンタは増減で維持されており、増減はベストエフォート (戻り値を捨てる呼び出しが
ある) なので失敗すればそのままずれる。

**`notesCount` と `renoteCount` は増えるだけの値**で、行の件数と一致しないのが正常。本家は
`notesCount` を投稿のたびに増やして削除では減らさず (`NoteCreateService.incNotesCountOfUser`。
`NoteDeleteService` が減らすのは instance の `notesCount` だけ)、`renoteCount` は対象の作者でも
bot でもない人のリノートでだけ増やして削除では減らさない。Elythia も同じ条件で増やす。そのため
記録が実件数より大きいのは消した投稿やリノートの分で、`fsck` は記録が小さいとき (増やすのに
失敗した分) だけを報告し、`-fix` も上げるだけにする。

- **Elythia は受信した `Undo(Announce)` で `renoteCount` を 1 減らす** (本家との意図的な乖離。
  [divergence/security.md](divergence/security.md))。このときはリノートの行も消すので、記録と
  実件数が同じだけ下がり、「記録が小さい」とは出ない
- **リノートした後に、リノートした人が bot になった・bot をやめたときは、本家の値と合わない。** 判定は今の
  `isBot` で行い、リノートしたときの `isBot` は DB に残らないため。bot のときのリノートを後から
  数える側 (bot をやめた) は「記録が小さい」と出て、`-fix` で足される
- **リモートの利用者の `notesCount` も検査する。** 本家はリモートの投稿の受信でも増やし、Elythia も
  #3928 から取り込みで増やす。それより前に取り込んだ投稿の分は数えていないので「記録が小さい」と
  出て、`-fix` で取り込んだ件数まで上がる。`users/show` では元のサーバーの値に差し替えるので (#943)、
  ここで上げた値が出るのは `ap/show`・`users/search` など、差し替えない場所

**#3927 より前の版で `fsck -fix` を流したことがある DB** では、`notesCount` が消した投稿の分だけ
下がり、`renoteCount` が作者自身のリノートと bot のリノートを含めた行の件数 (消えたリノートの分は
引いた値) に書き換わっていることがある。どちらも今の版が数える実件数以上の値なので、今の版の
`fsck` では「ずれ」として出ず、元の値にも戻せない (元の値は DB に残らない)。

**移行したアカウントが絡むフォローは数えない。** 本家も Elythia も、どちらかが移行済みのフォローでは
カウントを増減せず、移行のときに旧アカウントのローカルのフォロワーとフォロー先のカウントを
1 ずつ減らす (行は残す)。
`fsck` の実件数は、本家が移行済みの相手とのフォローを解除するときに数え直す式と同じ。

移行のときに減らす相手は限られるので、本家でも次の場合は記録が大きいまま残り、`fsck` が
「大きい」と報告する。`-fix` で下げる値は本家が解除のときに数え直す値と同じなので、直してよい。

- 旧アカウントにローカルのフォロワーが 1 人もいない (減らす処理そのものを飛ばすので、旧アカウントの
  フォロー先の `followersCount` も減らない)
- 旧アカウントをフォローしていたのが proxy アカウント (減らす相手から除く)
- ローカルの旧アカウントをフォローしていたリモートの利用者 (減らすのはローカルのフォロワーだけ)

**`-fix` は負荷の低い時間に流す。** 上書きするカウンタ (`followersCount` / `followingCount` /
`repliesCount` / `clippedCount` / `pageCount`) は検査した時点の件数で書き戻すので、検査から
書き戻すまでの間に起きたフォローや返信の増減を失う。

### 孤児行は自動削除しない

**報告に留める。** カウンタは元データから導けるので `-fix` で直せるが、**削除した行は
復元できない**。影響を確認した上で手動で対応する。

### 途中から維持し始めたカウンタ

`note.clippedCount` は #1768 から、`note.pageCount` は #3293 から維持している。それより前に
クリップした行はカウンタが 0 のまま残っているので、`-fix` で実件数に直せる。**リモートノートの
掃除の保護条件に使われる** (0 だと期限を過ぎたときに消える)。`pageCount` は migration `000107` が
増やす向きに埋めるので、`-fix` で直るのは参照が無いのに値が残っている行 (下げる向き) だけ。

**クリップを消すと平常時にもずれが出る。** クリップの削除 (利用者の削除による削除を含む) では、
本家と同じくカウンタを減らさないので、保存値が実件数より大きく残る。`-fix` で下げてよいが、
下げるとクリップが消えたリモートノートは掃除の対象に戻る (本家では残り続ける)。

## 設定の実効値を確認する

```bash
./built/elythia config-dump -config .config/default.yml
```

**サーバーを起動しない**ので、DB / Redis に繋がらない状態でも使える。

出力は「設定値」(YAML + 環境変数 + 既定値を畳んだ結果) と「実効値」(設定値そのもの
ではないが実際に効く値) の 2 部構成。**後者が要点**で、設定ファイルを読んだだけでは
分からないものを出す。

実際の出力から抜粋 (`deliverJobConcurrency: 4` / `deliverJobPerSec: 100` の場合)。
**値と説明文は実出力そのままだが、行は間引いて桁は詰めてある** — worker 行と
stuck 検出行は全キュー分出るほか `frontend 配信元` / `maxFileSize` などもあり、
実際の桁幅は一番長いキュー名に揃うので広い。

```
実効値
  process role            both   (1 プロセスで HTTP とジョブの両方を担う)
  worker: deliver         4   (明示指定)
  worker: inbox           16   (既定値)
  rate: deliver           100 jobs/sec   (queue 全体の上限。worker 数を増やしても変わらない)
  stuck 検出: export       無効   (隔離は無効 (長い batch job が正常なキュー、または queueStuckWorkerSeconds が負値)。ただし handler の期限による漏れは最大 6 本まで許容し、達すると worker を 0 にする)
  stuck 検出: inbox        30m0s   (超過した worker は勘定から外して差し替える。実 worker 数は最大 32 本 (放棄した handler と共用の枠))
  handler 期限            1h0m0s (既定)   (batch 系 task type (export / cleanRemoteFiles / deleteAccount 等) は対象外)
  redis pool (job queue)  80   (poolSize 未指定時の自動サイジング結果 (stuck 検出の許容ぶんを含む))
```

`redis pool` は「worker 総数 + 隔離の許容ぶん + 余裕」と `10 x GOMAXPROCS` の
大きいほうになる。この構成では前者が 80 なので **8 コア以下ではどのコア数でも
80** で、9 コア以上から `10 x GOMAXPROCS` 側が効く (実測: 9 コアで 90、
16 コアで 160)。

キューまわりは設定ファイルを読んだだけでは効く値が分からないものが多い。
worker 数は既定値がキューごとに違い、`stuck 検出` は**キューごと**・
`handler 期限` は**task type ごと**に対象外があり、実 worker 数の上限は隔離ぶんを含めて設定値を
超えうる ([#2657](https://github.com/Elythia-Network/elythia/issues/2657) /
[#2658](https://github.com/Elythia-Network/elythia/issues/2658))。**自分のインスタンスで
実際にいくつになっているか**はここでしか分からない。

パスワード・鍵・proxy の認証情報はマスクされる。設定の有無だけは分かるようにしてある
(未設定と設定済みの区別は診断に要るため)。

## セルフ診断 (doctor)

構成の詰まりを一括で検査する。**サーバーが起動していなくても回せる**ので、新規構築時に
まず走らせると早い。

```bash
./built/elythia doctor -config .config/default.yml
```

```
  ok    config.url   https://example.com
  ok    config.consistency 効いていない設定は無い
  ok    database     接続 ok / migration version 222
  ok    database-health dead tuple と VACUUM に問題なし (122 テーブル)
  ok    pg-stat-statements 使っていない (shared_preload_libraries に無い)
  ok    root user    meta.rootUserId 設定済み
  ok    redis        接続 ok
  ok    cron-jobs    14 件の定期処理が予定どおり動いている
  ok    relays       購読しているリレーは無い
  FAIL  webfinger    status 403 (連合が無効)
        インスタンス設定の `federation` が `none` になっている。連合するなら管理画面で有効にする
  ok    nodeinfo     elythia 2.4.0
  warn  actor        assertionMethod (Ed25519) が無い
        RSA だけでも連合できる。Ed25519 を公開すると対応実装との署名検証が軽くなる
  ok    tls          証明書の残り 68 日
```

FAIL があれば exit 1 を返すので、デプロイスクリプトの検証段に組み込める。
warn は「見ておくべき」であって「壊れている」ではないため exit code には影響しない。

### 何を見ているか

| 検査 | 内容 |
|---|---|
| `config.url` | 絶対 URL か、https か |
| `config.consistency` | 起動はするが効いていない設定が無いか (警告だけ、#3056)。効いていない `MK_*`、`meilisearch.host` の無い `meilisearch`、不明な `fulltextSearch.provider`、ループバック以外の `http` の `url` を見る。判定は[効いていない設定の警告](configuration.md#効いていない設定の警告-3056)。doctor は doctor を実行した環境の変数を見る (サーバーと同じコンテナで実行する) |
| `database` | 接続と、`schema_migrations` が同梱マイグレーションに追いついているか。fork の系列 (`migration/local/`) を同梱しているときは `schema_migrations_local` も見る ([fork の独自 migration](fork-migrations.md#doctor)) |
| `database-health` | dead tuple が溜まった表や、VACUUM されていない表が無いか (警告だけ) |
| `pg-stat-statements` | `pg_stat_statements` の読み込みと拡張が食い違っていないか (警告だけ。[pg_stat_statements](#pg_stat_statements-重い-sql-を測る)) |
| `root user` | `meta.rootUserId` が設定されているか。**未設定だと root 判定が効かず**、`admin/accounts/create` の初回セットアップ判定がローカル利用者数のガードだけに依存する状態になる。指名し直すには DB を直接更新する (`update-meta` は `rootUserId` を受け付けない) |
| `redis` | 接続 |
| `cron-jobs` | 定期処理 (cron) が止まっていないか、最後の回が失敗していないか (警告だけ、#3050)。queue を回すプロセスが Redis に書いた記録を読む。最後に始めた時刻 (一度も走っていなければ登録した時刻) から 2 回分の予定と 1 分を過ぎても始まっていないものを、止まったと見る。1 回の遅れは、長い処理や再起動で普通に起きるので警告にしない。cron の一覧が無いとき (queue を回すプロセスが起動していない) も警告にする。最後の実行は管理画面の「ジョブキュー」の「定期処理」で見られる |
| `relays` | 購読している (accepted の) リレーから届いているか (警告だけ、#3059)。最後に受け取った時刻・承認された時刻・数え始めた時刻のうち最も新しいものから 7 日を過ぎても何も届いていないリレーを警告にする。queue を回すプロセスが Redis に書いた記録と、DB のリレーの一覧を読む。数え始める前 (queue を回すプロセスが一度も起動していない) は skip。受信の内訳は管理画面の「リレー」で見られる |
| `webfinger` | **公開 URL 経由**で `acct:instance.actor@<host>` が引けるか |
| `nodeinfo` | discovery から本体まで辿れるか |
| `actor` | `application/activity+json` で返るか、`publicKey` / `assertionMethod` が載っているか、`id` の host が `url` と一致するか |
| `tls` | 証明書の残り日数。期限切れや、検証できない証明書 (ホスト名の違い、中間証明書の配信漏れなど) は FAIL |

**要点は「内部から叩かない」こと。** リバースプロキシの転送漏れは内部からは正常に
見えるので、必ず `url` の外形 URL 経由で確かめる。

管理画面からは `admin/self-check` で同じ検査を実行できる (moderator 以上)。

## Web と配送を別ノードに分ける

既定では 1 プロセスが HTTP とジョブキューの両方を担う。連合配送のバースト負荷を
ユーザー向けレイテンシから切り離したい場合や、配送だけ独立にスケールさせたい場合は、
**環境変数で役割を分けられる** (upstream Misskey と同じ `MK_ONLY_SERVER` /
`MK_ONLY_QUEUE`)。

```bash
# Web ノード: HTTP を提供し、ジョブは積むだけで処理しない
MK_ONLY_SERVER=1 ./built/elythia serve -config .config/default.yml

# 配送ノード: ジョブを処理する。API は生えない
MK_ONLY_QUEUE=1 ./built/elythia serve -config .config/default.yml
```

**設定ファイルは両ノードで同じものを使う。** 同じ DB・同じ Redis を向けていることが
前提で、特に `redisForJobQueue` がずれていると Web が積んだジョブを配送ノードが永久に
拾わない。

**同じホストで複数のプロセスを動かすときは、listen の先をプロセスごとに分ける。**
「同じ設定ファイル」は DB と Redis の向き先の話で、`port` / `socket` まで同じにすると
2 つ目以降のプロセスが listen できない。配送ノードも `/healthz` のために listen する
([下](#各ノードが担うもの)) ので、Web と配送を同じホストで動かす場合や、配送を 2 つ以上
動かす場合も当たる。`port` / `socket` は、設定ファイルはそのままにして環境変数で上書きできる。

```bash
# 同じホストで Web と配送を動かす例 (配送側の port だけを変える)
MK_ONLY_SERVER=1 ./built/elythia serve -config .config/default.yml
MK_ONLY_QUEUE=1 MK_PORT=3001 ./built/elythia serve -config .config/default.yml
```

UNIX ソケットで待ち受けている (`socket`) なら、`MK_SOCKET` でプロセスごとに別の path に
する。**同じ path のままだと、後から起動したプロセスが先のプロセスのソケットファイルを
消して listen し直す** (古いソケットを消してから listen する作りのため。先のプロセスは
動き続けるが、その path では受けなくなる)。帰結は次の 2 つで、どちらも終了コードには
出ない。

- Web と配送で path が同じだと、後から起動した方が path を持つ。配送ノードが持つと、
  nginx からの要求は `/healthz` 以外すべて 404 (メンテナンス中は 503) になり、サイト全体が落ちて見える
- 先のプロセスが止まると、そのときに path を名前で消すので、後のプロセスのソケット
  ファイルも消える。後のプロセスは動いたまま、どこからも受けなくなる

`pidFile` を設定しているなら、2 つ目以降のプロセスはそれも別の path にするか外す。同じ
path だと、生きている先のプロセスを指しているので `another instance appears to be running`
で起動を拒む (終了コード 1、#497)。設定ファイルに `pidFile` が書いてあれば `MK_PIDFILE` で
別の path に上書きできる。空にしても外せないので、外すならプロセスごとの設定ファイルを分ける。

**listen できないと `elythia serve` は終了コード 1 で終わる (#3633)。** 以前は
listen に失敗してもログを出して動き続け、配送ノードなら配送も続けていた。今は
`Restart=always` の systemd ([例](#systemdユニット例)) や、host network で
`restart:` を付けたコンテナでは、listen の先が重なったまま再起動を繰り返し、その間の
配送はほぼ止まる。ログの `server error` に listen の失敗 (`address already in use`
など) が出ていたら、上のとおりプロセスごとに分ける。コンテナごとに network namespace が
分かれる通常の compose では、TCP の port は重ならない (UNIX ソケットを置くディレクトリを
複数のコンテナで共有しているなら、path は重なる)。

`redisForPubsub` などの `redisFor*` は**役割の指定ではない**。あれは用途ごとの Redis
接続先で、Web ノードも `redisForJobQueue` を読んで enqueue する。

### 各ノードが担うもの

| 処理 | Web (`MK_ONLY_SERVER`) | 配送 (`MK_ONLY_QUEUE`) |
|---|---|---|
| HTTP API / フロントエンド / WebSocket | ○ | — |
| ジョブの enqueue | ○ | ○ |
| ジョブの処理 (deliver / inbox 等) | — | ○ |
| cron (chart 集計 / 期限切れ prune 等) | — | ○ |
| worker の auto-scale | — | ○ |
| `serverStats` / `queueStats` の配信 | ○ | — |
| chart のメモリバッファ flush | ○ | ○ |

配送ノードは `/healthz` だけ応答する (`enableMetrics` が真なら `/metrics` も)。
これにより `./built/elythia healthcheck` と Dockerfile の healthcheck が
**どちらのノードでもそのまま使える**。

なお `elythia healthcheck` は `127.0.0.1:<port>` を叩くので、`socket` で UDS 運用している
場合は role に関係なく使えない (従来からの制限)。

### 注意

- **両方を同時に指定するとエラーで起動しない。** 矛盾した設定を黙って片方優先で
  流すと「配送が動かない」形で後から気付くことになるため
- 管理画面の `serverStats` は **Web ノードのホスト**の値しか出ない。配送ノードの
  CPU / メモリは別途 Prometheus (`enableMetrics`) 等で見る
- 配送ノードを 0 台にすると**ジョブが処理されない**。最低 1 台は必要
- **プロセスごとのキャッシュは Redis の pub/sub (`redisForPubsub`) で揃える。**
  例えばノートやユーザーに載せる絵文字 URL の解決 (#3383) は各プロセスのメモリに
  持ち、リモート絵文字の作成・更新は配送ノードの受信処理で起きる。書いたプロセスが
  `internal:emojiCacheInvalidated` を publish し、他のプロセスは該当する絵文字だけを
  落とす。publish は書き込みとは別の goroutine から行い、送り切れずに 1024 件
  溜まったら「全体を落とす」1 件に畳む (受信処理を Redis の応答待ちで止めない)。
  停止時は溜まっている分を最大 2 秒かけて送ってから止まる (締め切りの直前に送り始めた 1 件は、自分の 2 秒の timeout まで続くので、最悪で約 4 秒)。
  **通知が届かない場合の上限は TTL** で、絵文字の更新・削除は 10 分、「その絵文字は
  無い」は 1 分残りうる。該当するのは、送る側が Redis の再接続中などで publish に
  失敗した場合、停止処理の 2 秒で送り切れなかった場合と送信側が止まった後の書き込み
  (停止中にまだ走っている受信ジョブなど)、DB を直接書く後始末バッチ
- 同じ形で全プロセスへ伝えているキャッシュと、その event (`internal:` の後ろの名前) は次のとおり。
  通知が届かない場合の上限は、どれもそれぞれのキャッシュの TTL になる。自分の通知の
  扱いは 2 通りある。`metaUpdated`・`federationRulesUpdated`・`antennaUpdated`・`userWebhookUpdated` は送信元を
  載せず、書いたプロセスも自分の通知を受けて捨て直す。それ以外 (`rolesUpdated`・
  `relationCacheInvalidated`・`emojiCacheInvalidated` と #3664 の 5 つ) は送信元の id を
  載せ、書いたプロセスは publish の前に自分のキャッシュを捨て、自分の通知は受け流す

  | キャッシュ | event | 通知が届かないときの上限 (TTL) |
  |---|---|---|
  | meta (`/api/meta` の応答と captcha を含む) | `metaUpdated` | 5 分 |
  | 連合のルール | `federationRulesUpdated` | 5 分 (読み直しの周期) |
  | ロールとポリシー | `rolesUpdated` | 5 分 |
  | アンテナ | `antennaUpdated` | 1 分 |
  | 利用者の有効な webhook (#4218) | `userWebhookUpdated` | 1 分 |
  | ミュート・ブロック・フォローの一覧 | `relationCacheInvalidated` | 1 分 |
  | 絵文字 | `emojiCacheInvalidated` | 上の項目 |
  | 利用者 (user / profile / URI) | `userCacheInvalidated` | 5 分 |
  | アバターのデコレーション (catalog と絵文字由来) | `avatarDecorationCacheInvalidated` | 30 秒 |
  | インスタンスの停止判定 (配送の可否) | `instanceSuspendCacheInvalidated` | 5 分 |
  | 承認済みの relay の一覧 | `relayCacheInvalidated` | 10 分 |
  | 認証 (token から利用者を引いた結果) | `authCacheInvalidated` | 30 秒 |

  下の 5 つは #3664 で足した。それまでは書いたプロセスでしか捨てず、例えば管理画面で
  インスタンスを停止しても、配送ノードは最大 5 分その相手へ配送を続けていた。
  この 5 つと `emojiCacheInvalidated` は、受け側の待ち行列 (トピックごとに 1024 通) が
  溢れて通知を捨てたときと、受け側の購読の接続を繋ぎ直したとき (#4295) も、その
  キャッシュを丸ごと捨てて埋める (捨てる呼び出しはトピックごとに同時に 1 つで、
  呼んでいる間や直後に捨てた分は、前の呼び出しから 200 ミリ秒以上空けてもう 1 回。
  溢れが続いても、捨てる回数は 1 秒に数回まで)。繋ぎ直したときは、新しい接続で購読が
  効いてから捨てる (先に捨てると、繋ぎ直すまでの通知の分が、読み直したキャッシュに
  古いまま残りうる)。書き込みは通るのに応答が返らない購読の接続 (半開き) は go-redis
  が繋ぎ直さないので、待機中も 30 秒ごとに確かめる (その間に Redis から何か届いていれば
  送らない)。2 秒のうちに応答が無いのが 2 回続いたら、購読ではない通常の接続で Redis に
  PING を送り、それに応答したうえで、もう一度送った確認にも購読の接続が応答しないときだけ
  接続を作り直す。PING にも応答しないときは Redis 自体が詰まっている (`CLIENT PAUSE`、
  重い処理、瞬断) ので作り直さず、30 秒後に確かめ直す (接続が生きていれば、詰まりが
  解けた後にそのまま届く)。気付くまでは最大で約 36 秒 (30 + 2 × 3 秒と PING の 1 往復) で、
  その間は `stream:` の配信も止まる。作り直した接続も応答しないときは、次に作り直すまでの
  間隔を 30 秒、60 秒と倍にしていき、5 分を上限にする (作り直しは続ける。購読の接続が
  応答したら元に戻す)。
  絵文字由来のデコレーションは絵文字の一覧のキャッシュから作るので、
  `emojiCacheInvalidated` を受けたプロセスは、ローカルの絵文字に関わる通知では絵文字の
  キャッシュを捨てた後にデコレーションの map も捨てる (読めない通知・溢れでは両方)。
  認証の event は捨てた利用者の ID だけを載せ (token も hash も載せない)、受けた
  プロセスはその利用者の分を全部捨てる。
  **利用者の event は書き込みの頻度が高い** (リモートの投稿を受けるたびに投稿者の
  `notesCount` を数え直すなど、`CachedUserRepository` を通る書き込み 1 回で id を
  1 つ捨てる)。そのため絵文字と同じく publish を別の goroutine から行い、送っている
  間に溜まった id を 1 通 (最大 256 件) にまとめ、4096 件溜まったら「全体を捨てる」
  1 通に畳む。まとめる間隔は置かないので、通数は捨てた回数 (書き込み 1 回につき
  1 回、利用者を作るときは id と URI で 2 回) を超えず、Redis の 1 往復あたり 1 通を
  超えない。1 通の本文は id 1 つなら 62 バイト (送信元の id と捨てる id がどちらも
  16 文字のとき)
- **更新は配送ノードを先に行う。** AP の配送ジョブは署名鍵を payload に載せず
  `signerUserId` から配送時に引く形になっている。Web ノードだけを新しくすると、
  新しい形のジョブを古い配送ノードが受け取り、鍵を取り出せない。**古いノードは
  それを「PEM が壊れている」と判断してリトライせずに 1 回で failed にする**ので、
  更新の間に積まれた配送は自動では戻らない。逆順 (配送ノードが新しく Web
  ノードが古い) は問題ない — 新しい配送ノードは payload に鍵があればそちらを
  使う。**単一プロセス構成では producer と worker が同じなので影響しない**

## メンテナンスモード

重い migration や DB の作業の間、**全プロセスに DB への接続を手放させる**モード (#3463)。
プロセスは止めず、listener だけを残してメンテナンスの応答を返す。抜けると、各プロセスが
DB に繋ぎ直し、サーバーの中身 (キャッシュ・購読・ジョブの worker など) を作り直す。
**設定ファイルは読み直さない** (起動時に読んだものを使い回す。[configuration.md](configuration.md#設定ファイル))。

状態は Redis (`redis` の接続先) のキー `elythia:maintenance` に置く (`redis.prefix` を設定していれば、その後ろに `:` を挟んで付く)。
**Redis の `maxmemory-policy` は `noeviction` か `volatile-*` にする。** `allkeys-*` だとメモリが
足りなくなったときに状態のキーが追い出され、メンテナンスが勝手に終わる。`allkeys-*` のときは
`serve` の起動時と `maintenance enter` が警告を出す (CONFIG を受けない Redis では確かめない)。全プロセスが
これを見る (pub/sub の通知と、周期の読み直し) ので、Web と配送を分けた構成
([前節](#web-と配送を別ノードに分ける)) でも、複数の Web ノードでも、まとめて入って抜ける。

読み直しの周期は、メンテナンス中 (状態がある間) と、プロセスが通常どおり動いていない間は 2 秒、
それ以外は 10 秒 (#3592)。通知の購読が切れている間と、報告の書き込みに失敗した間も 2 秒になる。入るときは通知で即座に気付くので、10 秒は通知を取りこぼしたプロセスが
気付くまでの上限になる。各プロセスの報告 (`status` に出るもの) は 30 秒で消えるので、落ちた
プロセスの報告は最大 30 秒残り、その間は判定役がそのプロセスを待つ。版を上げた直後に旧版のプロセスが
報告を消さずに落ちた (`SIGKILL` など) ときは、その間、バックアップから戻す操作が版の不一致で断られる。

```bash
# 入る。DB への接続が 0 になって held になるまで待つ (既定 2 分)
./built/elythia maintenance enter -config .config/default.yml -reason "DB の作業"

# 状態、DB に残っている接続、各プロセスの報告を見る
./built/elythia maintenance status -config .config/default.yml

# held になるまで (resuming なら抜け終わるまで) もう一度待つ
./built/elythia maintenance wait -config .config/default.yml

# 抜ける。全プロセスが元どおり動くのを確かめてから状態を消す (既定 2 分)
./built/elythia maintenance exit -config .config/default.yml
```

判定に使う設定 (`maintenance.maintenanceDb` / `maintenance.drainTimeout`) は [configuration.md](configuration.md#メンテナンスモード-maintenance) にある。

各プロセスのログには、止めるときと作り直すときの段ごとの時間が出る (#3802)。入るときは`maintenance: drained`の`drain` (処理中のリクエストを待った時間)・`stopBackground`・`closeDB`、抜けるときは`maintenance: serving again`の`openDB`・`construct` (組み立て)・`startBackground`。作り直しに失敗したときの`maintenance: failed to build a new server generation; will retry`にも`openDB`・`construct`・`startBackground`が出る (走らなかった段は0)。起動したときの組み立ては`server generation built`に出る (メンテナンス中に起動したときは、抜けるときに組み立てるので`maintenance: serving again`に出る)。

### 入るときに起きること

1. 新しいリクエストへの応答を、メンテナンスの応答に切り替える
2. 処理中の HTTP リクエストが終わるのを待つ (上限 30 秒)
3. streaming の接続を close code 1012 で閉じる。本家のクライアントは自分で繋ぎ直す
4. ジョブの worker・cron・chart の保存の処理を止める (chart のメモリ上の集計は DB へ書いてから止まる)
5. DB の接続を閉じる (read replica とプラグインのストレージの接続も含む)

2・4・5 の待ちはそれぞれ最大 30 秒なので、1 つのプロセスが手放すまでに最大 90 秒ほど掛かる。
`enter -wait` の既定 (2 分) はそれより長くしてある。

### held になる条件

**held にしてよいかは、PostgreSQL に問い合わせて決める。** 各プロセスの報告は「まだ待つ理由」を
足すだけで、報告が消えても held の根拠にはしない。決めるのは「判定役」で、Redis のロック
(`elythia:maintenance:judge`) を取った 1 つがなる。本体の各プロセスと、待っている間の
`elythia maintenance enter|exit|wait` が候補になるので、受けたプロセスが落ちても、ほかのプロセスが
引き継ぐ。

判定役は、次の 2 つが同じ 1 回の判定の中で成り立ったときだけ、状態を `held` にする。

1. 生きている報告に、`drained` でないもの (`starting`・`running`・`draining`・`resuming`・
   `resume_failed`) が無い。起動の途中のプロセスは、状態を読む前に `starting` を報告するので、
   DB を開く前でもここで待つ
2. メンテナンス用の DB (`maintenance.maintenanceDb`、既定 `postgres`) から `pg_stat_activity` を
   見て、対象の DB (`db.db`) に判定役以外の接続が 1 つも無い。autovacuum は数えない。
   `dbReplications` を有効にしていれば、各 replica でも同じように数える

```sql
-- 判定役が数えているもの (メンテナンス用の DB から)
SELECT pid, usename, application_name FROM pg_stat_activity
WHERE datname = '<db.db>' AND pid <> pg_backend_pid() AND usesysid IS NOT NULL;
```

本体の接続には `application_name` (`elythia/<role>/<host>-<pid>-<乱数>`) が付いている。乱数は起動ごとに
変わり、`host` は PostgreSQL が残す 63 バイトに pid と乱数が収まるよう切り詰める。

- **`maintenance.drainTimeout` (既定 30 秒) を過ぎても接続が残っていたら、手放すと報告している
  プロセスの接続だけを切る。** 時間はプロセスごとに、判定役がそのプロセスの `draining` / `drained` を
  初めて見たときから数える (通知を取りこぼして手放し始めるのが遅れたプロセスも、猶予が縮まない。#3592)。切るのは、`application_name` の `<host>-<pid>-<乱数>` (起動ごとに乱数を付けたプロセスの ID) が報告と一致し、その
  報告が `drained` (または上限を過ぎても `draining`) で、判定役と同じ DB のユーザーの接続。見捨てた
  ジョブや、止める途中で上限に達したプロセスが掴んでいる接続にあたる。切った接続は `status` に出る。
  手放す途中で落ちて報告が消えたプロセスも、判定役がそのメンテナンスの間に一度 `draining` /
  `drained` と見ていれば、同じように切る (判定役が入れ替わると、この記憶は引き継がれない。数え始める
  時刻も新しい判定役が見たときからになり、その分だけ切るのが遅れる (安全側))
- **それ以外の接続は切らない。** 運営者の `psql` のほか、報告の無いプロセスや `running` のプロセスの
  Elythia の接続も切らない (Redis に繋がらずメンテナンスに気付いていないプロセスは、切ってもすぐに
  繋ぎ直す)。held にせず、残っている接続を `status` に出して待ち続ける。その接続を閉じるかプロセスを
  止めれば、次の判定で held になる
- 判定役が切らない接続を手で切るときは、`status` に出た `application_name` をそのまま使う。
  落ちたノードの接続が残っている場合などにあたる。動いているプロセスの接続を切ると、すぐに
  繋ぎ直されるので、先にそのプロセスを止める

  ```sql
  -- メンテナンス用の DB から。'<db.db>' と application_name は status の出力から写す
  SELECT pg_terminate_backend(pid) FROM pg_stat_activity
  WHERE datname = '<db.db>' AND application_name = 'elythia/server/<host>-<pid>-<乱数>';
  ```
- `enter -wait` の上限を過ぎたら、状態は `entering` のまま 1 で終わる。判定は本体の各プロセスが
  続けるので、後で `status` を見るか、`wait` で待ち直す
- 判定役が 1 つもいない (本体が動いておらず、CLI も待っていない) と、`entering` のまま進まない。
  `status` は `judge: none` と出す。`wait` を流せば CLI が判定する

**held は「判定した時点で接続が 0 だった」という事実で、その後も 0 であることは保証しない。** 判定役は
held の間も数え続け、後から繋いだ接続があれば `status` に警告を出す。Redis に繋がらないまま動いている
プロセスは、メンテナンスに入ったことを知る手段が無いので、held の後に繋ぎ直しうる。**DB を触る作業の
直前には `status` を見る。**

DB のユーザーには、メンテナンス用の DB への `CONNECT` の権限が要る (`postgres` は既定で誰でも
繋げる)。同じユーザーの接続を切るのに superuser は要らない。

- **`maintenance.maintenanceDb` に `template1` を使わない。** `CREATE DATABASE` は既定で `template1`
  を写すので、判定役が 2 秒ごとに繋いでいると、その瞬間に流れた `createdb` (や、`TEMPLATE` を
  指定しない `CREATE DATABASE`) が「source database "template1" is being accessed by other users」で
  失敗する。`postgres` か、そのために作った空の DB にする
- **`dbReplications` を有効にしているなら、各 replica にも判定役が繋げる必要がある。** 1 台でも
  繋がらないと判定は失敗し (`status` の `judge error` に出る)、メンテナンスは `entering` から進まない
  (安全側)。replica を外す作業の前にメンテナンスに入るなら、先に設定から外しておく

### メンテナンス中の応答

| 経路 | 応答 |
|---|---|
| API (`/api/*`) | 503 と `Retry-After`、本文は JSON のエラー (`code: MAINTENANCE`) |
| 連合の受信 (`/inbox`、`/users/:id/inbox`) | 本文の無い 503 と `Retry-After`。送り手は間隔を空けて再送する |
| `/streaming` | 503 |
| `/healthz` | **200** (`"maintenance": true` 付き)。compose の healthcheck と監視が止めない |
| 画面 | 503 とメンテナンスの画面。終わると自動で再読み込みする |
| 静的なファイル | 通常どおり |

配送だけのノード (`MK_ONLY_QUEUE`) は、通常時と同じく `/healthz` だけを返し、それ以外は 503 にする。

詳しい形は [divergence/operations.md §5.7](divergence/operations.md#57-メンテナンスモード-elythia-独自3463)。

### メンテナンス中に起動したプロセス

`elythia serve` は DB を開く前に Redis の状態を読む。メンテナンス中なら DB を開かずに
メンテナンスの応答で起動し、抜けるのを待ってから DB を開く。

`elythia migrate` は、メンテナンス中は何もせずに **3** で終わる (DB に触れない)。UDS の
entrypoint (`deploy/uds/mkgo-entrypoint.sh`) は 3 を受けたら migration を飛ばして `serve` を
起動する。メンテナンス中に migration を流したいときは、`elythia maintenance status` が出す
opId を `-maintenance-op <opId>` で渡す。**メンテナンス中に版を上げたら、抜ける前にこれで
migration を流す。** 飛ばしたまま抜けると、古い schema のまま新しい版が動く。

- Redis に繋がらないときの `migrate` は、警告を出して普段どおり流す (Redis の起動を待たない
  構成を壊さないため)
- compose (TCP) の `migrate` サービスは 0 以外で終わると app を起動しない
  (`service_completed_successfully`)。メンテナンス中に `docker compose up` し直すと app が
  上がらないので、抜けてから行う

### 抜けられないとき

- `elythia maintenance exit` は状態を `resuming` にし、生きている報告が全部 `running` になったら
  判定役が状態を消す。報告が消えたプロセス (落ちた場合など) は待たない。起動し直せば、そのまま
  普段どおりに起動する。DB に繋ぎ直せないプロセスは `resume_failed` を報告し、メンテナンスの応答の
  まま間隔を延ばしながら (最大 30 秒) 繋ぎ直しを繰り返す。`exit -wait` の上限を過ぎたら、状態は
  `resuming` のまま 1 で終わる。DB が戻れば、各プロセスは自分で戻り、判定役が状態を消す
- `resuming` の状態が残っている間は、次の `enter` は「既に入っている」で失敗する。判定役が
  いなければ `wait` で消し終えるか、`-force` で消す
- `-force` は待たずに状態を消す
- **Redis が読めない間、プロセスは今の状態のまま動かない。** メンテナンス中に Redis が落ちても
  勝手には抜けない

### プロセスの停止 (SIGTERM) の時間の配分

`elythia serve` は SIGTERM を受けてから 7 秒を予算にして止まる。その後に Sentry の送信待ち
(最大 2 秒) が続いても、docker の既定の停止猶予 (10 秒) に届かず、SIGKILL の前に終われる。7 秒を
次のように分ける。

1. メンテナンスの監視と判定役を止め、新しいリクエストを 503 にする。処理中の HTTP リクエストと、
   走っているメンテナンスの切り替えの終わりを待つ。**全体の 1/3 まで**
2. streaming を 1012 で閉じる。残りの 1/3 (最大 3 秒) まで
3. queue の worker と scheduler の停止、投げっぱなしの goroutine の回収、shutdown hook (バッファの
   flush など)、chart の保存を、この順に行う。1 で処理中のリクエストの待ちが上限に達しても呼び、
   全体の期限までの時間を渡す。queue を先に止めるのは、止まるまでに終わったジョブがバッファや
   chart へ書いた分を、flush と保存に含めるため (#3662)。時間の配分は次のとおり
   - queue の停止を待つのは残りの 1/3 (最大 3 秒) まで
   - queue が止まったら、応答の後などに投げっぱなしで起動した goroutine (投稿後の hook、サインインの
     記録、メール、遅らせて送る通知と Web Push など) の終わりを待つ。待つのは残りの 1/4 (最大 3 秒、
     期限が切れていれば待たない) まで (#3661)。待ちの 3/4 を過ぎたら goroutine の ctx を切る。
     遅らせて送る通知は待たずにすぐ送る。止まった後に起動しようとしたものと、枠を待ったまま ctx が
     切れた投稿後の hook は走らせず、件数をログに出す
   - 1 と 2 と 3 の待ちがどれも上限まで使っても、hook には全体の 2/9 以上 (7 秒なら約 1.56 秒) が
     残る (queue の待ちの後の 8/27 から、goroutine の待ちの 1/4 を引いた分)
   - それまでに止まらなかった worker は hook と並行して走り、chart の保存の後で止まるのを待つ。
     この待ちの上限は queue の driver の側 (mkq は 30 秒) にあり、以前と同じ
   - その worker が止まったら、投げっぱなしの goroutine をここで回収してから (worker が起動した
     ものを捨てないため。停止の期限の残りの 1/4 で、最小 1 秒・最大 3 秒まで待つ)、chart をもう
     一度保存する。保存の期限は箱を待った後に取り、停止の期限と「その時点から 2 秒」の遅い方
     (停止の期限が切れていても 2 秒は使う)。ただし SIGTERM では、全体の期限で `Shutdown` が
     返った後にプロセスが終われば、この保存は行われない
   - 閉じた後のバッファへの書き込みは、積まずにその場で書く
4. DB を閉じ、メンテナンスの報告を消す。処理中のリクエストが残っていたら、その数をログに出す

この順序は「行儀よく止める」ためのもので、メンテナンスの判定はこれに依らない。判定役は
`pg_stat_activity` を見るので、止める途中のプロセスの接続はそこに出て、閉じ終えるまで held に
ならない。

例外が 2 つある。

- **メンテナンスの切り替えが 1 の上限を過ぎても終わらないとき**は、その世代を切り替えの側に任せ、
  3 と 4 を行わない。切り替えが世代を止めている途中なら、hook はその停止の中で呼ばれる。作っている
  途中なら、その世代の hook は呼ばれない。報告は消さず、プロセスが終わるまで書き続ける
- `Shutdown` は 3 を始めた所で、予算が切れていれば返る。hook には全体の期限 (切れていれば
  そこから 1 秒) までの ctx を渡すが、返った後に呼び出し元がプロセスを終えれば、hook は途中で
  切られうる。このとき `serve` は Redis の接続を閉じず、プロセスの終了に任せる (裏で続く hook が
  閉じた接続に当たらないようにするため)

### 今できないこと

- 管理画面からの手動の入る・抜ける。今は CLI だけ。管理画面から戻すとき ([画面から戻す](backup.md#画面から戻す-3463)) は、バックアップ用のサービスがメンテナンスに入れて抜ける
- 外部のプラグインの初期化 (`Routes` / `Jobs` など) は、抜けるたびにもう一度呼ばれる。プラグインは
  何度呼ばれてもよいように書く ([plugins/authoring.md](plugins/authoring.md) に書いた)。`ctx.Go` で
  起動した goroutine は入るときに待たれるが、待ちには上限があり、`ctx.GoContext` の ctx を見ずに
  走り続けるものは残る (#3661)

## systemdユニット例

```ini
[Unit]
Description=Elythia (Misskey-compatible server)
After=network.target postgresql.service redis.service

[Service]
Type=simple
User=misskey
WorkingDirectory=/opt/misskey
ExecStart=/opt/misskey/elythia serve -config /opt/misskey/.config/default.yml
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

起動の途中で失敗すると (listen できない、ジョブキューの worker を始められない、など)、
`elythia serve` は終了処理をしてから終了コード 1 で終わり、`Restart=always` で起動し
直される (#3633)。同じホストで Web と配送を別のユニットにするなら、片方に
`Environment=MK_PORT=3001` (UNIX ソケットなら `MK_SOCKET`) を足して listen の先を分ける
([Web と配送を別ノードに分ける](#web-と配送を別ノードに分ける))。

## フロントエンド配信

ElythiaはMisskeyのSPAフロントエンドをそのまま配信する。フロントエンドは本体の`frontend/` (Misskey TSのforkを取り込んだpnpm workspace、#3379) からビルドし、成果物は`frontend/built`に出る。ビルドの前に`make plugins`で`frontend/packages/frontend/src/server-plugins.generated.ts`を生成する (git で追跡していない。`make e2e-frontend-build` / `make uds-frontend-build`は自分で`make plugins`を呼ぶ)。

> **`frontend/` が更新された版へ上げた後の追従手順**:
> 本家の新しい release を取り込んだ版などで `frontend/` が動いたら、frontend asset の再ビルドと再起動が要る。`make uds-update` (または `make uds-rebuild && make uds-restart`) がまとめて行う。**`make uds-frontend-build` 単体で止めないこと** — 再起動しないと配信物と HTML がずれて 404 になる。詳細は[アップデート](#アップデート)。

環境変数でアセットディレクトリを指定:

| 環境変数 | 内容 |
|---|---|
| `MISSKEY_FRONTEND_DIR` | viteビルド出力 (既定 `frontend/built/_frontend_vite_`) |
| `MISSKEY_FRONTEND_DIST_DIR` | dist出力 (既定 `frontend/built/_frontend_dist_`) |
| `MISSKEY_CLIENT_ASSETS_DIR` | クライアントアセット (既定 `frontend/packages/frontend/assets`) |

## 逆プロキシ (nginx)

### TCP構成

```nginx
upstream mkgo {
    server 127.0.0.1:3000;
    # Elythia への接続を使い回す (下記の注意点を参照)
    keepalive 32;
}

# WebSocket の要求にだけ `Connection: upgrade` を付け、それ以外は空にする
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      '';
}

# アップロードを同時に受ける数を、サーバー全体で数える (下記の注意点を参照)
limit_conn_zone $server_name zone=drive_upload:1m;
limit_conn_zone $server_name zone=drive_chunk:1m;

server {
    listen 443 ssl;
    server_name misskey.example.com;

    ssl_certificate     /path/to/cert.pem;
    ssl_certificate_key /path/to/key.pem;

    # アップロード以外の本文の上限 (下記の注意点を参照)
    client_max_body_size 2m;
    proxy_read_timeout 1d;
    proxy_send_timeout 1d;

    # 診断用の /debug/pprof を外に出さない (下記の注意点を参照)。
    location /debug {
        return 404;
    }

    # /metrics も塞ぐ。`enableMetrics` を有効にすると Elythia が**無認証で**
    # 公開する (下記の注意点を参照)。
    location /metrics {
        return 404;
    }

    # 管理画面からのバックアップのダウンロード (ディレクトリの保存先)。数GBの
    # dumpを返すので、bufferingを切る (下記の注意点を参照)。
    location = /backup-download {
        proxy_pass http://mkgo;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_buffering off;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto https;
        proxy_redirect off;
    }

    # ドライブへのアップロード
    location = /api/drive/files/create {
        client_max_body_size 512m;
        limit_conn drive_upload 20;
        proxy_read_timeout 1h;
        proxy_pass http://mkgo;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto https;
        proxy_redirect off;
    }

    # 分割アップロードの1片
    location = /api/drive/files/create-chunked/append {
        client_max_body_size 34m;
        limit_conn drive_chunk 40;
        proxy_read_timeout 1h;
        proxy_pass http://mkgo;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto https;
        proxy_redirect off;
    }

    location / {
        proxy_pass http://mkgo;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto https;
        proxy_redirect off;
    }
}
```

**注意点:**
- **`client_max_body_size`は、パスごとに分ける。** nginxは本文を受け終えるまで一時ファイルに貯めてからElythiaへ渡すので、全体を大きくすると、どのパスへの要求でもその大きさまでディスクを使う
  - `/api/drive/files/create`: Elythiaの`maxFileSize`設定 (デフォルト250MB) より大きくする。`maxFileSize`を上げたら、ここも上げる
  - `/api/drive/files/create-chunked/append`: 34MB (Elythiaの上限は33MiB)
  - それ以外: 2MB (Elythiaの上限は1MiB)
- **`limit_conn`は、アップロードを同時に受ける数をサーバー全体で抑える。** アップロードが一時ファイルに使う量は、最大で「上限 × 数」(この例では512MB×20と34MB×40) になる。**枠が埋まっているあいだは、誰のアップロードも503になる**ので、利用者の多いサーバーでは、ディスクの空きを見て数を上げる。`$server_name`が空だと数えられないので、`server_name`を必ず書く。Cloudflare Tunnelなどの後ろでは全員が同じIPに見えるので、IPごとには数えない
- **この例より前の形を写した環境は、設定を直してnginxに読み直させる。** UDS構成の`deploy/uds/nginx/mkgo.conf`は単一ファイルのbind mountなので、取り込んだ後にreloadやrestartをしても古い中身のまま。`docker compose -f compose.uds.yaml up -d --force-recreate --no-deps nginx`で作り直す
- `proxy_read_timeout 1d`はWebSocket (`/streaming`)のために必要
- `Upgrade`/`Connection`ヘッダーはWebSocketパススルーに必要。`Connection`は`map`で、WebSocketの要求のときだけ`upgrade`、それ以外は空にする
- **`upstream`の`keepalive`と、各`location`の`proxy_http_version 1.1`と`Connection`の指定は、Elythiaへの接続を使い回すために要る。** どれかが無いと(nginxの既定はHTTP/1.0)、nginxはAPIや静的ファイルの要求のたびにElythiaへの接続を張り直して閉じる(`Connection`を指定しないと、nginxは`Connection: close`を送る)。隔離した環境で`POST /api/meta`を300件、1本の接続で順に流すと、Elythiaが受け入れた接続は、無いときの300回から1回になった(#3963)。nginxの待機中の接続は、`upstream`ブロックの`keepalive_timeout`の既定(60秒。`http`や`server`の階層にある、クライアント向けの同じ名前の指令とは別)で閉じ、ElythiaのIdleTimeout(120秒)より短いので、Elythiaが先に閉じた接続へ要求を送る形にはならない。`upstream`の`keepalive_timeout`を120秒以上にしないこと。この例より前の形を写した環境は、設定を直してnginxをreloadすれば反映される
- **同じnginxのほかの設定に、同じ名前の`map $http_upgrade $connection_upgrade`が無いか確かめる。** nginxの公式のWebSocketの例は、同じ変数名で`'' close;`と書く。nginxは同じ変数の`map`が二度あっても`nginx -t`でエラーにせず、後から読まれた定義が勝つ。`'' close;`の方が勝つと、WebSocket以外の要求に`Connection: close`が付き、接続の使い回しが黙って効かなくなる(WebSocketはつながる)。あれば、この例と同じ`'' '';`に直すか、片方を消す
- **アクセスログにクエリ文字列を出さない。** 同梱フロントは WebSocket を
  `/streaming?i=<トークン>` で開く。`i` はスコープ制限のないネイティブ
  ログイントークンなので、既定の `combined` (= `$request` を含む) のままだと
  **ログを読めるだけでアカウントを乗っ取れる**。`$request` の代わりに
  `$request_method $log_uri $server_protocol` を使うこと
  (`$log_uri` は次の項目の `map` で作る。クエリを含まない)
  (同梱の `deploy/uds/nginx/mkgo.conf` が実例)
- **アクセスログのパスと Referer に載る、1 回だけの資格情報も伏せる。**
  `/reset-password/` / `/signup-complete/` / `/verify-email/` / `/miauth/` の次の区切りは、
  使われるまで有効なコードかセッション。Elythia 自身のアクセスログと Sentry は伏せており、
  同梱の nginx の設定は `map` で伏せた `$log_uri` / `$log_referer` を `log_format` に使う。
  以前の設定を写した環境は、2 つの `map` と `log_format` を写し直して、nginx に読み直させる
- **`error_log` にはクエリが残る。** nginx はエラー行に
  `request: "<リクエスト行>"` を付けるので、アクセスログを直しても
  `/streaming?i=<トークン>` はそちらから出る。レベルを上げても消えない
  (実測では `[crit]`)。収集側でフィルタするか、診断性を捨てて
  `error_log /dev/null;` にすること。前の項目のパスに載る資格情報と Referer も、
  エラー行には伏せずに出る
- `/backup-download`(管理画面からバックアップをダウンロードする経路、[DBのバックアップ](backup.md#ダウンロード))は`proxy_buffering off`にする。既定のままだと、nginxが数GBのdumpを一時ファイルに書き出す。URLのquery`token`も`/streaming`の`i`と同じく、エラーになったときに`error_log`へ残る(有効なのは5分)
- `location /debug`の404は**`location /`が全部を委譲する構成だから**要る。Elythiaは
  `enablePprof: true`のときだけ`/debug/pprof/*`を生やすが、有効化は運用者が診断のために
  行う判断であって公開してよいという意味ではない。ここで落としておかないと、
  一時的に有効化した瞬間に外からruntime内部 (goroutine / heap / 実行中のコマンドライン)
  が読める。診断はUDSへ直接 (`curl --unix-socket`) 行う

### 上限を上げられない場合 (分割アップロード)

Cloudflareを経由する構成ではリクエストボディが**100MB (Free/Pro) を超えるとエッジで弾かれる**。Elythiaに到達しないため`maxFileSize`をいくら上げても大きいファイルを送れない。

この場合は**分割アップロード**を有効にする。ファイルを一定サイズのチャンクに割って複数リクエストで送り、オブジェクトストレージのマルチパートアップロードで結合する。Cloudflare固有ではなく、`client_max_body_size`を上げられないリバースプロキシ全般に効く。

**オブジェクトストレージ (`useObjectStorage`) が必須。** ローカルストレージ構成では機能ごと無効になり、`/api/meta`の能力告知が出ないのでクライアントは従来の単発アップロードに倒れる。

設定は**コントロールパネル → オブジェクトストレージ**にある。

| 設定 | 既定 | 意味 |
|---|---|---|
| 分割アップロードを有効にする | `false` | インスタンス全体の有効/無効 |
| チャンクサイズ (MiB) | `10` | 5〜32。1リクエストの上限になる |
| セッションの有効期限 (分) | `60` | 5〜1440 |
| ユーザーあたりの同時セッション数 | `8` | ロールポリシーの上限をここで頭打ちにする |
| ユーザーあたりの未完了バイト数 (MiB) | `2048` | 同上 |

チャンクサイズはボディ上限だけでなく**タイムアウト**で決まる。Cloudflareは100秒でタイムアウトするため、上り5 Mbpsでは10 MiBが約17秒に対し100 MBは約160秒でタイムアウトする。既定の10 MiBは、S3の最小パートサイズ (5 MiB) の2倍かつCloudflareのボディ上限の1/10。`client_max_body_size`を上げられない環境ではこれを下げる。

ユーザーごとの可否と上限は**ロールポリシー**でも制御できる (`canUseChunkedUpload` / `chunkedUploadMaxConcurrentSessions` / `chunkedUploadMaxPendingMb`)。上の管理画面設定が上限になるので、ロールに大きい値を入れてもインスタンス設定は超えられない。

**バケット側にライフサイクルルールを設定すること。** オブジェクトストレージは**未完了のマルチパートアップロードにも課金する**。Elythiaは期限切れセッションを15分ごとに`AbortMultipartUpload`で回収するが、これが動かない障害時の保険としてバケット側にも「incomplete multipart uploadを N 日で削除」を入れておく。

### UDS構成

```nginx
upstream mkgo {
    server unix:/run/mkgo/mkgo.sock;
    keepalive 32;
}
```

upstream以外の設定はTCP構成と同じ。同梱の`deploy/uds/nginx/mkgo.conf`に、UDSの`upstream`と`keepalive`の実例がある(HTTPだけの構成なので、`listen`や`X-Forwarded-Proto`などはこの例と違う。TLSの足し方は[docker-uds.md](docker-uds.md#tls-を足したい場合))。

## オブジェクトストレージ

**コントロールパネル → オブジェクトストレージ**で設定する。`meta` テーブルに保存されるため設定ファイルの編集も再起動も不要で、保存した時点から次のアップロードに反映される。**ただし UI に出ているのは有効/無効・チャンクサイズ・TTL の 3 つだけ**で、ロール policy の上限になる `chunkedUploadMaxSessionsPerUser` / `chunkedUploadMaxPendingMbPerUser` は `admin/update-meta` を直接呼ぶしかない (#2900 で確認)。

`objectStorageEndpoint` は**ホスト名だけ**を入れる。`https://` などのスキームやバケット名のパスを含めると、Elythia が `https://` を前置してエンドポイント URL を組むため不正な URL になる (本家 Misskey の `S3Service.getS3Client` も同じ組み立て方をする)。

| 項目 | 例 |
|---|---|
| エンドポイント | `s3.us-west-000.backblazeb2.com` / `<accountid>.r2.cloudflarestorage.com` |
| バケット名 | `misskey-drive` |
| Base URL | `https://files.example.com` (公開 URL のベース。スキーム必須) |
| プレフィックス | `files` |

保存されるファイルの公開 URL は `<Base URL>/<プレフィックス>/<アクセスキー>` になる。Base URL 側にプレフィックスを重ねると二重になるので注意。

### 有効化前に保存したファイル

オブジェクトストレージを有効にする前にアップロードされたファイルは、`drive_file.storedInternal = true` としてローカル FS (`./drive-files`) に残る。**有効にしただけでは移動されない。** Elythia は有効化後もこの列を見て配信元を切り替えるので、既存ファイルはそのまま表示できる。

**管理画面の「コントロールパネル → オブジェクトストレージ」の「ローカルのファイルの移行」(管理者だけ、#4184) から、これらをまとめてオブジェクトストレージへ移せる。** 手順は次のとおり。各ボタンは、下の管理 API を呼ぶ。

1. オブジェクトストレージの設定を保存する (移行は保存した設定で動く)
2. **移す** (`admin/drive/object-storage-migration/start`、#4180)。TS 版の Misskey へ戻したときに読めなくなることを知らせるダイアログが出る
3. **確かめる** (`verify`、#4181)
4. **ローカルを消す** (`purge-local`、#4182)。取り戻せなくなることを知らせるダイアログの後、パスワードと、二段階認証 (TOTP) を有効にしていればそのコードを、TOTP が無くパスキーだけを登録していればパスキーを求める。**二段階認証もパスキーも登録していない管理者は押せない**
5. TS 版へ戻すときは、**ローカルへ戻す** (`restore`、#4183)。確かめて一致しなかったファイルを写し直すときは、ローカルへ戻してから、もう一度「移す」を流す (ローカルを消した後のファイルは、戻しても正しい中身にならない。下の verify の項)
6. 戻した後にバケットに残った写しは、**バケットの写しを消す** (`cleanup-copies`、#4197) で消す。TS 版へ戻すときは、Elythia で消してから切り替える (TS 版には、どの写しを消してよいかを知る手段が無い)

対象が無いボタン (ローカルのファイルが無ければ「移す」など) と、オブジェクトストレージを設定していないときと、処理の実行中は、ボタンを押せない。進み具合と失敗の一覧は同じ画面に出て、実行中は 10 秒ごとに取り直す。読み出しに失敗したときも、取れるまで 10 秒ごとに読み直す (`admin/drive/object-storage-migration/status`。件数は `drive_file` を全件読んで数える。#4184 で、Xeon E-2274G・PostgreSQL 18.6 の手元のテスト用の DB に 100 万行を入れ、`Counts` を 5 回呼んで約 80〜100 ms (表は 162 MB で、実際の行より幅が狭い) だったので、索引は足していない)。5 つの処理を始めたことは、モデレーションのログに残る。

ジョブで 50 件ずつ流す。写したファイルは `storedInternal = false` になり、`url` の列は `/files/<アクセスキー>` のまま変えないので、連合先に残っている古い URL も同じ URL で配信され続ける。

- **写すだけで、ローカルの実体は消さない。** ローカルは、確かめた後に下の purge-local で消す。`drive-files` を手で消してはいけない。写した後にファイルを消すと (ドライブの画面・API での削除、管理画面の掃除、リモートのキャッシュの片付け、インスタンスのファイルの一括削除、アカウントの削除)、ローカルの写しも一緒に消える
- **写したファイルは TS 版の Misskey では読めない** (`/files/` が 204 になる。[migration-from-ts.md](migration-from-ts.md#戻らなくなったもの))。**TS へ戻す前に、下の restore で移したファイルをローカルへ戻すこと。** 写す前に DB のバックアップも取っておくこと。ただし **purge-local でローカルを消した後は、restore で `migratedFiles` が 0 になるまで、写す前の DB のバックアップへ戻してはいけない** (戻した行は `storedInternal = true` でローカルを指すが、その実体を消しているので、移したファイルが Elythia では 404 になり、TS でも配信できない)
- 失敗したファイルは記録して飛ばし、もう一度 start すると取り直す。実行の途中でジョブが止まっても、最長 10 分で実行中の印が外れ、もう一度 start すれば残りから続く。オブジェクトストレージのキューが詰まり、次のジョブが動き出すまでに 10 分を超えたときも、その実行は止まる (ログに `the storage migration lock is no longer held` が出る)。もう一度 start すればよい
- **写したファイルは `admin/drive/object-storage-migration/verify` (管理者だけ、#4181) で確かめられる。** 写したファイルをすべてオブジェクトストレージから読み、本体の大きさと md5 が `drive_file` の記録と一致するかを見る。サムネイルと webpublic は、ローカルに実体があるのにオブジェクトストレージに無ければ失敗にし、両方にあれば大きさと md5 を比べる。両方に無いもの (元から配信できていなかったもの) は見ない。**purge-local でローカルを消したファイルは、サムネイルと webpublic がオブジェクトストレージから消えていても見つけられない** (比べる相手のローカルが無いので、両方に無いものと区別できない)。結果は `status` の `verifiedFiles` (確かめた件数) / `verifyFailedFiles` (失敗した件数) / `verifyFailures` (失敗したファイルと理由) で読む。確かめる処理は読むだけで、写し直しもローカルの削除もしない
  - **一致したファイルには確かめた日時が入る。** 無い・大きさや md5 が違うファイルと、読めなかったファイル (認証切れ・5xx など)、もう一度写したファイルからは消える。読めなかっただけなら、障害が直ってから verify を流し直せば戻る
  - **無い・中身が違うと出たファイルは、今もその壊れた写しから配信している。** ローカルを消していないファイルなら、正しい実体はローカルにしか無いので、ローカルの `drive-files` を消してはいけない。purge-local でローカルを消した後のファイルなら、取り戻す手段はバケットのバックアップやバージョニングだけになる。移す処理 (start) はローカルにある行しか写さないので、start を流し直しても写し直されない。写し直すには、restore で移したファイルを全件ローカルへ戻してから (ローカルが記録と一致すればそれを使う)、start を流し直す。restore と start は移したファイルの全件を対象にするので、壊れたのが数件でも、転送量とローカルの容量は全件分かかる
  - **流すたびに、写したファイルを全件読み直す。** 止まってから開始し直したときも、続きからではなく最初から読む。オブジェクトストレージからの読み出しの転送量 (と、プロバイダによってはその料金) が、写したファイルの合計の大きさだけかかる
  - 移す処理と同時には走らない (`STORAGE_MIGRATION_RUNNING`)。写したファイルが無ければ `NO_MIGRATED_FILES`、オブジェクトストレージを設定していなければ `OBJECT_STORAGE_NOT_CONFIGURED` で断る。ジョブが止まったときは、移す処理と同じく最長 10 分で実行中の印が外れ、もう一度 verify できる
- **確かめたファイルのローカルの実体は `admin/drive/object-storage-migration/purge-local` (管理者だけ、#4182) で消せる。** 取り消せないので、DB のバックアップ (`admin/backup/*`) と同じ再認証を求める (#4184。ブラウザでログインした token だけを通し、本文に `password` と、`token` (TOTP かバックアップコード) か `credential` (パスキー) を求める)。確かめた日時があり、まだローカルを消していないファイルだけが対象で、確かめていないファイルと、確かめた後に失敗が出たファイルは消さない。進み具合は `status` の `purgeableFiles` (消せる残り) / `localDeletedFiles` (消した件数) / `purgeFailedFiles` / `purgeFailures` で読む
  - **消す直前に、そのファイルをもう一度確かめる** (verify と同じ比較)。確かめてから消すまでの間に、オブジェクトストレージの写しが消えたり壊れたりしうるため。一致しない・読めないときはローカルを残し、確かめた日時を消して `purgeFailures` に残す。そのファイルをもう一度消すには、verify を流し直してから purge-local を流す。消すファイルの合計の大きさだけ、オブジェクトストレージからの読み出しの転送量がもう一度かかる
  - ローカルの削除の途中で失敗したファイルは、消した扱いにして `purgeFailures` に残す (ローカルの一部が残ることがある)。残ったローカルは容量を使うだけで、戻す処理は、残ったローカルの本体が記録と一致しなければオブジェクトストレージから取り直す
  - **`drive-files` がバケットのマウント (rclone mount、s3fs など) なら流さない。** ローカルを消すと、マウント越しにバケットの実体も消える。Linux では、`drive-files` が FUSE なら何も消さずに止める (ログに `refusing to delete the local copies` が出る)。ntfs-3g などの FUSE で読むディスクに置いた場合も止まる。FUSE 以外のマウント (NFS など) は見分けない
  - 実行の初め (1 本目のジョブ) に 1 回、オブジェクトストレージへ試しのファイルを置き、同じキーのローカルのファイルが書き換わらないことを確かめる。書き換わったら (S3 互換サーバーが `drive-files` をそのまま公開しているなど、同じ実体を指している)、何も消さずに止める。止めた理由はログにだけ出る (`status` では `running` が外れ、`purgeableFiles` が減らない)
  - **消したローカルの実体は戻らず、オブジェクトストレージのバケットが唯一の実体になる。** 消す前に、バケットのバックアップやバージョニングを確かめること。消した後に TS へ戻すには、restore でオブジェクトストレージから取り戻す必要がある
  - **消した後にオブジェクトストレージを無効にしたり、バケット・接続先・prefix を変えたりすると、移したファイルがすべて `/files/` で 404 になる。** 移したファイルの `url` は `/files/<アクセスキー>` のままで、Elythia はその時点の保存先から配るため (消す前は、無効にしてもローカルの写しから配れていた)。設定を元に戻せば配信は戻る
  - 他の処理と同時には走らない (`STORAGE_MIGRATION_RUNNING`)。消せるファイルが無ければ `NO_PURGEABLE_FILES`、オブジェクトストレージを設定していなければ `OBJECT_STORAGE_NOT_CONFIGURED` で断る。止まってから開始し直すと、まだ消していないファイルから続く
- **移したファイルは `admin/drive/object-storage-migration/restore` (管理者だけ、#4183) でローカルへ戻せる。** 移す処理で移したファイル (移した日時のある行) だけが対象で、初めからオブジェクトストレージへアップロードしたファイルは戻さない。戻した行は `storedInternal = true` になり、移した・確かめた・ローカルを消した日時が消える。`url` の列は変えないので、同じ URL でローカルから配信する。進み具合は `status` の `migratedFiles` (戻せる残り) / `restoreFailedFiles` / `restoreFailures` で読む
  - **前提: オブジェクトストレージの設定が移したときと同じで、`drive-files` に戻すファイルを置ける空きがあること。** purge-local の後なら、移したファイルの合計の大きさをローカルへ書き戻す。空きが足りないと、1 件ずつ失敗として残る
  - **本体のローカルの実体は、記録と一致するときだけ使う。** 大きさと md5 が `drive_file` の記録と一致すればそのまま使い、無いか一致しなければオブジェクトストレージから取って、記録と一致したときだけ置く (置いた後に読み戻して確かめる)。どちらも記録と一致しない本体は戻さず、`restoreFailures` に残す。サムネイルと webpublic は行に md5 が無いので、オブジェクトストレージの写しと比べ、違えば写しで置き換える (書きかけで止まったローカルを使わないため。写しが無ければローカルをそのまま使う)。どちらにも無いものは、そのまま戻す (失敗に数えない)。S3 の `s3:ListBucket` の権限が無いと、写しの無いキーの読み出しが 403 になり、そのファイルは失敗として残る
  - 失敗したファイルは記録して飛ばし、もう一度 restore すると取り直す (読み出しの一時的な失敗なら、流し直せば戻る)。記録と一致しないために残ったファイルは、バケットのバックアップやバージョニングでしか取り戻せない
  - **オブジェクトストレージの写しは消さないが、どの写しかを記録する** (#4197。`drive_object_storage_restored_copy`)。戻した後もバケットに残って容量を使うので、下の cleanup-copies で消す。戻した後に利用者がそのファイルを消したとき (ドライブの画面・API での削除、管理画面の掃除、リモートのキャッシュの片付け、アカウントの削除) は、記録した写しも消す。消せなかった写しは、記録に残るので cleanup-copies で消せる
  - **バケットや prefix ごと消してはいけない。** バケットには、初めからオブジェクトストレージへアップロードしたファイルと、`restoreFailures` に残るファイルの唯一の実体がある。手で消さず、cleanup-copies を使う
  - 他の処理と同時には走らない (`STORAGE_MIGRATION_RUNNING`)。移したファイルが無ければ `NO_MIGRATED_FILES`、オブジェクトストレージを設定していなければ `OBJECT_STORAGE_NOT_CONFIGURED` で断る。オブジェクトストレージからの読み出しの転送量が、ローカルに正しい実体の無いファイルの大きさだけかかる。止まってから開始し直すと、まだ戻していないファイルから続く
- **戻したファイルがバケットに残した写しは `admin/drive/object-storage-migration/cleanup-copies` (管理者だけ、#4197) で消せる。** restore が記録した写し (本体・サムネイル・webpublic のキーごと) だけを消し、消せたものから記録を外す。初めからオブジェクトストレージへアップロードしたファイルと、`restoreFailures` に残るファイルの実体には触れない。進み具合は `status` の `restoredCopies` (残っている写し) / `cleanupFailedCopies` / `cleanupFailures` (消せなかった写しのキーと理由) で読む
  - **戻したときと設定が違う写しは消さない。** 記録には、戻したときの場所 (バケットと、prefix を含めたオブジェクトのキー) を残している。バケットや prefix を変えた後は、同じアクセスキーでも別の場所を指すので、消さずに `cleanupFailures` に残す。設定を戻してから流し直せば消せる。接続先 (endpoint) は場所に含めないので、同じバケット名の別のサーバーへ切り替えた後は流さないこと
  - **戻した後にもう一度移したファイルの写しは消さない。** 移す処理が同じキーへ写し直すと、その写しが配信する実体になるので、記録から外す。写す前の世代の DB のバックアップへ戻したなどで、記録が残ったまま行がオブジェクトストレージを指しているときも、写しは消さず記録だけを外す
  - **ローカルに正しい実体が無いファイルの写しは消さない。** 本体は大きさと md5 が `drive_file` の記録と一致するか、サムネイルと webpublic はローカルにあるかを、消す前に確かめる。合わなければ消さずに `cleanupFailures` に残す (戻した後にローカルを消した世代の DB へ戻したときや、ローカルのディスクを失ったときは、バケットの写しが最後の実体になっている)。ファイルを消した後の写しは、確かめずに消す
  - **`drive-files` がバケットのマウントなら流さない。** purge-local と同じく、実行の初めに FUSE の判定と試しのファイルで、ローカルとバケットが同じ実体かを確かめ、同じなら何も消さずに止める (ログに `refusing to delete the copies left by moving files back` が出る)
  - **消した写しは戻らない。** ローカルに正しい実体があるファイルの重複だけを消すが、念のため、ローカルの `drive-files` のバックアップを確かめてから流すこと。ローカルを消す口 (purge-local) と違い、再認証は求めない (消すのは、ローカルに実体があると確かめた重複だけなので)
  - 場所が変わって消せない写しの記録は、設定を戻して流すまで残り、`restoredCopies` と `cleanupFailedCopies` に数えられ続ける。記録だけを外す操作は無い
  - 戻した後に、別のバケットや prefix へもう一度移すと、そのファイルの古い写しの記録は外れる (移す処理は、そのファイルの記録をまとめて外す)。古いバケットの写しは追えなくなるので、設定を変える前に cleanup-copies を流すこと
  - 失敗した写しは記録して飛ばし、もう一度流すと取り直す。他の処理と同時には走らない (`STORAGE_MIGRATION_RUNNING`)。記録した写しが無ければ `NO_RESTORED_COPIES`、オブジェクトストレージを設定していなければ `OBJECT_STORAGE_NOT_CONFIGURED` で断る。オブジェクトストレージを無効にしている間は、利用者がファイルを消しても写しは消さず、記録を残す

### 無効化に戻す場合

無効化すると、有効化中に保存されたファイル (`storedInternal = false`) はオブジェクトストレージ側にあるままなので、バケットを消すと表示できなくなる。

**移す処理 (start) で移したファイルは、無効化すると Elythia がローカルから配る。** purge-local でローカルを消した後は、バケットが残っていても、移したファイルがすべて 404 になる。無効化する前に、restore でローカルへ戻すこと (restore はオブジェクトストレージを読むので、無効化した後では流せない)。

## TS版からの移行

既存のMisskey (TypeScript版)からの移行手順は[TS版からの移行ガイド](migration-from-ts.md)を参照。

ElythiaはTS版のPostgreSQL/Redisをそのまま引き継いで起動できる。設定の`id`をTS版と揃えること、`migrate up`の前にバックアップを取ることなどの条件は移行ガイドにある。TS版へ戻すことは保証しない (#3191)。マイグレーションはTS版テーブルに対して原則追加のみだが、例外が 58 件ある ([TS版からの移行](migration-from-ts.md#破壊的なマイグレーション))。

## アップデート

**1.5.0 から 2.0.0 へ上げるときは、[1.5.0 から 2.0.0 へ上げる](upgrade/2.0.0.md) の手順を構成ごとに上から順に流す。** 名前・配布イメージ・実行バイナリ・frontend の置き場所がまとめて変わる版で、下の各節 (#3379 / #3394 / #3400) の手順をまとめてある。

どの構成でも共通する原則は 3 つ。

1. **`frontend/` のソースは本体と一緒に `git pull` で更新される** (#3379 で本体へ取り込んだ)。ただし成果物の `frontend/built` は git の管理の外にあり、pull しても変わらない
2. **`frontend/` が動いたらフロントエンドを再ビルドする**。SPA のアセットは image に焼き込まず bind-mount で渡しているため、ソースだけ進めても配信物は変わらない。`make update` (`make pull` も呼ぶ) は、`frontend/` が動いたかどうかを知らせる
3. **フロントエンドを再ビルドしたら Elythia を再起動する**。エントリポイント (`scripts/<hash>.js`) を起動時に 1 回だけ解決してキャッシュする実装なので、再起動しないと消えた古いファイルを指し続けて 404 になる。bind-mount であっても再起動は必要

**1.3.0 より後へ上げるときは、先に `backfill remote-host` を流す (#2996)。** リモート
host の読み取り側にあった、非正規化のまま保存された行むけの互換経路を撤去した。流して
いない環境で上げると**非正規化の行が DB から引けなくなる** (`users/show` が呼ばれる
たび、その acct へメンションした投稿 (`notes/create`) のたびに WebFinger を叩く、
AP の acct 解決が 404 になる)。メンションは WebFinger で既存の行に解決し直すので
配送はされるが、取得が締め切り (20 秒) や到達不能で落ちると、その投稿ではメンションが
外れて配送されない (#3330)。**保存側を正規化したのが 1.3.0 なので、それより古い版から上げる場合ほど
対象行は多い。** 確認方法と手順は[後始末バッチ](#後始末バッチ)の
`backfill remote-host` (上げる前の版の image では `/app/backfill-remote-host`)。

**2.1.0 以前から上げると、上げる前後で再投函を防ぐ鍵が重ならないので、上げる前に処理したリクエストを上げた後の版は見分けられず、同じリクエストが上げた後に 1 回ずつ通ることがある。** 2.2.0 以降のどの版へ上げても同じで、2.2.0 からの既知の差 (#4275)。詳しくは[2.1.0 以前から上げた直後の再投函](#210-以前から上げた直後の再投函-4275)。

**設定の `id` が `meidg` か、知らない値のサーバーは、上げる前に値を決める (#4556)。** 以前は黙って `aidx` で動いていた。`meidg` は新しく作る ID の方式が変わり、知らない値は起動しない。詳しくは[id に知らない値を書いていたサーバーを上げる](#id-に知らない値を書いていたサーバーを上げる-4556)。

**`docker compose up -d` は再起動を保証しない。** compose はイメージと設定が変わらなければコンテナを作り直さないが、フロントエンドは bind-mount なのでフロントエンドだけ更新したときは何も変わらない。原則 3 を満たすには `restart` を明示するか、それを行う `make uds-restart` / `make docker-restart` を使う。2026-09-07 にこれで本番のフロントエンドが 10 分近く起動しなくなった (#2885)。

**壊れても CSS では気付けない。** vite のファイル名は内容ハッシュなので、内容が変わらない CSS は再ビルド後も同じ名前で作り直され 200 を返し続ける。判定にはエントリの JS を直接叩く必要がある。`make *-restart` が呼ぶ [`deploy/check-frontend-entry.sh`](../deploy/check-frontend-entry.sh) はそこまで見て、404 なら非ゼロで落ちる。

**#3379 より前の版から UDS 構成を上げるときは、先に[frontend を本体へ取り込んだ版へ上げる](#frontend-を本体へ取り込んだ版へ上げる-3379)の手順を踏む。** compose の bind mount の元と、frontend のビルドの出力先が変わるため。

マイグレーションは構成によって適用方法が違う (下記参照)。golang-migrate が `schema_migrations` で適用済みバージョンを管理するため、何度流しても冪等。fork の系列 (`migration/local/`) は別の管理表 `schema_migrations_local` で管理する ([fork-migrations.md](fork-migrations.md))。

### Docker Compose (TCP / UDS 共通)

```bash
# 本体と plugins/ の独立リポジトリをまとめて更新し、
# ビルド → 再起動 → 配信アセットの検証まで通す
make uds-update      # UDS 本番構成
make docker-update   # Docker Compose 構成
```

段階的に実行したい場合は分解できる。

```bash
make pull                  # 本体 + プラグイン
make uds-rebuild           # フロントエンド + イメージ (docker 構成では docker-rebuild)
make uds-restart           # 再起動 + 配信アセットの検証 (同 docker-restart)
make uds-backup-refresh    # backup-daemon (と作ってあれば backup) の image を作り直す (UDS だけ、#3682)
make frontend-precompress  # 事前圧縮 (.br / .gz) を足す。再起動の後でよい (#3593)
make frontend-dts          # 型定義 (d.ts) を作る。配信には要らず、再起動の後でよい (#4264)
```

`make frontend-dts` は、`frontend/packages/` の i18n / misskey-js / misskey-reversi / misskey-bubble-game の型定義 (d.ts) だけを作る。フロントエンドのビルド (`e2e-frontend-build` / `uds-frontend-build`) は `NODE_ENV=production` で流すので d.ts を作らず、同じチェックアウトで `make frontend-check` などの型検査を回すときにだけ要る。配信物 (`frontend/built`) は触らない。`make uds-update` は再起動の後にこれを呼び、**失敗しても失敗にしない** (警告を出すだけ)。`make docker-update` は呼ばない (使うなら手で流す)。フロントエンドを手でビルドしたチェックアウトで型検査を回すときは、先に `make frontend-dts` を流す。

`make frontend-precompress` は、`frontend/built` の JS / CSS などに brotli と gzip で圧縮したファイル (`.br` / `.gz`) を足す。Elythia は `Accept-Encoding` に応じてそれをそのまま返し、無いファイルはその場で gzip する。**ビルドの中では圧縮しない** — 圧縮には 8 コアで約 1 分かかり、ビルドの中に入れると下の 404 の窓がその分延びる。再起動の後に流せば、窓は今までと同じ長さで済み、圧縮が終わるまではその場の gzip で配信される。書き込みは一時ファイルからの rename なので、作りかけのファイルは配信されない。途中で止めても、もう一度流せば残りだけを作る。対象は名前に内容の hash が付いたファイルだけ (`manifest.json` や `loader/*` には作らず、作っても使わない)。

- `make uds-update` は再起動の後にこれを呼ぶ。**圧縮が失敗しても `uds-update` は失敗にしない** (警告を出すだけ)。反映は済んでいて、配信はその場の gzip で続くので、原因を直して `make frontend-precompress` だけをやり直せばよい
- `uds-rebuild` と `uds-restart` を分けて流すときは、`uds-restart` の後に `make frontend-precompress` も流す。流さなくても配信は壊れないが、新しいビルドのファイルはその場の gzip のままになる
- 圧縮の間 (8 コアで約 1 分)、ホストの CPU をほぼ全コア使う。本番のサーバーと同じホストで流すなら、負荷の低い時間に流す
- `docker-update` は呼ばない (使うなら手で流す)

`make uds-update` は、`make pull` の後の段を `make uds-deploy` として、取ってきた Makefile で動かす (段を足した版を取り込んだ回にも新しい段が走るように)。その中で、再起動と配信の検証の後に `make uds-backup-refresh` を呼ぶ (前に置くと、frontend が 404 になる時間に Go のビルドが入って延びる)。`backup-daemon` は profile にあるので `uds-build` / `uds-restart` の対象に入らず、作り直さないと古い版のまま残る (定期の検証が「このバイナリより新しい migration」で落ち続ける)。コンテナがあれば作り直し、動いていれば `--no-deps` で入れ替え、使っていなければ何もしない。失敗しても `uds-update` は失敗にしない (警告を出す)。手順と注意は [backup.md](backup.md) の「UDS」。`docker-update` は呼ばない (Docker Compose 構成は `.env` の `COMPOSE_PROFILES=backup-daemon` で `up -d` に含める)

**フロントエンドのビルドは配信中のディレクトリを直接作り直す** (`packages/frontend/build.ts` が出力先を消してから作る)。ビルド開始から再起動完了までフロントエンドは 404 になる。#2885 の事故では、ビルド完了 (13:02:52) から再起動 (13:12:36) まででも **9 分 44 秒**、ビルド開始からならさらに長い窓ができた。**ビルドが失敗した場合はその窓が閉じない** — 配信物が消えたまま残るので、成功するまで直すこと。無停止で入れ替えたい場合は別ディレクトリにビルドして差し替える構成が要る。

> **注意**: `docker-*` 系は `docker-compose.yml` を使うが、このファイルは `name:` を持たないため project 名がディレクトリ名 (以前の手順で clone した環境なら `mk`) になり、**UDS 本番と同じ project に合流する**。本番 UDS を動かしているホストでは `uds-*` 系だけを使うこと。

マイグレーションは構成によって適用者が違う。Docker Compose 構成では one-shot の `migrate` サービスが `app` の起動前に自動適用し、`docker compose up -d` が完了した時点で適用済み。UDS 構成には `migrate` サービスが無く、mkgo の entrypoint が起動のたびに流す (したがって再起動には migration の時間が含まれる)。

`.config/docker.yml` を volume mount で使っている場合、**`migrate` 側の mount も忘れずに維持する**こと。片方だけだとマイグレーションと本体が別の DB を見る。

### バイナリ直接実行

```bash
# 本体と plugins/ の独立リポジトリをまとめて更新する。
# make build は plugins を組み込むので、git pull だけだとプラグインが古いまま焼き込まれる。
make pull

# frontend/ が動いていた場合のみ (make pull の中の make update が知らせる)
make e2e-frontend-build

make build

# マイグレーションは手動適用 (compose と違い自動では走らない)
make migrate-up

# 再起動
sudo systemctl restart misskey    # systemd の場合
```

### マイグレーションが途中で止まったとき (dirty)

migration が途中で失敗すると、golang-migrate は管理表に番号を `dirty = true` で記録して止まる。この状態では `elythia migrate` が `Dirty database version <記録された番号>. Fix and force version.` で止まり、`elythia doctor` も FAIL を返す。**原因を直してから、管理表を `elythia migrate -force` で、当たっている番号へ戻す** (#3455)。

```sql
-- fork の系列 (migration/local/) なら schema_migrations_local を見る
SELECT version, dirty FROM schema_migrations;
```

**記録される番号は、失敗したのが up か down かで違う。** up で失敗すると、失敗したファイルの番号が記録される。down で失敗すると、戻す先 (失敗したファイルの 1 つ前) の番号が記録される。どちらだったかは、止まったときのログの `msg="migration failed"` の行の `direction=` で確かめる。compose の `migrate` サービスと UDS の entrypoint は up しか流さない。

1. サーバーと、migrate を流すもの (compose の `migrate` サービス、UDS の entrypoint) を止める。`-force` は流れている migrate の完了を待ってから動くので、並べて打つと、当たった番号を巻き戻すおそれがある (`-force` は dirty でない管理表を書き換えずに止まるので、たいていはそこで気付ける)
2. 失敗した理由をログで確かめて、原因を取り除く (例: 重複した行、足りない権限、`statement_timeout`)
3. 失敗したファイルが、DB にどこまで当たっているかを確かめる。1 つのファイルの文は 1 つの transaction で流れるので、普通は何も当たっていない (失敗した up は当たっておらず、失敗した down は戻っていない)。例外は `CREATE INDEX CONCURRENTLY` で、使えない (INVALID の) index が残ることがある。残っていたら `DROP INDEX CONCURRENTLY` で消す (手順は該当する migration のファイルの冒頭に書いてある)

   ```sql
   SELECT i.relname FROM pg_index x JOIN pg_class i ON i.oid = x.indexrelid
     JOIN pg_namespace n ON n.oid = i.relnamespace
    WHERE n.nspname = current_schema() AND NOT x.indisvalid;
   ```

   **`migration failed` の行が無いときは、migrate のプロセスが途中で殺された** (停止の猶予が切れた、接続が切れたなど)。このときは、PostgreSQL がファイルを最後まで流して commit していることがある。失敗したファイルの効果 (表・列・index、書き換えたデータ) が全て当たっている (down なら全て戻っている) なら、記録された番号が正しい。`-force` は記録された番号を受けないので、SQL で dirty だけを外す: `UPDATE schema_migrations SET dirty = false;` (fork の系列なら `schema_migrations_local`)。何も当たっていないなら、下の 4 に進む

4. 管理表を、当たっている番号へ戻す
   - **up で失敗したとき**: 記録された番号のファイルは当たっていない。その系列で、それより 1 つ前のファイルの番号へ戻す。次の `elythia migrate` が、失敗したファイルから流し直す
   - **down で失敗したとき**: 失敗したファイルは戻っておらず、当たったまま。その系列で、記録された番号の次のファイルの番号へ戻す

   ```bash
   # バイナリ直接実行
   elythia migrate -force <番号> -track core
   # Docker Compose (TCP)。配布 image で動かしているなら -f docker-compose.image.yml を足す
   docker compose run --rm --no-deps migrate migrate -config .config/default.yml -force <番号> -track core
   # Docker Compose (UDS)
   docker compose -f compose.uds.yaml run --rm --no-deps mkgo migrate -force <番号> -track core
   ```

5. `elythia migrate` を流し、`elythia doctor` が通ることを確かめてから、サーバーを起動する

`-force` は migration を流さずに、`-track` で指定した系列の管理表だけを書き換え、書き換える前の値をログに出す。**dirty になっている管理表しか書き換えず、番号はその系列のファイルに実在するものしか受けない。** 違う番号を書くと、間の migration が黙って飛ばされるか、当たった migration が次の up でもう一度流れる。本体の migration は流し直してよいようには書かれておらず、例えば `000077` は未処理の登録申請を全て消す ([fork-migrations.md](fork-migrations.md#本体のmigrationに混ぜてしまった場合))。**推測で番号を決めない。** 失敗したファイルの効果が一部だけ残っていて、取り除くか最後まで当てるかを決められないときは、バックアップから戻す。

**`-force` は、記録された番号そのものと、空の管理表を受けない。** 記録された番号への `-force` は、up の失敗では当たっていない migration を飛ばし、down の失敗では当たっている migration を流し直させる。失敗した up のファイルを手で最後まで当てた場合も、手で当てた分を取り除いてから 1 つ前へ戻し、`elythia migrate` に流させる。例外は、3 のプロセスが殺された場合だけ。

その系列の最初のファイル (本体なら `000001`。fork の系列は `900001` などから始まることがある) で止まったときは、`-force` では戻せない。管理表 (`schema_migrations`、fork の系列なら `schema_migrations_local`) を SQL で直す。
- up で失敗したとき: 管理表は最初のファイルの番号で dirty になっているが、そのファイルは当たっていない。原因を取り除いた後に、管理表を `DROP TABLE` する。次の `elythia migrate` が管理表を作り直し、最初のファイルから流す
- down で失敗したとき: 管理表は `-1` で dirty になっているが、最初のファイルは当たったまま。`UPDATE schema_migrations SET version = 1, dirty = false;` (fork の系列なら `schema_migrations_local` と、その系列の最初の番号) で戻す

### 大きな表に index を足す migration

`note` などの大きな表への index は、`CREATE INDEX CONCURRENTLY` で 1 ファイルに 1 本ずつ作る (例: `000054`、`000091`)。`000123`〜`000131` (#3590) も、`000126` を除いてこの形にしている。`000132` (#3612、`note_reaction` の `IDX_note_reaction_userId_id`) と `000140` (#3369、`note` のチャンネルの部分 index `IDX_note_channelId_userId_id`)、`000141` (#4021、`following` の配信の部分 index `IDX_following_followeeId_id_home`)、`000142` (#4164、`drive_file` の本家と同じ index `IDX_55720b33a61a7c806a8215b825`。TS 版から移った DB には元からある)、`000150` (#4263、`user` の凍結中とローカルの削除済みの部分 index `IDX_user_hidden_id`)、`000153`〜`000156` (#4329、`following` の本家と同じ 2 本 `IDX_4ccd2239268ebbd1b35e318754` / `IDX_fcdafee716dfe9c3b5fde90f30`、`note` のローカルのノートの部分 index `IDX_note_local_id`、`chat_message` の未読の DM の部分 index `IDX_chat_message_toUserId_unread`)、`000204` (`user_profile` の確認待ちのコードの部分 index `IDX_user_profile_emailVerifyCode`)、`000205`・`000206` (#4557、`chat_message` のリモートから届いた分の部分 index `IDX_chat_message_uri` と、ルームのメッセージの部分 index `IDX_chat_message_toRoomId_id`)、`000207` (#4557、`drive_file` のフォルダに入っている行の部分 index `IDX_bb90d1956dafc4068c28aa7560`。TS 版から移った DB には本家の全行の index が同じ名前で元からある)、`000208` (#4557、`user` の `usernameLower` の前方一致用の index `IDX_user_usernameLower_prefix`)、`000212`・`000213` (#4583、`drive_file` の本家と同じ index `IDX_92779627994ac79277f070c91e` / `IDX_37bb9a1b4585f8a3beb24c62d6`。TS 版から移った DB には元からある)、`000214` (#4583、`access_token` の本家と同じ index `IDX_bf3a053c07d9fb5d87317c56ee`)、`000215` (#4583、`poll` の本家と同じ index `IDX_7fa20a12319c7f6dc3aed98c0a`)、`000216` (#4583、`hashtag` の `name` の前方一致用の index `IDX_hashtag_name_prefix`)、`000217`・`000218` (#4583、`hashtag` のプロフィールに付けた利用者がいるタグの部分 index `IDX_0c44bf4f680964145f2a68a341` / `IDX_0b03cbcd7e6a7ce068efa8ecc2`。TS 版から移った DB には本家の全行の index が同じ名前で元からある)、`000222` (#4584、`user_profile` のメールアドレスのある行の部分 index `IDX_user_profile_email`) も同じ形。`000126` (`user` の `avatarId` / `bannerId`) は、TS 版から移った DB では作らないための条件を `DO` ブロックで書いており、`DO` の中では `CONCURRENTLY` が使えないので、普通の `CREATE INDEX` で作る。

`000157`〜`000179` (#4330、Elythia が使わない index を落とす) も、`DROP INDEX CONCURRENTLY` を 1 ファイルに 1 本ずつ流す。作るときと同じく書き込みを止めず、下の「始まる前からある transaction の終わりを待つ」と `statement_timeout` / `lock_timeout` の注意も同じく当たる。落とす途中で切られた index は INVALID のまま残るので、流し直せば名前で落ちる。**流す前に、残す側の index (`000123`・`000131`・`000132`・`000140`・`000142` が作るもの) が INVALID になっていないことを下の SQL で確かめる。** INVALID のまま単独列の index を落とすと、その列を引く問い合わせと外部キーの検索が表を全部読む。

`000181`〜`000191` (#4331) は、`note` の配列の 4 列 (`fileIds` / `mentions` / `tags` / `visibleUserIds`) の全体の GIN を、空でない配列だけの部分 index に置き換える。新しい部分 index を作ってから古い index を落とす順なので、索引の無い時間はできない。**ただし、`000181`〜`000184` が途中で失敗して流し直したときは、作りかけ (INVALID) の部分 index を `IF NOT EXISTS` が素通りする。** 失敗して dirty になったら、流し直す前 (`migrate force` の前) に、下の SQL で 4 本の部分 index が INVALID でないことを確かめる (INVALID なら落としてから流し直す)。ただし**旧版を動かしたまま流さない**。旧版の問い合わせは部分 index の条件 (`cardinality(...) > 0`) を書かないので、古い index が落ちた時点から、メンション・ハッシュタグ・添付で引く問い合わせが `note` を全部読む。`000180` は `note` の `fillfactor` を 90 にする設定で、一瞬のロックしか取らない。

`CONCURRENTLY` は書き込みを止めないが、次の点に注意する。

- **migration を流しているあいだ、Elythia は起動しない。** UDS の entrypoint と compose の `migrate` サービスは、migration を流し終えてからサーバーを起動する。作る時間は表の行数に比例する。検証用の DB (ノート 60 万件、`note` の本体 257MB、`note_unread` 10 万行、PostgreSQL 18、キャッシュに載った状態) では、`000123` (チャンネルの部分 index) が 0.34 秒、`000124` (`visibleUserIds` の GIN) が 0.39 秒、`000127` (`note_unread`) が 0.20 秒だった。`000140` は、別の検証用の DB (ノート 200 万件、`note` の本体 333MB、うちチャンネル付き 11.7 万件、PostgreSQL 18.6、キャッシュに載った状態) で 0.53 秒だった。`000141` は、使い捨ての `following` (100 万行、本体 208MB、PostgreSQL 18.6、キャッシュに載った状態) で 0.77 秒だった。`000150` は、使い捨ての `user` (2.2 万行、PostgreSQL 18.6、キャッシュに載った状態) で 0.03 秒だった (index に入るのは凍結・削除の行だけだが、作るときは表を全部読む)。`000155` はノート 60 万件、`000156` は `chat_message` 23 万行 (うち受け取った DM 1.5 万通) の検証用の DB (#4329 の調査、PostgreSQL 18、キャッシュに載った状態) で、それぞれ 0.33 秒と 0.1 秒だった。`000153` / `000154`、`000181`〜`000184`、`000204`、`000205`〜`000208`、`000212`〜`000218`、`000222` は測っていない (`000181`〜`000184` は `note` の行数で見積もる。部分 index に入るのは空でない配列の行だけだが、作るときは表を全部読む)。本番の行数では測っていないので、`SELECT count(*) FROM note;` (`000141`・`000153`・`000154` なら `following`、`000150`・`000208` なら `"user"`、`000204`・`000222` なら `user_profile`、`000156`・`000205`・`000206` なら `chat_message`、`000207`・`000212`・`000213` なら `drive_file`、`000214` なら `access_token`、`000215` なら `poll`、`000216`〜`000218` なら `hashtag`) で見積もる
- **止めずに済ませたいときは、旧版を動かしたまま同じ SQL を先に流してよい。** どれも `IF NOT EXISTS` なので、後で migration が流れたときは名前で何もしない。index を足すだけの migration に限る (旧版のサーバーが、知らない index があっても動くため)
- **`000126` は、作るあいだ `user` への書き込みを止める。** 止まる時間は `user` の行数に比例する (規模の例: 利用者 22,000 人の DB で 2 本合わせて 50ms)。先に流すなら、書き込みの少ない時間帯にする。**`user` に書き込み中の長い transaction があると、`000126` はその終わりを待ち、待っているあいだも後から来た `user` への書き込みが全て後ろに並ぶ。** 下の `lock_timeout` を 0 にして流すときは、待ちが切られずに続くので、この意味でも書き込みの少ない時間帯を選ぶ
- **`000219` は、一瞬だけ `note_unread` と `user` の読み取りも止める。** 表は読まないのですぐ終わるが、長い transaction (バックアップの `pg_dump` など) があるとその終わりを待ち、待っているあいだは後から来た読み取りも後ろに並ぶ。旧版を動かしたまま流すときは、バックアップの時間を避ける
- **`CONCURRENTLY` は、始まる前からある transaction が全て終わるのを待つ。** 長い transaction (バックアップの `pg_dump` など) が走っていると、その終わりまで進まない。待っているあいだも書き込みは止めないが、migration は終わらない
- **DB やロールに `statement_timeout` / `lock_timeout` を設定していると、`CONCURRENTLY` が途中で切られる。** `statement_timeout` は作る時間全体に、`lock_timeout` は古い transaction の終わりを待つ部分に効く。どちらで切られても使えない (INVALID の) index が残り、管理表は dirty になる (下の項目と [マイグレーションが途中で止まったとき (dirty)](#マイグレーションが途中で止まったとき-dirty) で戻す)。設定は、Elythia と同じユーザーで同じ DB に繋いで `SHOW statement_timeout;` と `SHOW lock_timeout;` で確かめる (どちらも `0` なら切られない)。migration のあいだだけ両方を 0 にするには、接続の `options` で上書きする (バックアップの取得が自分の transaction で同じ設定を 0 にしているのと同じ考え方。[backup.md](backup.md))。`elythia migrate` は環境変数 `PGOPTIONS` を読む

  ```bash
  # バイナリ直接実行
  PGOPTIONS='-c statement_timeout=0 -c lock_timeout=0' elythia migrate -direction up
  # Docker Compose (TCP)
  docker compose run --rm --no-deps -e PGOPTIONS='-c statement_timeout=0 -c lock_timeout=0' migrate migrate -config .config/default.yml -direction up
  # Docker Compose (UDS)
  docker compose -f compose.uds.yaml run --rm --no-deps -e PGOPTIONS='-c statement_timeout=0 -c lock_timeout=0' mkgo migrate -direction up
  # 先に psql で流すなら、同じ接続で先に SET する
  psql ... -c 'SET statement_timeout = 0' -c 'SET lock_timeout = 0' -c 'CREATE INDEX CONCURRENTLY IF NOT EXISTS ...'
  ```

- **途中で失敗すると、使えない (INVALID の) index が名前ごと残る。** 次に流すと `IF NOT EXISTS` が名前で何もしないので、**使えない index が残ったまま migration が成功扱いになる**。流し直す前に、INVALID の index が無いかを見る

  ```sql
  -- 000123〜000132 (#3590 / #3612)、000140 (#3369)、000141 (#4021)、000142 (#4164)、000150 (#4263)、000153〜000156 (#4329)、000181〜000184 (#4331)、000204、000205〜000208 (#4557)、000212〜000218 (#4583)、000222 (#4584) の index に絞る。別の migration なら、その migration が作る名前に置き換える
  SELECT i.relname FROM pg_index x JOIN pg_class i ON i.oid = x.indexrelid
    JOIN pg_namespace n ON n.oid = i.relnamespace
   WHERE n.nspname = current_schema() AND NOT x.indisvalid
     AND i.relname IN ('IDX_note_channelId_id_desc', 'IDX_NOTE_VISIBLE_USER_IDS', 'IDX_user_isSuspended_id',
                       'IDX_user_avatarId', 'IDX_user_bannerId', 'IDX_e637cba4dc4410218c4251260e',
                       'IDX_antenna_note_unread_noteId', 'IDX_channel_note_unread_noteId',
                       'IDX_promo_read_noteId', 'IDX_following_followeeId_notify_normal',
                       'IDX_note_reaction_userId_id', 'IDX_note_channelId_userId_id',
                       'IDX_following_followeeId_id_home', 'IDX_55720b33a61a7c806a8215b825',
                       'IDX_user_hidden_id', 'IDX_4ccd2239268ebbd1b35e318754',
                       'IDX_fcdafee716dfe9c3b5fde90f30', 'IDX_note_local_id',
                       'IDX_chat_message_toUserId_unread', 'IDX_note_fileIds_nonempty',
                       'IDX_note_mentions_nonempty', 'IDX_note_tags_nonempty',
                       'IDX_note_visibleUserIds_nonempty', 'IDX_user_profile_emailVerifyCode',
                       'IDX_chat_message_uri', 'IDX_chat_message_toRoomId_id',
                       'IDX_bb90d1956dafc4068c28aa7560', 'IDX_user_usernameLower_prefix',
                       'IDX_92779627994ac79277f070c91e', 'IDX_37bb9a1b4585f8a3beb24c62d6',
                       'IDX_bf3a053c07d9fb5d87317c56ee',
                       'IDX_7fa20a12319c7f6dc3aed98c0a',
                       'IDX_hashtag_name_prefix', 'IDX_0c44bf4f680964145f2a68a341',
                       'IDX_0b03cbcd7e6a7ce068efa8ecc2', 'IDX_user_profile_email');
  ```

  名前で絞るのは、別の作業の index を消さないため。例えば `REINDEX CONCURRENTLY` の途中には `<名前>_ccnew` という INVALID の index ができ、その `REINDEX` が失敗するとそのまま残る。失敗して残ったものは作っている最中ではないので、下の `pg_stat_progress_create_index` の確認をすり抜ける。migration の index と取り違えて消すと、その作業の後始末の手がかりを失う

  **作っている最中の index も INVALID に見える。** 別の `elythia migrate` (別のコンテナや、先に流した psql) がまだ作っていないかを、次で確かめる。`index_relid` に同じ index が出ているあいだは消さない

  ```sql
  SELECT pid, relid::regclass AS "table", index_relid::regclass AS "index", phase
    FROM pg_stat_progress_create_index;
  ```

  作っているものが無ければ、`DROP INDEX CONCURRENTLY IF EXISTS "<名前>";` で消す。管理表の戻し方は [マイグレーションが途中で止まったとき (dirty)](#マイグレーションが途中で止まったとき-dirty) にある

### frontend を本体へ取り込んだ版へ上げる (#3379)

この版から、同梱の frontend は submodule (`third_party/misskey`) ではなく、本体の `frontend/` からビルドして配る。UDS 構成 (`compose.uds.yaml`) で運用している場合は、compose の bind mount の元と、frontend のビルドの出力先が変わる。**手順どおりに進めないと、frontend の配信物が空になり 404 を返す。**

`compose.uds.yaml` がまだ `third_party/misskey` を mount している間は、`make uds-frontend-build` / `uds-build` / `uds-up` / `uds-restart` (と、それらを呼ぶ `uds-update` / `uds-rebuild`) がエラーで止まる (`make uds-layout-check`)。新しい `frontend/built` を作っても誰も mount せず、古い frontend を警告無しで配り続けるのを防ぐため。下の 1 で mount を向け直すと通る。

変わるもの:

| | これまで | この版から |
|---|---|---|
| frontend のビルドの出力先 (`make uds-frontend-build`) | `third_party/misskey/built` | `frontend/built` |
| compose の bind mount (`/frontend`) | `./third_party/misskey/built` | `./frontend/built` |
| compose の bind mount (`/misskey/packages/frontend/assets`) | `./third_party/misskey/packages/frontend/assets` | `./frontend/packages/frontend/assets` |

#### 1. 配信物を git の管理の外へ退避する

submodule を外すコミットを pull したとき、submodule の作業ツリー (`built/` を含む) が残るかどうかは git の版と設定で変わる。配信中のものを git の操作から切り離すため、先に退避して mount を向け直す。

```bash
SAVE=/srv/mk-frontend-save     # git の管理の外。運用に合わせて選ぶ
mkdir -p "$SAVE"
cp -a third_party/misskey/built "$SAVE/built"
cp -a third_party/misskey/packages/frontend/assets "$SAVE/assets"
```

`compose.uds.yaml` の 2 行を、退避した先の絶対パスへ書き換える。

```yaml
      - /srv/mk-frontend-save/built:/frontend:ro
      - /srv/mk-frontend-save/assets:/misskey/packages/frontend/assets:ro
```

```bash
make uds-restart     # 起動し直して、配信アセットを検証する
```

#### 2. 新しい版を pull する

```bash
git pull --ff-only
```

#### 3. `frontend/` からビルドする

```bash
mkdir -p .tmp && rm -f .tmp/uds-frontend-build.log   # 前回のログの exit= を読まないように消す
nohup setsid sh -c 'make uds-frontend-build; echo "exit=$?"' > .tmp/uds-frontend-build.log 2>&1 &
# 終わるまで待つ (数分かかる)。最後の行が exit=0 であることを確かめる
until grep -q '^exit=' .tmp/uds-frontend-build.log 2>/dev/null; do sleep 10; done
tail -n 1 .tmp/uds-frontend-build.log | grep -qx 'exit=0' && echo OK || echo "失敗した。.tmp/uds-frontend-build.log を見る"
```

出力先は `frontend/built` で、まだどこからも mount されていないので、ビルドの途中でも配信には影響しない。**終わる前や失敗したまま 4 へ進まないこと** — 空や作りかけの `frontend/built` を mount することになり、404 を返す。失敗したら、1 で退避した配信物を mount したまま直してやり直す。

#### 4. compose を新しいパスへ向ける

`compose.uds.yaml` の 2 行を書き換える。build-arg に `MKGO_FRONTEND_VERSION` が残っていれば消してよい (#3379 で廃止した。残っていても使われない)。

```yaml
      - ./frontend/built:/frontend:ro
      - ./frontend/packages/frontend/assets:/misskey/packages/frontend/assets:ro
```

#### 5. image を作り直して再起動する

image の静的アセットと絵文字の COPY 元が変わるので、作り直しが要る。

```bash
mkdir -p .tmp && rm -f .tmp/uds-build.log   # 前回のログの exit= を読まないように消す
nohup setsid sh -c 'make uds-build; echo "exit=$?"' > .tmp/uds-build.log 2>&1 &
until grep -q '^exit=' .tmp/uds-build.log 2>/dev/null; do sleep 10; done
tail -n 1 .tmp/uds-build.log | grep -qx 'exit=0' && echo OK || echo "失敗した。.tmp/uds-build.log を見る"
# OK と出たときだけ再起動する。失敗したまま再起動すると、古い image で新しい mount を読む
make uds-restart
```

`make uds-restart` の最後の検証 (`deploy/check-frontend-entry.sh`) が通れば切り替えは終わり。

#### 6. 片付け (submodule を外す版を pull した後)

submodule を外す版 (#3379 の段階 P4d-2) を pull しても、git は作業ツリーの `third_party/` を消さず、未追跡のディレクトリとして残す。Elythia はもう読まないので消してよい。**消す前に、compose が 4 で `frontend/` を向いていることを確かめる。** `make uds-layout-check` は、`compose.uds.yaml` がまだ `third_party/misskey` を mount していれば止まる。

```bash
# layout-check が止めたら何も消さない (行を並べるだけだと、止まっても次の行が走る)
if make uds-layout-check; then
  git config --remove-section submodule.third_party/misskey 2>/dev/null || true
  # third_party/ の中には、以前 docker の中で pnpm install した root 所有のファイルが
  # 残っていることがあり、一般ユーザーの rm では消しきれない。使い捨てのコンテナで消す
  docker run --rm -v "$PWD":/w alpine rm -rf /w/third_party
  rm -rf .git/modules/third_party
fi
```

Docker Compose 構成 (`compose.uds.yaml` が無い) でも同じ手順でよい。`make uds-layout-check` は `compose.uds.yaml` が無ければ素通りする。

`.git/config` に残る submodule の設定 (`[submodule "third_party/misskey"]`) も外す。gitlink が無くなった後は `git submodule deinit` が対象を見つけられないので、`git config` で消す。

`.git/modules/third_party` は、submodule の git ディレクトリが残っている場所。通常の clone (`.git` がディレクトリ) を前提にしている。`git worktree` で作った作業ツリーでは `.git` がファイルで、場所が変わるので、この部分は消さなくてよい (残っても動作には影響しない)。

退避した `$SAVE` は、新しい版で問題が無いことを確かめてから消す。

### 実行バイナリを `elythia` 1 つにまとめた版へ上げる (#3394)

この版から、実行バイナリは `elythia` 1 つになり、用途をサブコマンドで呼び分ける。旧名のバイナリは置かない (配布イメージの `/app/migrate` の互換を除く。下を参照)。**引数無しの `elythia` はサーバーを起動せず、使い方を出して exit 2 で終わる**ので、旧名から機械的に置き換えただけの起動行はその場で止まる (黙って別の動作にはならない)。

| | これまで | この版から |
|---|---|---|
| 起動 | `misskey -config <path>` | `elythia serve -config <path>` |
| migration | `migrate -config <path> -direction up` | `elythia migrate -config <path> -direction up` |
| 後始末バッチ | `backfill-<名前> ...` | `elythia backfill <名前> ...` |
| healthcheck | `misskey -healthcheck -config <path>` | `elythia healthcheck -config <path>` |
| doctor / fsck / config-dump | `misskey -config <path> -doctor` など | `elythia doctor -config <path>` など (`fsck` の `-fix` はそのまま) |
| route の dump | `misskey -config <path> -dump-routes -dump-routes-out <file>` | `elythia dump-routes -config <path> -dump-routes-out <file>` |
| image の中のパス | `/app/misskey`・`/app/migrate`・`/app/backfill-<名前>` | `/app/elythia` (`Dockerfile` / `Dockerfile.bundled` の配布イメージには、互換のための `/app/migrate` もある。下を参照)。`PATH` に `/app` が入るので `docker exec <container> elythia ...` で呼べる |
| image の ENTRYPOINT / CMD | `["/app/misskey"]` / `["-config", ".config/default.yml"]` | `["/app/elythia"]` / `["serve", "-config", ".config/default.yml"]` |
| `make build` の出力 | `built/misskey` | `built/elythia` |

各 flag の名前と意味は変わらない。サブコマンドの後ろに、これまでと同じ flag を渡す。

**配布イメージの `/app/migrate` は 2.x の間だけ残す。** `Dockerfile` / `Dockerfile.bundled` の image (`ghcr.io/elythia-network/elythia` の `latest` / `bundled` とリリースのタグ) には `/app/migrate` が `elythia` への symlink として入っていて、その名前で起動すると以前の flag のまま `elythia migrate` として動く。古い compose の `migrate` サービス (`entrypoint: ["/app/migrate"]`) のまま新しい image を pull しても migration は止まらない。**3.0 で撤去する**ので、それまでに compose を新しいものへ差し替えること。他の旧名 (`/app/misskey`・`/app/backfill-<名前>`) は残さない。**UDS の image (`deploy/uds/Dockerfile.mkgo`) には `/app/migrate` を置かない** (entrypoint が `elythia migrate` を呼ぶので要らない)。

構成ごとに手で直すもの:

- **Docker Compose (TCP / bundled)**: リポジトリの `docker-compose.yml` / `docker-compose.image.yml` は追従済み。手元で書き換えている場合は、`migrate` サービスの `entrypoint: ["/app/migrate"]` を `["/app/elythia"]` に、`command` の先頭に `"migrate"` を足す。`app` に `command: ["-config", ...]` を足している場合は先頭に `"serve"` を足す (足さないと exit 2 で起動しない)。healthcheck を足している場合は `["CMD", "/app/elythia", "healthcheck", "-config", ".config/default.yml"]` にする
- **Docker Compose (UDS)**: image の entrypoint (`deploy/uds/mkgo-entrypoint.sh`) が `elythia migrate` → `elythia serve` を呼ぶので、`compose.uds.yaml` の書き換えは要らない (`compose.uds.yaml.example` の healthcheck は curl で `/healthz` を叩くだけで、バイナリ名に依存しない)。image を作り直して再起動する。手で `docker compose exec mkgo /app/migrate ...` を叩いていた手順は `elythia migrate ...` に変わる。UDS image の entrypoint は、引数を渡すと migrate と serve をせずにそのまま `elythia` に渡すので、`docker compose -f compose.uds.yaml run --rm --no-deps mkgo backfill <名前> ...` の形でも流せる
- **バイナリ直接実行 (systemd)**: `ExecStart` を `<dir>/elythia serve -config <path>` に変える。`make build` は `built/elythia` を作り、古い `built/misskey` は残るので消しておく
- **監視・スクリプト**: `-healthcheck` / `-doctor` / `-fsck` / `-config-dump` / `-dump-routes` の flag で呼んでいるものはサブコマンドに直す
- **ソースから使っている場合**: `make plugins` (`make build` も呼ぶ) を一度回す。プラグインの組み込み用の生成物の置き場所が `cmd/misskey/` から `cmd/elythia/` に変わり、古い checkout に残った `cmd/misskey/plugins_generated.go` を回さないままにすると `go build ./...` が落ちる (`make plugins` が消す)

**後始末バッチは、流す image の版の呼び方に合わせる。** この版より前の image には `elythia` が無いので、旧版のまま流すときは `--entrypoint /app/backfill-<名前>` を使う。

### Go のモジュールパスを変えた版へ上げる (#3394)

この版から、Go のモジュールパスが `github.com/shiroha-a/mk` から `github.com/elythia-network/elythia` に変わる。プラグインを組み込んでおらず、自前のビルドで `-ldflags -X` を渡していない構成では、手で直すものは無い。**自前のビルドで `-X github.com/shiroha-a/mk/internal/config.MkGoVersion=...` のように渡している場合は、パスを書き換える。** 古いパスの `-X` は link が警告なしに無視するので、版と commit が空のまま出荷される。

**プラグインを `plugins/` に置いている場合は、プラグインの側も新しいパスに追従した版へ上げる。** 古いパスのままのプラグインがあると、`make build` (Docker のビルドと `build-with-plugins` も同じ) は、プラグインの組み込み用のコードを作る段階で次のように止まる (黙って動かない状態にはならない)。

```
pluginbuild: plugins/foo: go.mod が以前のモジュールパス github.com/shiroha-a/mk を参照しています。…
```

- 同梱プラグイン (`plugins/status` / `plugins/trustlevel`) は追従済み
- 運営者のリポジトリから `build-with-plugins` を呼んでいる場合も、`plugins:` に並べたプラグインの ref を、追従した版へ上げる。**逆に、本体をこの版より前に固定したまま、プラグインの ref に `main` のような動く名前を渡していると、プラグインが追従した時点でビルドが止まる**ので、本体とプラグインは組にして上げる
- 自分で書いたプラグインの直し方は[プラグインの互換性](plugins/compatibility.md#go-のモジュールパスの変更-3394)にある
- `go.mod` だけを直して `.go` の import を直し忘れると、`go build` が `no required module provides package github.com/shiroha-a/mk/...` で止まる

**この版より前へ戻すときは、プラグインも追従する前の版へ戻す。** 本体だけを戻すと、追従した後のプラグインが古い本体に合わず、ビルドが止まる。

### プラグインのマニフェストの名前を変えた版へ上げる (#3400)

この版から、プラグインのマニフェストは `mk-plugin.yml` ではなく `elythia-plugin.yml` を読む。プラグインを組み込んでいない構成では、手で直すものは無い。

- **`plugins/` に置いたプラグインは、マニフェストの名前を変えた版へ上げる** (自分で書いたプラグインなら、ファイルの名前を変えるだけでよい)。旧名のままだと、`make build` (Docker のビルドと `build-with-plugins` も同じ) が、名前を変えるよう案内して止まる。直し方は[プラグインの互換性](plugins/compatibility.md#マニフェストの改名-3400)にある
- **`disabled: true` で外して置いたままのプラグインも止まる。** 名前を変えるか、`plugins/` から取り除く
- 同梱プラグイン (`plugins/status` / `plugins/trustlevel`) は追従済み
- `Peered` を宣言しているプラグインは、nodeinfo の宣言の名前も変わる (`mkGoPlugins` → `elythiaPlugins`)。相手がこの版より前のあいだは、プラグインどうしの連合が止まる。相手が上げれば戻る
- この版より前へ戻すときは、プラグインも名前を変える前の版へ戻す

### リポジトリとイメージの置き場所を移した版へ上げる (#3394)

2.0.0 から、リポジトリは `Elythia-Network/elythia`、配布イメージは `ghcr.io/elythia-network/elythia` に移った。旧 URL (`https://github.com/shiroha-a/mk`) は GitHub が転送するので git の操作は続けて使えるが、**旧イメージ `ghcr.io/shiroha-a/mk` は移した時点で更新が止まっている** (エラーにはならず、古い版のまま動き続ける)。

- **Docker Compose (docker ブランチ)**: docker ブランチの `README.md` の「更新」の手順 (`git fetch` と `git reset --hard`) で compose を取り直す。新しい compose は既定で新しいイメージを使う。`.env` の `MK_IMAGE` や `docker-compose.override.yml` でイメージを指定しているなら、`ghcr.io/elythia-network/elythia:<タグ>` に書き換える
- **Docker Compose (ソースからビルド) / UDS / バイナリ直接実行**: イメージは手元で作るので、変えるものは無い。remote の URL は転送で動くが、`git remote set-url origin https://github.com/Elythia-Network/elythia.git` で直しておく
- **`build-with-plugins` を呼んでいる場合**: `uses:` を `Elythia-Network/elythia/.github/workflows/build-with-plugins.yml@<タグ または コミット SHA>` に、`mk_repository` を渡しているなら `Elythia-Network/elythia` に書き換える
- **DB**: migration `000116` が、`meta.repositoryUrl` / `meta.feedbackUrl` のうち以前の既定値のままの行を新しい URL にする。自分で設定した値には触らない
- 2.0.0 より前の版のイメージは、以前の置き場所 (`ghcr.io/shiroha-a/mk`) に残っている

### `uploadableFileTypes`を空にしたロールが全部の型を拒否するようになった版へ上げる

この版から、ロールのポリシーと基本のポリシーの`uploadableFileTypes`(アップロードできるファイルの種類)を**空の一覧**にしていると、モデレーター以外は**どの種類のファイルも上げられなくなる**。本家と同じ扱いで、空の一覧は「何も許さない」の意味になる。以前の版は、空の一覧を未設定とみなして既定の許可(`text/*`・`image/*`など)に戻していた。

止まるのは画面からのアップロードだけではない。利用者のドライブへファイルを置く処理は同じ判定を通るので、次のものも失敗するようになる。

- データの書き出し(設定の「インポートとエクスポート」)。書き出したJSON・CSV・zipを、その利用者のドライブに置くため。本家も同じ
- プラグインが管理するアカウント(bot)のアバターとバナーの取り込み。そのアカウントがモデレーターでなければ、そのアカウントに当たるロールの値で判定される

- 当たるのは、管理画面でこの欄を**空にして保存したことがある**ロールと基本のポリシーだけ。欄に触らずに保存したロールや、「ベースロールの値を使用」(`useDefault`)にしてあるロールは変わらない
- 上げる前に、管理画面の「ロール」で各ロールと基本のポリシーの「アップロード可能なファイル種別」が空になっていないかを見る。既定に戻したいロールは「ベースロールの値を使用」をオンにし、基本のポリシーは欄に許可する種類(既定と同じなら`text/*`・`application/json`・`image/*`・`video/*`・`audio/*`の5つ)を書いて保存する
- モデレーター・管理者・初期ユーザーは、ポリシーに関係なく上げられる
- プラグインがこのポリシーを返す場合は、nilでない空のslice(`[]string{}`・`[]any{}`)が空の一覧になる。型付きのnil(`[]string(nil)`・`[]any(nil)`)は、そのcontributionを出さなかったのと同じに扱う([プラグインの書き方](plugins/authoring.md))

### id に知らない値を書いていたサーバーを上げる (#4556)

設定の`id`に、`aidx` / `aid` / `meid` / `meidg` / `ulid` / `objectid`以外の値を書いていると、起動も`elythia migrate`などのサブコマンドも、設定の読み込みで止まる。空か、行が無いときは、これまでどおり`aidx`になる。

以前の版は、知らない値を黙って`aidx`として動かしていた。**`meidg`も知らない値だったので、`id: meidg`のまま上げると、新しく作るIDが`aidx`から`meidg`に変わる。** `id`が`meidg`か、上の一覧に無い値のときは、上げる前に次のどちらかに決める。

| これまでの経緯 | 書く値 |
|---|---|
| 最初から Elythia で動かしている (DB の ID はすべて`aidx`) | `id: aidx` |
| `id: meidg`の本家から移した (移す前の行は`g`で始まる24文字、移した後の行は`aidx`の16文字) | 下のとおり |

本家から移したサーバーでは、方式の違う行がすでに混ざっていて、どちらを選んでも完全には直らない。

- **`id: meidg`** — これから作る行は、すべての行より新しい側に並ぶ。移した後に作った`aidx`の行は、並び順では最も古い側になり、作成日時も読めない。**リモートノートの掃除 (`enableRemoteNotesCleaning`) などの「古いものを消す」処理は、`aidx`の行を年齢に関係なく期限切れとして扱う。** 消えると困るなら、掃除を止めてから上げる
- **`id: aidx`** — 今と同じ動きのまま。移す前の`meidg`の行が、これから作る行より新しい側に並び続け、作成日時は誤った未来の日時 (2040年ごろ) になる。掃除は`meidg`の行を消さない

DB の行がどちらの方式かは、`SELECT id FROM "user" ORDER BY id LIMIT 5;`と`SELECT id FROM "note" ORDER BY id DESC LIMIT 5;`で確かめられる。

### 2.1.0 以前から上げた直後の再投函 (#4275)

**2.1.0 以前の版から上げると、上げる前後で再投函を防ぐ鍵が重ならないので、上げる前に処理したリクエストを上げた後の版は見分けられず、同じリクエストが上げた後に 1 回ずつ通ることがある。** 行き先が 2.2.0 以降のどの版でも同じで、2.2.0 からそうなっている (#4275 で増えたものではない)。

- 受信の再投函を防ぐ鍵 (`internal/queue/processors/inbox_replay.go`) は、1.3.0〜2.1.0 は activity の id から作っていた (1.3.0 より前はこの確認が無い)。2.2.0 からは署名が覆う Date ヘッダーと本文のダイジェスト (`Digest` ヘッダー) から作るので、2.1.0 以前が覚えた鍵を新しい版は見ない
- 捕まえた署名付きのリクエストを投げ直されると、`Undo(Follow)` や `Undo(Block)` のような状態を戻す活動が効いてしまう
- 2.2.0 以降の版から上げるときは、鍵の作り方が同じなので何もしなくてよい

### 切り戻し

`schema_migrations` のバージョンが進んでいるので、バイナリだけ戻すと古い Elythia が新しいスキーマを読むことになる。追加のみのマイグレーション (`ADD COLUMN` / `CREATE TABLE` / `CREATE INDEX`) であれば旧バイナリのサーバーは動くが、破壊的な変更を含むリリースでは `make migrate-down` (1 段) を必要な回数繰り返して戻す。リリースノートで破壊的変更の有無を確認すること。

**旧版の `migrate` は、自分の知らない版まで進んだ DB に当たると止まる** (`no migration found for version N`)。compose の `migrate` サービスと UDS の image は起動の前に migration を流すので、追加のみの版でも、**新しい版のまま migration を旧版の最後の版まで戻してから**旧版へ切り替える。2.0.0 から 1.5.0 へ戻す手順は [1.5.0 から 2.0.0 へ上げる](upgrade/2.0.0.md#150-へ戻す)。

> **`elythia migrate -direction down -track core` を `-steps` 無しで本番で叩かないこと。** `-steps` を省くと「全部」の意味になり、全 down マイグレーションが走って 全テーブルが消える。down には `-track core` (本体) か `-track local` (fork の系列、[fork の独自 migration](fork-migrations.md)) の指定が必須で、省くと何もせずに終了コード 2 で止まる。
>
> **down が用意されていても戻せない migration がある。** `000081` は孤児行を、`000082` は chat room の owner が持つ membership / 招待行を DELETE するが、どちらも削除した行の内容を保存していないので down は no-op。詳細は [TS版からの移行](migration-from-ts.md#破壊的なマイグレーション)。

Misskey TS へ戻すことは保証しない (#3191)。戻す場合の注意と、今どこまで戻れるかは[TS版からの移行](migration-from-ts.md#misskey-tsへのロールバック)を参照。

## 後始末バッチ

SQL migration として書けない一回限りの正規化は、`elythia backfill <名前>` で流す。**migration と
違って自動では走らない**ので、運用者が明示的に実行する必要がある。

**稼働中の本体プロセスに影響しない使い捨てコンテナ**で流す。entrypoint を `/app/elythia` に
差し替えて、サブコマンドを渡す。`docker-compose.yml` の `migrate` サービスと同じ手法。

### `backfill chat-reads` — 移行元のチャット(DM)の既読を引き継ぐ (#3653)

Misskey TS / CherryPick から移行したサーバーで、移行の前に受け取った DM がすべて未読になり、
チャットの未読バッジが消えない問題を直す。本家は DM の既読を Redis にだけ持ち、
`chat_message.reads` を書かないため。**`-before` (移行した時点) は必須**で、指定が無いと
何もせずに止まる。手順・判定の仕方・Redis の記録が無いときの `-assume-read` は
[TS版からの移行](migration-from-ts.md#55-チャットdmの既読を引き継ぐ)にまとめてある。

```bash
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill chat-reads \
  -config /app/.config/default.yml -before 2026-10-01T00:00:00+09:00 -dry-run
```

**無指定で書き込み、`-dry-run` で抑止する**側の作法 (`backfill instance-counts` と同じ)。
冪等で、`-from <message id>` で途中から再開できる。**`--no-deps` は db / redis を起動しない**ので、
stack を止めているなら先に `docker compose up -d db redis` で起こしておく (配布の image の構成は
`-f docker-compose.image.yml` を付ける。UDS 構成は `-f compose.uds.yaml` を付け、`app` を `mkgo` に、
`db redis` を `postgres valkey` にする)。`-before` が移行より
遅いことが分かったとき (本家の記録より `-too-late-margin` (既定 5 分) を越えて新しい DM がある) は、
何も書かずに止まる。今より後の `-before` は受け付けない。

### `backfill instance-counts` — instance の `notesCount` / `usersCount` を数え直す (#3330)

`instance.notesCount` / `usersCount` (`federation/instances` の `notesCount` / `usersCount`、
`+notes` / `+users` の並び順) は、#3330 まで Elythia が動かしていなかった。それより前に
Elythia が作った instance 行は **`notesCount` が 0、`usersCount` が行を作ったときの 1 のまま**
残っている。#3330 からリモートの投稿・利用者の取り込みで増減を積むようになったが、
積むのは差分なので過去の分は埋まらない。このバッチで実件数へ数え直す。

**数え方は本家の instance chart の total と同じ** (`chart/charts/instance.ts` の
`tickMajor`)。

| 列 | 数えるもの |
|---|---|
| `notesCount` | `note."userHost"` がその host の行。renote も含む |
| `usersCount` | `user.host` がその host の行。削除済み (`isDeleted`)・凍結中も含む |

本家の集計列は累積値で、投稿の作成 (`NoteCreateService`、renote を含む全経路) で足し、
`NoteDeleteService` で引き、利用者は `ApPersonService.createPerson` で足すだけで引かない。
リモートのアカウント削除 (`DeleteAccountProcessorService`) は投稿も利用者の行も直接
消すので、**どちらの列も引かない**。長く動いた本家の値は実件数より大きくなりうるが、
その履歴は DB に残らないので復元できない。そのため本家自身が chart に使う
「いまの実件数」を正とする。**`meta.enableStatsForFederatedInstances` に関係なく
数え直す** (本家は設定が false の間は積まない)。

instance 行の無い host は数えない (行を作らない)。値が既に正しい行は書かない
(`IS DISTINCT FROM` で外れる) ので、何度流しても同じ結果になる。

```bash
# まず差分を見る (書き込まない)
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill instance-counts \
  -config /app/.config/default.yml -dry-run

# 実行
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill instance-counts \
  -config /app/.config/default.yml -batch 100 -sleep-ms 200
```

**`--no-deps` を付ける** (理由は `backfill emoji-system-file` と同じ)。UDS 構成では
サービス名が `mkgo` になる (`docker compose -f compose.uds.yaml run --rm --no-deps
--entrypoint /app/elythia mkgo backfill instance-counts ...`)。**バイナリが入るのはこのバッチを
含む版のイメージから**なので、先にイメージを作り直す。バイナリ直接実行なら
`go run ./cmd/elythia backfill instance-counts -config .config/default.yml -dry-run`。

**無指定で書き込み、`-dry-run` で抑止する**側の作法 (`backfill avatar-public-url` と同じ)。

出力は差分のある行ごとに `instance <host> notesCount <旧> -> <新> usersCount <旧> -> <新>`、
最後に `done [...]: scanned=<走査した instance 行> changed=<差分のあった行>
notesCountDelta=<新 - 旧の合計> usersCountDelta=<同>`。本実行の `changed` は書いた行数。
中断したら `-from <最後に出た cursor>` で続きから流せる (失敗したバッチは 1 本の
UPDATE なので、まるごと書かれていない)。

**TS から引き継いだ DB では、値が下がる行 (差分がマイナス) が出るのが正常。** TS 版が
積んだ累積値は、リモートのアカウント削除で投稿と利用者の行が消えても引かれないので、
実件数より大きく残っている。このバッチはそれを実件数へ下げる。

**#3330 を含む版に上げてから流す。** それより前の版で流すと、値は直っても以後の
増減を積まないので、また実件数から離れていく。

**負荷とロック。** instance 行を id 順に `-batch` 件ずつ区切り、1 バッチを
**数える SELECT と書く UPDATE の 2 文**で処理する。件数は host ごとに
`note."userHost"` / `user.host` の index の該当範囲だけを読む (note の全件走査には
ならない。ローカルの投稿は読まない。どちらの index も本家の初期 migration が作り、
Elythia の `000001` も作るので、TS から引き継いだ DB でも Elythia 生まれの DB でもある)。
数える文は行ロックを取らない。書く文は数えた値を `VALUES` で受け取るだけで集計を
含まず、値が変わる行だけを書くので、instance 行のロックを持つのはその短い UPDATE の
間だけになる (その間、同じ行を更新する処理 — 受信時の `latestRequestReceivedAt` の
更新や集計列の書き込み — は待たされる)。**1 本の `UPDATE ... FROM (集計)` にしない**
こと: `MATERIALIZED` の CTE でも planner が Nested Loop を選ぶと「1 行数えて書く →
次を数える」が交互に進み、先に書いた行のロックを残りの集計の間ずっと握る。
読む量の目安は「リモートの投稿の総数 + リモートの利用者の総数」の index 範囲で、
1 バッチの数える時間はその中で最も投稿の多い host に引っ張られる
(手元の計測: 合成した note 500 万行・instance 5000 行で、投稿 100 万件の host を含む
100 件分の集計が 64ms、index がキャッシュに載り visibility map が埋まった状態。本番では
ディスク読みと heap の確認でこれより遅くなる)。`-sleep-ms` で間を空けられる。

**稼働中に流すと、少しずれうる。** 本体はリモートの投稿・利用者の増減を 30 秒の窓で
合算してから書く (`instance.CounterBuffer`)。バッチは集計した時点の件数を書くので、

- **集計より前に取り込まれ、まだ窓の中にある分は二重に数えられる** (集計に入り、窓の
  書き込みでもう一度足される)
- **集計の後・書き込みの前に窓が書いた分は失われる** (バッチの値で上書きされる。
  書く時点で値が既に一致していればその行は書かない)

どちらも 1 host あたり「窓 1 つ分 + 1 バッチの時間」のあいだの増減が上限で、
集計列は best-effort の統計なので許容している。気になるなら空いている時間帯に
流すか、終わってから `-dry-run` をもう一度当てて差分を見る (もう一度流しても同じ
大きさのずれが起こりうるので、0 にならないことはある)。

**Elythia の再起動と重ねない。** 起動時の `RecomputeFollowCounts` も instance の複数行を
1 本の UPDATE で書くので、バッチの書き込みと重なると行を取る順が食い違い、まれに
deadlock で片方が失敗する (バッチ側は id の順に渡しているが、行を取る順は planner
次第)。バッチが落ちたら `-from` で流し直せばよい。

### `backfill channel-users-count` — チャンネルの `usersCount` を数え直す (#3369)

チャンネルの `usersCount` (`channels/*` が返すチャンネルの `usersCount`。frontend は
「{n}人が参加中」と出す) は、本家では**そのチャンネルに投稿した人の数**で、
投稿を作ったときにその人の最初の投稿なら 1 足す。#3369 まで Elythia は**フォロー・解除で増減**して
おり、投稿では増やしていなかった。#3369 から本家と同じく投稿で数えるようになったが、
積むのは差分なので、それまでに入った値は直らない。このバッチで数え直す。

**値は「いまそのチャンネルに投稿がある利用者の数」** (`note."channelId"` がそのチャンネルの行の
`"userId"` を重複なく数える)。本家の値は足すだけの累積値で、投稿を消して投稿し直すとまた増える。
その履歴は DB に残らないので復元できず、`backfill instance-counts` と同じく、いまの実数を正とする。

**いつ流すか。** #3369 を含む版に上げた後に一度流す。**#3369 より前の Elythia を動かしたことがある DB**
(Elythia 生まれの DB と、TS 版から移行した後に #3369 より前の Elythia を動かした DB) が対象。
それより前の Elythia はフォローで増減し、投稿では数えていなかったので、フォローが無くても、
その間にチャンネルへ初めて投稿した人の分が足りない。
TS 版から移行してすぐ #3369 を含む版を使い始めた DB は、値が本家の数え方のままなので流さなくてよい。
流しても実数に揃うだけ (本家の累積値は実数より大きいことがあるので、下がる行が出る)。

```bash
# まず差分を見る (書き込まない)
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill channel-users-count \
  -config /app/.config/default.yml -dry-run

# 実行
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill channel-users-count \
  -config /app/.config/default.yml -batch 100 -sleep-ms 200
```

`--no-deps` と UDS 構成のサービス名は `backfill instance-counts` と同じ。**無指定で書き込み、
`-dry-run` で抑止する**側の作法。冪等で、値が既に正しい行は書かない。

出力は差分のある行ごとに `channel <チャンネルの id> usersCount <旧> -> <新>`、最後に
`done [...]: scanned=<走査した channel 行> changed=<差分のあった行> usersCountDelta=<新 - 旧の合計>`。
本実行の `changed` は書いた行数。中断したら `-from <最後に出た cursor>` で続きから流せる
(失敗したバッチは 1 本の UPDATE なので、まるごと書かれていない)。

**負荷とロック。** channel 行を id 順に `-batch` 件ずつ区切り、`backfill instance-counts` と同じく
**数える SELECT と書く UPDATE の 2 文**で処理する。人数はチャンネルごとに note の
`"IDX_note_channelId_userId_id"` (`000140`) の該当範囲だけを index only scan で読み、note の全件は走査しない。
読む量の目安は「チャンネルに付いた投稿の総数」。

**稼働中に流すと、少しずれうる。** 数えた後・書く前にそのチャンネルへ初めて投稿した人の分は、
バッチの値で上書きされて失われる (書く時点で値が既に一致していればその行は書かない)。
逆向きもある: 投稿の commit がバッチの集計より前で、その投稿の hook (非同期) がバッチの書き込みの
後に走ると、集計に入った人をもう一度足して 1 多くなる。
どちらも 1 チャンネルあたり 1 バッチの時間のあいだに初めて投稿した人数が上限で、もう一度流せば直る。

### `backfill hashtag-mentions` — 公開範囲を限ったノートだけで使われたタグの利用者を外す

ハッシュタグの利用者 (`000192` からは `hashtag_user` の `kind` 0 の行と、`hashtag` の `mentioned{,Local,Remote}UsersCount`。#4333) は、本家と同じく
public / home のノートだけから積む。それより前の版は、フォロワー限定・宛先指定のノートからも積んでいた。
このバッチは、フォロワー限定・宛先指定でタグの付いたノートを id の順に読み、「作者 × タグ」の組ごとに、
その作者に同じタグの public / home のノートが無ければ、利用者の一覧 (`hashtag_user`) と数から外す。
利用者が誰も残らず、プロフィールのタグ (`hashtag_user` の `kind` 1) にも使われていない行は、名前ごと消す。
`hashtag` の配列の列 (`mentionedUserIds` など) は `000192` から書かないので、結果は `hashtag_user` で確かめる。

本家は利用者を足すだけで、ノートを消しても引かない。このため、いまあるノートから全体を作り直すことは
しない (消したノートの分まで落ちてしまう)。public / home のノートを消していて、公開範囲を限ったノートだけが
残っている利用者は、外れる側に倒れる。

```bash
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill hashtag-mentions \
  -config /app/.config/default.yml -dry-run
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill hashtag-mentions \
  -config /app/.config/default.yml -batch 1000 -sleep-ms 100
```

冪等で、`-from <note id>` で途中から再開できる。`--no-deps` と UDS 構成のサービス名は `backfill instance-counts` と同じ。

サーバーを動かしたまま流せるが、判定は更新の文が始まった時点のノートで行う。このため、文の実行中に同じ利用者が
public / home のノートで同じタグを使うと、その利用者が外れることがある (次にそのタグを public / home のノートで
使えば、また数えられる)。文が始まる前に投稿された public / home のノートがある利用者は外さない。

### `backfill avatar-public-url` — アイコン / バナーの URL を公開用へ寄せ直す

`user.avatarUrl` / `user.bannerUrl` は drive ファイルの**原本**を指していた。原本は
アップロードされたバイト列そのままで、`/files/:accessKey` は変換せずに返すため、
撮影情報を含む画像を設定するとそれが載ったまま配られる。`avatarUrl` はタイムライン・
`users/show`・ActivityPub の actor icon に出るので、影響は本人の画面に留まらない。

書き込み側は修正済みだが、**それは以後の更新にしか効かない**。既に設定されている
アイコン / バナーはこのバッチで寄せ直す。指し先は変えず、同じ drive ファイルの
公開用 (`webpublicUrl`) がある場合にそちらへ向け直すだけ。

**公開用が無い行はこのバッチでは直らない。** 多くは「メタデータが無く再エンコード
される理由が無かった」画像で、その場合は原本のままで問題ない。ただし**そうでない
理由で作られなかった行も混ざる**: デコードできなかった画像、保存に失敗した回、
`image/heic` のようにそもそも再エンコードの対象外になっている形式、そして
メタデータの検出を JPEG 以外へ広げる前 (#3044 / commit `9a8ea509` より前) にアップロードされた
2048px 以下の PNG / WebP / TIFF。これらは利用者がアイコンを設定し直す (= drive
ファイルごと入れ替える) 以外に直す手が無い。

**対象はローカル利用者だけ。** upstream はリモートのアイコンを drive に保存して
`avatarId` を書くので、TS から引き継いだ DB にはリモート利用者の古い id が残って
いる。Elythia はその id を更新しないため、host で絞らないと**取り直した現在の
リモート URL を TS 時代のキャッシュへ巻き戻す**。

**アニメーションになりうる形式で公開用を持つ行は触らない。** 公開用はアニメーションを
保てない (1 コマに潰れる) ので、寄せ直すと**いま動いているアイコンをその瞬間に静止画へ
固定する**。実際にアニメーションかはバイト列を読まないと分からないため、
`image/gif` / `image/apng` / `image/webp` / `image/avif` はまとめて対象外にしてある。

**AVIF は全件が対象外になる。** あの形式は寸法にもメタデータにも関係なく必ず公開用が
作られる (`image_processor.go` の `mimeType != "image/avif"` の枝) ので、上の条件の
右辺が常に真になる。静止画の AVIF で撮影情報を持つものも含めて 1 件も寄せ直されない。
WebP は「公開用を持つもの」= メタデータ付きか 2048px 超だけが外れる。

**取りこぼした行は利用者がアイコンを設定し直せば直る — ただし例外がある。**
設定し直すと書き込み経路が走るので、そこでも公開用が選ばれる。**アニメーションの
AVIF は、設定し直すと静止画になる** (書き込み経路のアニメーション判定は ISOBMFF を
歩けないので AVIF を拾えず、しかも AVIF は寸法にもメタデータにも関係なく公開用が
作られる)。AVIF は現状「アニメーションを保つ」と「撮影情報を落とす」を同時に
満たせない。**アニメーション WebP は #3128 で拾えるようになった**ので、
メタデータを持たないものは設定し直しても静止画にならない
(メタデータを持つものは従来どおり除去を優先するので静止画になる)。

**TS から引き継いだ DB では配信サイズが増える。** upstream は `avatarUrl` 列に
プロキシ URL (avatar mode = 高さ 320) を保存するので、移行済みのインスタンスでは
ローカル利用者がその値を持っている。このバッチはそれを「原本と違う」と判定して
公開用 (最大 2048px) へ書き換えるため、48px 表示のアイコンに大きな画像が流れる。
Elythia 生まれの DB では逆に原本 → 公開用なので改善になる。**構成によって向きが
反転する**ので、移行済みなら流す前に `docs/divergence/operations.md` の `user.avatarUrl` の行を
読むこと。

**アイコンとバナーは 1 本の UPDATE にまとまる。** 条件は AND で積まれるので、片方の
id が実行中に変わるともう片方も書けない。冪等なので**もう一度流せば拾える**。

```bash
# まず件数を見る
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill avatar-public-url \
  -config /app/.config/default.yml -dry-run

# 実行
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill avatar-public-url \
  -config /app/.config/default.yml -batch 1000 -sleep-ms 200
```

**`--no-deps` を付ける** (理由は下の `backfill emoji-system-file` と同じ)。UDS 構成では
サービス名が `mkgo` になる。バイナリ直接実行なら
`go run ./cmd/elythia backfill avatar-public-url -config .config/default.yml -dry-run`。

**無指定で書き込み、`-dry-run` で抑止する**側の作法。`backfill emoji-system-file` だけが
逆 (既定 dry-run + `-apply`) なので打ち間違えないこと。

出力の `updated` は**「書く必要があった件数」**で、実行中に変わって書けなかった行も
含む。書けたかを厳密に数えたいなら流した後に `-dry-run` をもう一度当てて 0 を確認する。

冪等。中断したら `-from <最後に出た cursor>` で続きから流せる。

**閲覧側のキャッシュはすぐには消えない。** 旧 URL を掴んでいるブラウザや CDN は
そのまま原本を読む。URL 自体が無効になるわけではないので、確実に見せたくない画像は
利用者がアイコンを設定し直す (= drive ファイルごと入れ替える) 必要がある。

**連合先には伝わらない。** `user.avatarUrl` は ActivityPub の actor icon そのもので、
通常のプロフィール更新なら `Update(Person)` がフォロワーへ配送される
(`core/federation/profile_update_delivery_hook.go`)。このバッチは列を直接書くだけで
配送しないので、**リモートのインスタンスは旧 URL を持ち続け、構成によっては原本を
自分の drive にキャッシュし直す**。ブラウザや CDN のキャッシュより寿命が長い。
配送を起こすには利用者が一度プロフィールを更新する必要がある (アイコンを
設定し直せば同時に両方が片付く)。

### `backfill emoji-system-file` — 承認済み自作絵文字の画像を system 所有へ複製 (#2990)

#2966 より前に承認された `kind = own` のカスタム絵文字申請は、作られた絵文字が
**申請者所有の drive ファイルの URL をそのまま参照している**。申請者がそのファイルを
drive から消すか、アカウントを削除した時点で表示できなくなる。`emoji` テーブルは drive
ファイル ID を持たず `originalUrl` / `publicUrl` の文字列しか持たないので、参照元を
たどって保護する処理は既存に無い。

このバッチは画像を system 所有 (`userId` / `userHost` が NULL) の drive ファイルへ
複製し、絵文字の `originalUrl` / `publicUrl` / `type` を複製側へ向け直す。**複製には
承認経路と同じ処理 (`drive.Service.CopyToSystemFile`) を使う。**

**申請者所有の元ファイルは読むだけで、変更も移動も削除もしない。**
**`emoji_application.fileId` も書き換えない** (申請時に利用者が提出したファイル、という
意味を保つ)。

```bash
# まず分類だけ見る (既定は dry-run)
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill emoji-system-file \
  -config /app/.config/default.yml

# 実行
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill emoji-system-file \
  -config /app/.config/default.yml -apply
```

**`--no-deps` を付ける。** `app` は `db` / `redis` / `migrate` に `depends_on` している
ので、stack を落とした状態で叩くと**読み取りだけのつもりで migration まで走る**。

UDS 構成ではサービス名が異なるので `docker compose -f ... run --rm --no-deps
--entrypoint /app/elythia mkgo backfill emoji-system-file ...` の形になる。バイナリ直接実行なら
`go run ./cmd/elythia backfill emoji-system-file -config .config/default.yml`。

**保存先の解決はサーバーと同じ。** オブジェクトストレージを有効にしていれば複製もそちら
へ書き、`storedInternal = true` の行 (移行前に保存されたもの) はローカル FS から読む。
ローカルの探索先は既定で `./drive-files` (WORKDIR が `/app` なので `/app/drive-files`) で、
compose の `run` はサービスの volume をそのまま引き継ぐ。別の場所に置いている構成では
`-drive-dir` を渡すこと。

冪等。途中で失敗しても、作れた複製の分だけ進んだ状態から再実行して安全。

**既定は dry-run で、書き込みには `-apply` が要る。** 姉妹バッチ
(`backfill remote-host` / `backfill note-tags` / `backfill avatar-public-url` /
`backfill instance-counts` / `backfill channel-users-count` / `backfill hashtag-mentions` /
`backfill chat-reads`) は
**逆** (無指定で書き込み、`-dry-run` で抑止) なので、手が覚えているほうで打たないこと。`-dry-run` と `-apply`
を両方渡すと落ちる。

**dry-run で分かるのは DB だけで判定できるところまで。** 実体を読んで初めて分かる
もの (ストレージからの欠落、複製の上限を超える大きさ、複製した実体の MIME が宣言と
違う) は `-apply` で初めて `unrepairable` に変わる。dry-run が `would-copy` と出した
ものが本実行で要対応になることがある。

**複製の URL が `emoji.originalUrl` / `publicUrl` varchar(512) に入らない**形も
dry-run では出ない。こちらは実体とは関係なく保存先の設定だけで決まる
(`<base>(/<prefix>)/<accessKey 32 桁>`) が、**バッチが URL を知るのは複製を作った後**
なので、判定もそこになる。

**exit code が非ゼロなら一覧を読むこと。** 該当するのは 3 種類。

| 分類 | 意味 | 対処 |
|---|---|---|
| `unrepairable` | 再実行しても直らない (申請ファイルが削除済み / リンク行で実体を持たない / `accessKey` が無く実体を辿れない / 実体がストレージから消えている / 複製の上限 32 MiB を超えている / MIME が絵文字として許可されない / **複製の URL が `emoji.originalUrl` / `publicUrl` varchar(512) に入らない**、#3023) | モデレーターが `admin/emoji/update` で別の画像へ差し替える (下記) か、絵文字を削除する。**承認済みの申請は却下できない**。**URL が入らないものだけは差し替えでも直らない** (下記) |
| `needs-review` | 絵文字が申請ファイルを参照しておらず、参照先も system 所有ではない (#3014 より前にモデレーターが `admin/emoji/update` で差し替えた形)。**まだ誰かの drive 操作で壊れうる** | `admin/emoji/update` で画像を差し替え直す (下記)。次の実行では `already` に落ちる。バッチは差し替えを巻き戻さないので触らない |
| `failed` | ストレージや DB の障害で修復に失敗した / 実行中に他の書き込みと競合した | 原因を取り除いて再実行する。**「複製に失敗」がすべて再実行で直るわけではない** — 保存先の URL が長い構成 (下記) では複製の INSERT が `drive_file.thumbnailUrl` varchar(512) で落ちるので、理由に SQLSTATE 22001 が出ているものは再実行しても同じになる。作りかけの複製はバッチが片付ける。**理由にファイル ID が出ているものは残してある** — 片付けに失敗したか、更新が載ったか確認できず消すほうが危険だと判断したかのどちらか。参照されていなければ `admin/drive/cleanup` (手動) が回収する |

**直すのは `admin/emoji/update` での差し替え** (#3014 から差し替え先も system 所有へ複製
する。`add` は #2999、申請の承認は #2966)。**#3014 より前は「削除して同じ名前で登録し直す」
しか無かった**ので、古い手順を覚えている場合は読み替えること。

1. **差し替える画像を用意する。** ふつうは今の画像をそのまま使うので、**先に手元へ
   保存する** — 参照先が申請者など他人の drive ファイルだと、画像を選ぶ画面
   (`drive/files`) には出てこない。**`unrepairable` のうち「実体がもう無い」ものは
   これができない**ので、別の画像を用意するか絵文字を削除する。保存元は
   **`originalUrl`** — `/files/:accessKey` は
   認証不要なのでブラウザで開けば落とせる。`originalUrl` を返すのは
   **`v2/admin/emoji/list`** (と下記の SQL) で、**`admin/emoji/list` の `url` ではない**
   (あちらは webpublic 版 = 再エンコード済みなので、そこから取ると再エンコードを重ねる)
2. 用意した画像を自分の drive へ上げ、管理画面の絵文字編集 (`admin/emoji/update`) で
   その画像へ差し替える
3. 自分の drive へ上げたファイルは消してよい。差し替えた時点で system 所有の複製が作られて
   おり、絵文字は複製のほうを指している。**消す前に管理画面をリロードすること** — 同梱
   frontend は保存直後の一覧に自前で組んだ値 (= 手元のファイルの URL) を表示するので、
   先に消すとリロードするまでプレビューだけ壊れて見える

**差し替えでは何も入れ直さなくてよい。** 絵文字の id も変わらないので、カテゴリ・
エイリアス・ライセンス・センシティブ・ローカル限定・リアクションに使えるロールはそのまま
残り、`emoji_application.emojiId` も生きたままになる (削除して登録し直すと、申請者の画面
(`emoji-application/list-mine`) に**「承認後に絵文字が削除されました」**と出る)。

**差し替える前に指していたファイルは消えない。** 絵文字が指す先が変わるだけで、申請者の
drive にあるファイルはそのまま残る (バッチと同じ判断)。参照が外れた system 所有のファイルは
`admin/drive/cleanup` (手動) が回収する。

**上限を超える画像と、絵文字として許可されない MIME は差し替えでも入らない**
(`unrepairable` の「複製の上限 32 MiB を超えている」「MIME が絵文字として許可されない」)。
前者は小さくした画像を、後者は別の形式の画像を用意する — **複製した実体の型は
`AnalyseFile` が引き直す**ので、同じ画像を上げ直しても `UNSUPPORTED_FILE_TYPE` で弾かれる。

**URL が列に入らないものは、差し替えでは直らない** (`unrepairable` の「複製の URL が
…入らない」、#3023)。オブジェクトストレージの `objectStorageBaseUrl` + prefix が長く、
`<base>(/<prefix>)/<accessKey 32 桁>` が 512 文字を超える構成で起きる。**どの画像を
選んでも URL の長さは同じ**なので、どれを選んでも入らない。返り方だけが分かれる。

- **サムネイルが作られない画像** (decode できないもの。バッチがこの分類に落とした行の
  画像は必ずこちら — decode できるものは複製の時点で落ちて `failed` 側へ行く) は、
  `admin/emoji/update` が 400 (`INVALID_PARAM`) で弾く
- **decode できる画像**は、複製の INSERT が `drive_file.thumbnailUrl` varchar(512) で
  SQLSTATE 22001 になり 500 になる (サムネイルは decode できる画像なら必ず作られる)

直せるのは**保存先の設定を短くすること**だけで、それまでは絵文字を削除するしかない。
`drive_file` 自身の列の食い違い (`url` は varchar(1024) なのに、そこから導く
`thumbnailUrl` / `webpublicUrl` は varchar(512)) が根にあり、そちらは別 issue。

`skipped` だけは exit code に効かない。入るのは「承認後にモデレーターが絵文字を
削除した」形で、守るものがもう無い (**#3014 より前の手順で登録し直した行もここに落ちる** —
申請が指している id の絵文字はもう無いため)。

**このバッチが直すのは申請経由の絵文字だけ。** `admin/emoji/add` は #2999、
`admin/emoji/update` は #3014 で system 所有へ複製するようになったが、**それ以前に登録・
差し替えた絵文字は対象外のまま**。**新しくは増えない** — 管理画面が使う経路 (`fileId`) は
複製し、#3865 より前にあった `admin/emoji/add` の **`url` 直接指定** (Elythia 独自の
escape hatch。利用者のファイルの URL を渡すと同じ形を作れた) は #3865 で消した。
該当するかは以下で分かる (読み取りのみ)。

```sql
SELECT DISTINCT e.id, e.name, e."originalUrl"
FROM emoji e
JOIN drive_file df ON df.url = e."originalUrl"
WHERE e.host IS NULL AND NOT (df."userId" IS NULL AND df."userHost" IS NULL);
```

**このバッチを流したあとで実行すること。** 申請経由の行も同じ条件に当たるので、先に
実行すると**バッチが直せる行まで手作業の対象に見える**。出た行の直し方は上と同じ
(`admin/emoji/update` で画像を差し替え直す)。本番では 0 件 (2026-09-15 実測。このバッチが
直した 3 件を含め、ローカル絵文字 21 件すべてが system 所有を参照している)。

**稼働中の本体には即座には伝わらない。** バッチは DB を直接書き、`emojiUpdated` も
publish しない。サーバー側は `emoji` のキャッシュ (`/api/emojis` の一覧が 5 分、
ノートやユーザーに載せる絵文字 URL の解決が 10 分、#3383) とアバターデコレーションの
絵文字キャッシュ (30 秒)、**ブラウザ側は同梱 frontend が 1 時間**持つ
(`packages/frontend/src/custom-emojis.ts`。IndexedDB、使えない環境では localStorage)。
再起動は要らない。

**壊れはしない** — 古い URL は申請者の元ファイルを指しており、バッチはそれを消さない
ので、キャッシュが切れるまで従来どおり表示できる。**ただし「もう元ファイルを消して
よい」と申請者に伝えるのは急がないこと。** 開いたままのタブはリロードするまで古い URL
を使い続けるので、1 時間はあくまで**新しく開いたブラウザ**が追いつく目安。

**チャートには載らない。** バッチは drive チャートの hook を配線していないので、複製の
ぶんのストレージ使用量はチャートの累積値に加算されない (行の中身は承認経路が作るものと
同じ)。

### `backfill remote-host` — 保存済みリモート host の punycode 正規化 (#2706)

`hostFromURI` は #2706 から保存時に正規化 (小文字化 + punycode) を掛けるが、それ以前に
取り込んだ行は `Mixed.Example` のような生の表記のまま残る。

**UTS#46 の文字対応付けを入れた版へ上げたときも流すこと。** それより前の正規化は
全角英字・句点類 (U+3002 等)・soft hyphen を畳まなかったので、`https://ｅｖｉｌ.example/`
の actor が `xn--qi7ciaj2b.example` として保存されている (接続先は `evil.example`)。
その行は `blockedHosts` の `evil.example` にも一覧の絞り込みにも当たらない。バッチは
こうした旧形式を `evil.example` へ畳み直す。正当な IDN の行 (`xn--eckve.example` など)
は変わらない。**由来は区別できない** — 最初から ASCII で `xn--qi7ciaj2b.attacker.example`
と書いた URI の行も同じく畳まれ、実行時に URI から作る host と食い違う。書き換わるのは
その xn-- ラベルだけで上位のドメインは変わらないので、他人のドメインへ寄ることは無い。**連合ゲート
(blocked / silenced host) と timeline の instance-mute は完全一致なので取りこぼし**、
acct 解決も #2996 で両当たりを撤去したので引けない。

`lower()` だけでは `パイ.example` → `xn--eckve.example` を作れず、PostgreSQL に IDNA
変換が無いので SQL migration では書けない。

> **1.3.0 より後へ上げる前に必ず流すこと (#2996)。** 読み取り側が非正規化の行にも
> 当てていた互換経路を撤去したので、**流していない環境では非正規化のまま残っている
> 行が DB から引けなくなる**。経路ごとに症状が違う。
>
> | 経路 | 症状 |
> |---|---|
> | `users/show` | **リモートへ WebFinger で問い合わせ直す。** 相手が応答すれば表示できるが、`LookupActorURI` にキャッシュが無いので**呼ばれるたびに外向きのリクエストが飛ぶ** (未認証でも叩ける)。応答が無ければ DB の行には戻らず `FAILED_TO_RESOLVE_REMOTE_USER` (500)。非正規化の行は #2706 より前に取り込んだものなので、既に消滅・改名した相手が混ざりやすい。解決できたときは**行は増えない** (actor URI は変わらないので `FindByURI` が既存行に当たる) |
> | `/@:acct` の AP JSON | `ShowByUsernameDB` が DB だけを見るので **404**。リモートからの acct 解決はここで失敗する |
> | `/@:acct` の HTML | 404 にはならない。素の SPA shell を 200 で返し (upstream も同じ)、OGP の meta だけが落ちる |
> | `/avatar/@:acct` | `/static-assets/user-unknown.png` へ 302。**`Cache-Control: public, max-age=86400` を先に書く**ので、backfill を流しても最大 1 日はブラウザ側で unknown のまま出る |
> | リモート宛メンション (`notes/create`) | DB で引けないので、`users/show` と同じく**投稿のたびに WebFinger で問い合わせ直す** (#3330)。相手が応答すれば既存の行に解決し、`Mention` タグも直接の配送も付く (行は増えない)。応答が無い・取得の締め切り (20 秒) に間に合わない場合は宛先を引けず、AP の `Mention` タグが付かない。そのときは**フォロワーには通常の配送で届くがメンション通知は飛ばず**、フォロワーでない相手には届かない |
>
> 連合ゲート (blocked / silenced host) と instance-mute は元から完全一致なので、
> そちらは #2706 の時点から取りこぼしている。
>
> **確認は `-dry-run` の `updated` が 0 になること。** 0 でなければ本実行してから
> 上げる。本実行で `conflicts` が出た行は**据え置かれる** (同じリモートが表記違いで
> 2 行に増えていて、正規化すると一意制約に当たる) ので、dry-run の `updated` は
> 0 にならないまま残る。その場合は衝突した行を個別に手当てすること — ログに
> `conflict <table>.<column> ...` の形で出る。
>
> **既定ポート付きの行は対象外。** バッチが掛けるのは host 名の正規化だけで、
> `h:443` のような行は `updated` にも `conflicts` にも出てこない。保存側
> (`hostFromURI`) は #2706 で既定ポートを剥がすようになったので、それ以前の行は
> `updated=0` でも引けないまま残る。**`-dry-run` では気付けない**ので、DB を直接
> 見ること (`emoji` / `note`.`userHost` / `following`.`*Host` も同じ形で数えられる):
>
> ```sql
> SELECT count(*) FROM "user" WHERE host LIKE '%:443' OR host LIKE '%:80';
> SELECT count(*) FROM instance WHERE host LIKE '%:443' OR host LIKE '%:80';
> ```
>
> **非既定ポートは対象ではない。** `hostFromURI` は `h:3000` のようなポートを意図的に
> 残す (別 authority なので畳むと連合ゲートを綴りで回避できる)。バッチは
> ポートを変えないので、そういう行は正規形のまま引ける。

```bash
# まず件数を見積もる (書き込まない)
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill remote-host \
  -config /app/.config/default.yml -dry-run

# 実行。負荷を絞りたければ -batch / -sleep-ms
docker compose run --rm --no-deps --entrypoint /app/elythia app backfill remote-host \
  -config /app/.config/default.yml -batch 1000 -sleep-ms 200
```

**`--no-deps` を付ける。** `app` は `db` / `redis` / `migrate` に `depends_on` している
ので、stack を落とした状態で叩くと**読み取りだけのつもりで migration まで走る**。

**`--dry-run` では `conflicts` を数えられない** (UPDATE を撃たないため、常に 0)。
衝突は本実行で初めて分かる。

`note` / `drive_file` は行数が多く、`"userHost" IS NOT NULL` に対応する index は
`ORDER BY id` に効かないため、ローカル note が支配的なインスタンスでは batch あたりの
走査行数が膨らむ。`-batch` / `-sleep-ms` で絞ること。

UDS 構成ではサービス名が異なるので `docker compose -f compose.uds.yaml run --rm
--no-deps --entrypoint /app/elythia mkgo backfill remote-host ...` の形になる (`mkgo` も
`depends_on` に `condition: service_healthy` を持つので `--no-deps` は同じく要る)。
バイナリ直接実行なら
`go run ./cmd/elythia backfill remote-host -config .config/default.yml -dry-run`。

**流すのは「いま動いている版」のバッチにすること。** 対象の列一覧はリリースごとに
増えるので、**まだ適用していない migration が作る列**を持つ版で流すとそこで落ちる。

```
backfill chat_room.host (cursor=""): ERROR: column "host" does not exist (SQLSTATE 42703)
```

`chat_room.host` は #2994 の `000090` が作る列で、**それを取り込む前の DB には無い**
(1.3.0 のタグ時点では `000083` まで)。
`docker compose run` は現在の image を使うので **pull の前に流せば自然に避けられる**が、
`git pull` 済みのツリーで `go run ./cmd/elythia backfill remote-host` を叩くと踏む
(自分でビルドしたバイナリを持ち込む場合も同じ)。

**それで取りこぼしは生じない。** 対象一覧はその版の schema をちょうど覆う —
`TestHostColumns_CoversSchema` が「schema にある host 系の列は対象一覧か明示的な除外
一覧のどちらかに必ず入っている」ことを見る。そして**これから適用される migration が
作る列は、その migration 自身が正規形で埋める** (`chat_room.host` は `000090` が
`user.host` 経由で backfill する)。上げる前に検査すべきなのは既にある列だけで、それは
現行版の一覧と一致する。

落ちても**そこまでの列は検査済み**なので、残りだけ流し直せばよい。

冪等なので、途中で失敗しても再実行して安全。`-table` / `-column` で 1 組だけ流せる。

**`conflicts` が出たら手当てが要る。** 同じリモートが表記違いで 2 行に増えている場合、
正規化すると一意制約 (`user` の `(usernameLower, host)` / `instance` の `host` /
`emoji` の `(name, host)`) に当たる。1 行に畳むには `note` / `following` / `drive_file`
など多数の FK を張り替える必要があるため、**このバッチはマージしない**。衝突した行は
`conflict <table>.<column> <key>=... host=... -> ...` の形でログに出るので、それを見て
個別に判断すること。なお衝突で据え置かれた行は、**他テーブルの写しだけが正規化される**
(`user.host` が残っても `note.userHost` は寄る) ので、突合が必要なら合わせて確認する。

**Unicode IDN 表記で `blockedHosts` / `silencedHosts` / `mediaSilencedHosts` /
`mutedInstances` を登録している場合は punycode へ書き換えること。** これらは運用者が
入力する一覧なのでバッチの対象外で、突合側は lowercase 比較しかしない (upstream も
同じ)。保存形が punycode に揃うと、Unicode 表記で登録したブロック / ミュートが効かなく
なる。

## IP 照会の記録と、そこから分かること (#3106)

IP とアカウントの対応を引く機能は、**照会そのものを別のテーブルに記録する**。
運用で問い合わせを受けたときに、どこまで答えられるかを先に把握しておくこと。

記録の対象は 5 本。Elythia 独自の `admin/ip/accounts` (#3104) と
`admin/ip/related-accounts` (#3105) に加えて、**upstream から引き継いだ
`admin/get-user-ips` と `admin/show-user` の `signins` も記録する** — どちらも
返すのは同じ「利用者 ↔ IP の対応」なので、外すと監査を迂回して同じものを引ける。
5 本目は `admin/drive/show-file` で、アップロード元の IP かヘッダーを返したときだけ
`kind: driveFile` で残す (`canSearchIpHistory` が無い相手には伏せるので残らない)。
こちらの scope は `read:admin:drive` で、レート制限は無い。同梱 frontend のファイルの詳細
(`/admin/file/:fileId`) は開いた時点でこの口を呼ぶので、欄を見なくても 1 行残る。ID か
URL で照会してから開くと 2 行になる。

`admin/ip/accounts` と `admin/ip/related-accounts` は、管理者でないモデレーターが引いた
ときは、管理者・root・システムアカウント・ほかのモデレーターを候補から外す (対象として
指定できない相手と同じ)。外した数は、削除済みで落とした数と合わせて `droppedCount` に入る。
同じ相手の IP は、`admin/show-user` の `signins` と `admin/drive/show-file` の `requestIp`
でも伏せる (自分のものは出る)。

`admin/show-user` は additive な `withSignins` を受け付ける。明示的に `false` を渡すと
signin repository を読まず `signins: []` を返し、照会していないため監査も残さない。
省略時と `true` は既存 client のため従来どおり `signins` を返し、IP を開示した場合だけ
`kind: signins` の記録を残す。

**`withSignins` を省略する client では、`admin/show-user` の記録が増えやすい。** 同梱 frontend も
`2026.10.0-mk.0` まではこの形で、管理画面の利用者ページを開くたびにこの口を叩き、凍結・
ロールの付与と解除・メモ保存・アバターやバナーの解除などの操作のあとにも引き直していた。
`canSearchIpHistory` を持つモデレーターが利用者ページを 1 回開いて、引き直しを伴う操作を
1 回すると、それだけで `kind: signins` の記録が 2 行増える (ログイン履歴が 0 件の利用者でも
`resultCount: 0` の行が残る)。管理者は開くたび・引き直すたびに `admin/get-user-ips` も
呼んでいたので、`kind: userIps` の 2 行が加わって 4 行になる。下の「記録の一覧は最新
10,100 件までしか遡れない」と合わせて考えること。

**同梱 frontend は `2026.10.0-mk.1` から、利用者ページを開いただけでは記録しない** (#3276)。
接続先が Elythia のとき (`meta` に `mkGoVersion` があるとき) は、開いたときも操作のあとの引き直しでも
`withSignins: false` を渡す。管理者が IP の折りたたまれた欄を開いたときに初めて
`admin/get-user-ips` を呼び、その照会が `kind: userIps` で 1 行残る (DB 障害で空を返したときは
記録されない。管理者でないモデレーターには欄に案内だけが出て、照会は起きない)。同じページで
欄を閉じて開き直しても取得済みの結果を使うので、記録は増えない。ページを開き直せば、欄を
開いた時点でまた 1 行増える。

**監査の一覧 (`admin/ip/lookup-log`) を読んだことは記録しない。** 監査ログの閲覧を
監査し続けると際限が無いので切ってあるが、**この応答にも照会に使った IP が並ぶ**
ことは意識しておくこと (権限は照会と同じ 3 段)。

### `admin/show-user` の `signins` も同じ policy で守る (#3114)

**`admin/show-user` が返す `signins` にはログインのたびの IP が入る。** これは
`user_ip` とは別の `signin` テーブルで、**upstream は policy を見ずに全件返す**
(`admin/show-user.ts` は `requireModerator`、`signin` の json-schema に `ip` がある)。
Elythia は `canSearchIpHistory` を持つ相手にだけ返し (ほかのモデレーターと
システムアカウントの分は管理者にだけ)、**返したときだけ記録する**
(伏せた応答も、DB 障害で引けなかった応答も、開示が起きていないので記録しない)。
upstream からの意図的な逸脱。**ただし揃っているのは policy 段だけで、scope も
レート制限も件数の上限も `admin/ip/*` とは違う** (後述)。

| | `admin/ip/*` | `admin/get-user-ips` | `admin/show-user` の `signins` |
|---|---|---|---|
| 権限 | モデレーター + `canSearchIpHistory` (既定 false) + scope `read:admin:user-ips` | **管理者** + scope | **モデレーター + `canSearchIpHistory`** + scope `read:admin:show-user` (policy が無いか、ほかのモデレーターの分なら `ip` と `headers` は空) |
| 監査 | 残る | 残る | **返したときだけ残る** |
| レート制限 | 1 時間 120 回 | 1 時間 120 回 | **無し** |
| `Cache-Control` | `no-store` | `no-store` | policy がある応答は `withSignins: false` でも `no-store` (既存の管理情報の保護を維持) |
| 件数 | 1 ページ 100 件 | 最新 30 件 | **全件** |
| `meta.enableIpLogging` が無効 | 新しい観測が止まる | 同左 | **関係なく記録され続ける** |
| 保持期間 | 90 日で刈る | 同左 | **刈らない (無期限)** |

**残っている差は 4 つ** (上の表で `admin/ip/*` と食い違う行を数えた):

1. **レート制限が無い** (`DefaultEndpointLimits` に `admin/show-user` は無い)
2. **件数の上限が無い** (全件返す)
3. **`meta.enableIpLogging` を無効にしても `signin` には記録され続ける**
4. **保持期間が無い** — つまり `user_ip` が 90 日で消えた後も、同じ時期の
   ログイン IP は `signin` に残っている

**scope も別。** `admin/ip/*` は `read:admin:user-ips` を要求するが、こちらは
`read:admin:show-user`。**`read:admin:show-user` だけを与えたアプリトークンでも、
policy さえあればログイン IP が読める。**

`signin` に保持期間を入れるかは別途判断が要る (既存行を消すので不可逆)。

**伏せたことは応答から分からない。** policy が無い相手には `ip: ""` /
`headers: {}` が返るだけで、「記録が無い」との区別が付かない。policy を
確かめられなかったとき (roleService 未配線など) も同じ応答になる。

### 残るもの

| テーブル | 中身 | 保持期間 | 読める人 |
|---|---|---|---|
| `ip_lookup_log` | 誰が・いつ・どの IP / 利用者を・何日ぶん引いて・何件返したか | **90 日** (日次の掃除) | 管理者、または `canSearchIpHistory` を持つモデレーター |
| `user_ip` | 利用者ごとの IP と初回 / 最終観測・観測回数 | **90 日** (日次の掃除) | 同上 (`admin/ip/*`)。`admin/get-user-ips` は**管理者のみ** |
| `moderation_log` | 凍結・削除などの操作 | **無期限** | 管理者 |

**照会の記録は `moderation_log` には入らない。** あちらは保持期間を持たず永久に
残るのに、照会の記録に入るのは**引いた IP そのもの**で、IP とアカウントの対応と
同じだけ機密性がある。`moderation_log` 全体に保持期間を入れると無関係な記録まで
消えるので、専用テーブルを分けてある。

### 残らないもの (記録粒度の制約)

- **照会の結果は残らない。** 残るのは件数だけで、どのアカウントが候補に出たかは
  記録していない。記録すると、この表が第 2 の「IP とアカウントの対応」になる。
  「あのとき誰が候補に出たか」は後から再現するしかなく、`user_ip` の保持期間
  (90 日) を過ぎていれば再現もできない。**件数は「返した数」**で、利用者の行を
  引けないか、見せる権限が無くて落とした観測は含まない
- **弾かれた照会は残らない。** パラメータ不正の 400、権限不足の 403、レート制限の
  429 は**結果を返していない = 開示が起きていない**ので記録しない。DB 障害で 500 に
  なった照会も同じ (`admin/ip/related-accounts` はリモート利用者を弾く前に対象の
  利用者を 1 行引くが、IP は引いていない)。**`admin/get-user-ips` だけ失敗の返し方が
  違う** — あちらは upstream から引き継いだ実装で、DB 障害でも 500 ではなく
  **200 + 空配列**を返す (#2792 に反する既存挙動)。開示は起きていないので監査の穴では
  ないが、「空だった」と「引けなかった」が応答から区別できない
- **監査の一覧を読んだことは残らない** (上記)
- **この機能を入れる前の照会は残らない。** `admin/get-user-ips` は #3106 より前から
  あるので、そこでの閲覧は遡れない
- **90 日より前の照会は残らない。** 「照会されていない」ではなく「もう消した」
  なので、混同しないこと (応答の `retentionDays` が同じ値を返す)
- **監査に書けなかった照会は残らない。** 監査の障害で照会を止めはしないので
  (調査そのものが止まる)、DB 障害中の照会は記録が欠ける。サーバーログに
  `ip lookup audit: record failed` が Error で出る
- **`user_ip` 自体が記録していない範囲は引けない。** `meta.enableIpLogging` が
  無効だった期間、凍結済みアカウントの接続、rate limit で 429 になった
  リクエストは観測が残らない (詳細は [divergence/security.md](divergence/security.md) の
  「IP 履歴の記録契機」)
- **記録の一覧は最新 10,100 件までしか遡れない** (`offset` の上限 10000 + 1 ページ
  100 件)。保持期間が 90 日なので、**1 日 113 件以上**の照会がある運用では
  「保持期間の中なのに API からは届かない記録」が出る (`ceil(10100 / 90) = 113`。
  112 件/日なら 90 日で 10,080 件で収まる)。絞り込みの条件も持たないので、
  「この IP を誰が引いたか」はページ送りで探すことになる

### 検索結果の読み方

**観測回数は接続回数ではない。** 検索結果の `observationCount` は `user_ip` に
残っている記録の件数で、**同じ (利用者, IP) の観測は約 1 時間に 1 件へ丸めている**
(毎リクエスト書くと書き込みが接続数に比例するため)。同じ IP から 1 時間に 100 回
繋いでも 1 件にしかならないので、**回数の多寡を「よく使っている」の強さとして
読まないこと。** 同じ理由で、この値はランキングの計算に一切入らない。丸めに使う
プロセス内の履歴は、1 時間の間も利用者 20,000 人・1 人あたり IP 32 個までで、
溢れたら古いものから忘れる (本家 2026.12.0 と同じ上限)。忘れた組はもう一度数えるので、
多くの IP を行き来する利用者や、利用者の多いサーバーでは、1 時間に 2 件以上になることがある。

**同じ IP を使ったことは、同一人物であることを意味しない。** 家庭・会社・学校の
共有回線、携帯の CGNAT、VPN、公衆 Wi-Fi はいずれも多数の利用者で IP を共有する。
画面が出すのは調査の候補とその根拠であって、同一人物である確率ではない。
応答の `ipAccountCount` (その IP を使ったアカウント数) が大きいほど、その一致が
持つ意味は小さい。

**順位は時間で減衰する。** 共有 IP の一致は**半減期 30 日**で重みが下がる
(30 日前の一致は 0.5、60 日前は 0.25)。減衰の起点は「対象と候補のうち**古い側**の
最終観測」で、片方が最近使っていても、もう片方が古ければ古い一致として扱う。
複数の IP で一致したときは、減衰後の重みを足し合わせる。

### 負荷の上限

| 上限 | 値 | 当たると |
|---|---|---|
| レート制限 | 1 時間 120 回 (endpoint ごと。`admin/ip/*` の 3 本と `admin/get-user-ips`。**利用者単位で数える**) | 429 |
| 起点の IP | 50 本 (最終観測の新しい順) | `targetIpsTruncated` が立つ |
| 1 つの IP から取る候補 | 200 件 | `candidatesTruncated` が立つ |
| DB の `statement_timeout` | 10 秒 (`user_ip` / `ip_lookup_log` を引くクエリ) | 500 (途中までの結果は返さない) |

**打ち切りが立っているときは順位もスコアも下限**で、全部は調べていない。画面は
その旨を出す。`statement_timeout` に当たった照会は結果を返さない — 途中までを
返すと「これで全部」と読まれるため。

**上限が掛かるのは `user_ip` / `ip_lookup_log` を引くクエリだけ。** 同じ handler が
呼ぶ利用者の解決 (`user` の取得) や meta の読み出しは対象外で、`admin/get-user-ips`
はそもそも通らない (1 利用者の最新 30 件を index で引くだけなので上限が要る形では
ない)。

**レート制限は利用者単位だけで数える (IP では数えない)。** レート制限は route の
権限検査より**前**に走るので、IP でも数えると **403 になるリクエストでも枠を消費
する** — 同じ出口 IP (CGNAT・社内 NAT・`trustProxy` の誤設定) から未認証で叩き続け
られるだけで、正当なモデレーターの照会が窓のあいだ 429 になる。ここで守りたいのは
「認証済みの利用者による濫用」で、そちらは利用者単位の枠が押さえる。**この 429 は
どこにも記録されない** (`ip_lookup_log` にも残らず、サーバーログにも出ない) ので、
「IP 照会だけが理由不明で使えない」という形にしないための判断でもある。

## 運用上の注意

### admin/overview の federation pie chart が一時的にずれる場合

`instance.followersCount` / `instance.followingCount` は Follow / Unfollow / Block→自動 unfollow に応じて incremental に維持される (#596) が、以下のような **bulk 操作** は incremental hook を経由しないので drift する:

- `admin/delete-account` でアカウントを大量削除 (`followingRepo.DeleteAllByUser` 経路)
- DB を直接操作した場合
- 起動時に並走する race による微小なズレ

drift は起動時の `RecomputeFollowCounts` で完全に再計算されるため、admin dashboard の federation pie chart に違和感が出たら **Elythia プロセスを再起動** すれば即時整合する。再起動以外で recompute を強制する API はまだ無い (将来 admin endpoint 化を検討)。

列の意味は本家と同じで、どちらも**その host の側から見た**数 (#3330)。`followingCount` はその host の利用者がローカルの利用者をフォローしている数 (federation/instances の `publishing`)、`followersCount` はローカルの利用者がその host の利用者をフォローしている数 (`subscribing`)。#3330 より前の Elythia は incremental 更新・起動時の再計算ともに**逆向きに数えていた**ので、それまでに Elythia を起動したことのある DB では 2 列の値が入れ替わっている (TS 版が正しく積んだ値も、Elythia の起動時の再計算で入れ替わる)。#3330 を含む版に上げて**一度起動すれば、再計算で正しい向きに戻る**。一方、instance chart (`__chart__instance` の `following` / `followers`) の過去の行は作り直さないので、更新前の期間は 2 系列が入れ替わったまま残る。

`meta.enableStatsForFederatedInstances` を false にすると、本家と同じく Follow / Unfollow はこの 2 列も instance chart の following / followers も動かさない (リモートの投稿・利用者の取り込みで動く `notesCount` / `usersCount` と、instance chart の notes / users も同じく止まる)。ただし**起動時の `RecomputeFollowCounts` はこの設定に関係なく走る** (本家には起動時の再計算そのものが無い。docs/divergence/operations.md の 5 節)。chart と集計列の判定は、どちらも次のイベントから効く (meta はキャッシュ越しに読むので、キャッシュの TTL ぶん遅れうる。#3330 より前は chart 側だけ起動時の値に固定されていて、再起動が要った)。

再計算は**移行済みのアカウントが絡むフォロー行を数えない**。本家の値と一致するのは、移行済みのリモートアカウントをローカルの利用者がフォローしている分の `followersCount` だけで、移行したアカウント側のフォローやローカルのアカウントの移行、proxy アカウントの行は本家では数えたまま残る。そのため移行が絡む instance では、Elythia の値が本家より小さくなりうる (詳細は docs/divergence/operations.md の 5 節、#3330)。
