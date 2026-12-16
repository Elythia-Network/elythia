#!/usr/bin/env bash
# base と head の 2 つの commit を、同じスタックで交互に流して比べる (#3544)。
#
#   run.sh --base <ref> --head <ref> [--rounds N] [--scenario prod-like|unlimited] [--endpoints core|extra|heavy|mixed|stream] [--data small|medium] [--timeline-cache off|on] [--soak MINUTES] [--out DIR] [--smoke] [--delivery] [--delivery-notes N] [--delivery-followers N] [--project-name NAME]
#   run.sh --upstream <version> --head <ref> [--rounds N] [--scenario prod-like|unlimited] [--endpoints core|extra|heavy|mixed|stream] [--data small|medium] [--timeline-cache off|on] [--soak MINUTES] [--out DIR] [--smoke] [--project-name NAME]
#
# --upstream は base を本家 Misskey の公式 image (misskey/misskey:<版>) にする (#3654)。
# 本家の側の回は compose.upstream.yml を重ね、app だけを本家に替える。seed・k6 の
# シナリオ・資源の上限・測り方は Elythia どうしの比較と同じ。版に `default` を渡すと
# UPSTREAM_MISSKEY_VERSION の版を使う。
# delivery fixture は Elythia の base/head 比較用で、upstream image とは実行しない。
#
# --endpoints は流すエンドポイントの組を選ぶ。core (既定) は今までの 7 つ、extra は
# 通知・ノートの表示・利用者のノート・リアクション・ドライブへのアップロードの 5 つ
# (#4014)。extra の回だけ、seed が利用者ごとにリアクションを付けて通知を溜める。heavy は
# 写真のアップロード・カスタム絵文字のリアクション・ノートの検索・ハッシュタグのタイム
# ラインの 4 つ (#4454) で、その回だけ seed が絵文字・ハッシュタグ・検索の方針・写真を
# 用意する (--data small のときだけ)。mixed は読み取りと投稿の 4 つを同じ区間に同時に
# 流し (#4455)、seed の後に run.sh が利用者ごとに blackhole のリモートのフォロワーを付けて、
# 投稿が配送のジョブを生むようにする。負荷の後に、配送が受け口に届ききるまでの時間を
# drain.json に残す (--data small のときだけ)。stream は、ストリーミングの接続を 100 本
# 張ってローカルタイムラインを購読し、投稿のイベントが届くまでの遅延を測る (#4456)。core の seed のデータは変えない (週 1 回の
# 比較の条件を変えないため)。
#
# --data は DB と Redis に入れておくデータを選ぶ (#4016)。small (既定) は今までの seed
# (API で 50 人 × 50 ノート)、medium は中規模のサーバーを想定したデータ (3,000 人、
# ノート 130 万件など。tests/bench/data/gen.py) を最初に 1 回作り、回ごとに SQL の COPY と
# redis-cli --pipe で流し込む。両側に同じデータが入る (Elythia は本家の DB の形を保つ)。
# --smoke と一緒に使うと、同じ形の小さなデータ (tiny) にする。
#
# --timeline-cache は Elythia のタイムラインの応答のキャッシュ (enableTimelineCache) を
# 選ぶ (#4453)。off (既定) は今までどおり無効にする。on は有効にする。Redis のタイム
# ライン (FTT) は両側とも既定で有効のままで、本家の側は何も変わらない (本家には応答の
# キャッシュが無い)。週ごとの比較の数字を続けて読めるよう、既定は変えない。
#
# --soak MINUTES は、mixed の組の計測の区間を MINUTES 分に伸ばし、その間の app のメモリ
# (memory.current と匿名メモリ) を 10 秒ごと (10 分より短い回は 1 秒ごと) に memory.csv に残す (#4457)。メモリが時間と
# ともに増え続けるか (リークなど) を見る。--endpoints mixed と --scenario unlimited だけで
# 使える (投稿は毎秒 10 件で、利用者ごとの上限 (1 時間に 300 件 × 50 人) を 25 分ほどで超える)。
#
# --smoke は seed を 10 人 × 10 ノートにし、各エンドポイントを 5 秒だけ流す。手順が
# 最後まで通るかを見るためのもので、結果を比較に使わない。
#
# 1. base / head をそれぞれ git worktree に出し、app の image をビルドする
# 2. ラウンドごとに順番を入れ替えて流す (1 回目は base → head、2 回目は head → base …)。
#    同じ順で流すと、後に流す側だけがホストの温まり方 (page cache など) の影響を受ける
# 3. 各回は down -v → up → seed → 止めて起動し直す → ウォームアップ → k6 → down の順で、
#    まっさらな DB から始める。起動し直すのは cgroup を作り直して memory.peak を
#    リセットするため (seed のピークを計測に混ぜない)。seed の間だけは利用者ごとの
#    制限も外す (admin/accounts/create が 1 時間に 30 なので、prod-like では 50 人を
#    作れない)。起動し直すときにシナリオの設定へ戻す。起動し直すときに、app の起動に
#    かかる時間と、負荷をかける前の待機中の CPU とメモリを startup.json に残す (#4452)
# 4. tools/benchcompare で集計し、report.md / report.json を書く
#
# 終了コードは benchcompare に揃える: 0 = 比較できた、1 = 入力を読めない (シナリオの
# 不備を含む)、2 = 比較できない (途中で失敗した回がある、など)。準備 (ビルドなど) の
# 失敗も 1 にする。
#
# **このスクリプトは負荷をかける。** 本番が動いているホストでは、--rounds 2 の動作確認
# までにとどめ、比較の実測は GitHub-hosted runner で行う。
set -Eeuo pipefail
# 準備の失敗は、落ちたコマンドの終了コード (git の 128 など) ではなく 1 で終える
trap 'exit 1' ERR

usage() {
  echo "usage: $0 (--base <ref> | --upstream <version>) --head <ref> [--rounds N] [--scenario prod-like|unlimited] [--endpoints core|extra|heavy|mixed|stream] [--data small|medium] [--timeline-cache off|on] [--soak MINUTES] [--out DIR] [--smoke] [--delivery] [--delivery-notes N] [--delivery-followers N] [--project-name NAME]" >&2
  exit 1
}

here=$(cd "$(dirname "$0")" && pwd)
repo=$(git -C "$here" rev-parse --show-toplevel)
. "$here/run_helpers.sh"

base_ref='' head_ref='' rounds=2 scenario=prod-like endpoints=core data=small out='' smoke=0 upstream='' delivery=0 timeline_cache=off soak=0
project_name="mk-bench-ab-$(date -u +%s)-$$" delivery_notes=2 delivery_followers=2
while [ $# -gt 0 ]; do
  case $1 in
    --base) base_ref=$2; shift 2 ;;
    --upstream) upstream=$2; shift 2 ;;
    --head) head_ref=$2; shift 2 ;;
    --rounds) rounds=$2; shift 2 ;;
    --scenario) scenario=$2; shift 2 ;;
    --endpoints) endpoints=$2; shift 2 ;;
    --data) data=$2; shift 2 ;;
    --timeline-cache) timeline_cache=$2; shift 2 ;;
    --soak) soak=$2; shift 2 ;;
    --out) out=$2; shift 2 ;;
    --smoke) smoke=1; shift ;;
    --delivery) delivery=1; shift ;;
    --delivery-notes) delivery_notes=$2; shift 2 ;;
    --delivery-followers) delivery_followers=$2; shift 2 ;;
    --project-name) project_name=$2; shift 2 ;;
    *) usage ;;
  esac
done
if [ -n "$upstream" ] && [ -n "$base_ref" ]; then usage; fi
if [ -z "$upstream" ] && [ -z "$base_ref" ]; then usage; fi
if [ -z "$head_ref" ]; then usage; fi
if [ "$delivery" -eq 1 ] && [ -n "$upstream" ]; then echo "run.sh: --delivery requires --base" >&2; exit 1; fi
case $rounds in '' | *[!0-9]*) usage ;; esac
# benchcompare は 2 回未満を比較できないとする。流してから分かるのは時間の無駄なので先に止める
[ "$rounds" -ge 2 ] || { echo "run.sh: --rounds must be 2 or more" >&2; exit 1; }
for count in "$delivery_notes" "$delivery_followers"; do
  case $count in '' | *[!0-9]*) usage ;; esac
  [ "$count" -gt 0 ] || usage
done
bench_validate_project_name "$project_name" || {
  echo "run.sh: --project-name must start with 'mk-bench-ab-' and contain at most 32 lowercase letters, digits, '_' or '-'" >&2
  exit 1
}
case $scenario in
  prod-like) disable_limits=false ;;
  unlimited) disable_limits=true ;;
  *) usage ;;
esac
case $endpoints in
  # 外で export されていても、core の seed は変えない
  core) export BENCH_SEED_REACTIONS_PER_USER=0 BENCH_SEED_HEAVY=0 ;;
  # 50 人が 10 個ずつ付けると 500 件。通知の一覧の 1 ページ (20 件) が、フォロー・返信・
  # リアクションの混ざった形になる
  extra) export BENCH_SEED_REACTIONS_PER_USER=10 BENCH_SEED_HEAVY=0 ;;
  # 絵文字・ハッシュタグ・検索の方針・写真を seed が用意する (#4454)
  heavy) export BENCH_SEED_REACTIONS_PER_USER=0 BENCH_SEED_HEAVY=1 ;;
  # 配送の受け口 (blackhole) とリモートのフォロワーは、seed の後に run.sh が用意する (#4455)
  mixed) export BENCH_SEED_REACTIONS_PER_USER=0 BENCH_SEED_HEAVY=0 ;;
  # ストリーミングの購読と投稿 (#4456)。seed は core と同じ
  stream) export BENCH_SEED_REACTIONS_PER_USER=0 BENCH_SEED_HEAVY=0 ;;
  *) usage ;;
esac
case $data in small | medium) ;; *) usage ;; esac
# 0 始まり (08 など) は bash の算術で 8 進数と読まれるので受けない
case $soak in '' | *[!0-9]* | 0?*) usage ;; esac
if [ "$soak" -gt 0 ]; then
  [ "$endpoints" = mixed ] || { echo "run.sh: --soak needs --endpoints mixed" >&2; exit 1; }
  [ "$scenario" = unlimited ] || { echo "run.sh: --soak needs --scenario unlimited (the per-user limits run out within the hour)" >&2; exit 1; }
fi
# heavy の準備は API で流す seed (small) にしかない。medium のデータは gen.py が作る
if [ "$endpoints" = heavy ] && [ "$data" != small ]; then echo "run.sh: --endpoints heavy needs --data small" >&2; exit 1; fi
# リモートのフォロワーは seed の利用者 (bench で始まる名前) に付ける
if [ "$endpoints" = mixed ] && [ "$data" != small ]; then echo "run.sh: --endpoints mixed needs --data small" >&2; exit 1; fi
# mixed で、ローカルの利用者 1 人あたりのリモートのフォロワーの数。投稿 1 件が、この数の
# 配送のジョブを生む (k6/lib/config.js の率と合わせて、配送は毎秒 100 件)
remote_followers=10
# compose.yml が app の MK_ENABLETIMELINECACHE に渡す。外で export されていても、ここで決める
case $timeline_cache in
  off) export BENCH_TIMELINE_CACHE=false ;;
  on) export BENCH_TIMELINE_CACHE=true ;;
  *) usage ;;
esac
if [ "$data" != small ] && [ "$delivery" -eq 1 ]; then echo "run.sh: --delivery uses its own fixture; use it with --data small" >&2; exit 1; fi

if [ ! -r /sys/fs/cgroup/cgroup.controllers ]; then
  echo "run.sh: cgroup v2 is required (memory.peak and cpu.stat are read directly)" >&2
  exit 1
fi

if [ -n "$upstream" ]; then
  if [ "$upstream" = default ]; then
    upstream=$(tr -d '[:space:]' < "$repo/UPSTREAM_MISSKEY_VERSION")
  fi
  # image の tag に使える形 (2026.10.0、2026.10.0-beta.1 など) だけを受ける。
  # 先頭の - は docker の option になる
  if ! [[ $upstream =~ ^[0-9][0-9A-Za-z.-]*$ ]]; then
    echo "run.sh: not an upstream version: '$upstream'" >&2
    exit 1
  fi
  base_ref=misskey/misskey:$upstream
fi
if [ -z "$upstream" ]; then
  base_commit=$(git -C "$repo" rev-parse --verify "$base_ref^{commit}")
fi
# 既に使われている Compose project は停止・削除しない。
bench_assert_project_available "$project_name"
head_commit=$(git -C "$repo" rev-parse --verify "$head_ref^{commit}")

# 結果の表と run.json に、どの組を流したかを残す
if [ "$endpoints" != core ]; then scenario=$scenario-$endpoints; fi
if [ "$data" != small ]; then scenario=$scenario-$data; fi
if [ "$timeline_cache" = on ]; then scenario=$scenario-tlcache; fi
if [ "$soak" -gt 0 ]; then scenario=$scenario-soak${soak}m; fi
out=${out:-$here/results/$(date -u +%Y%m%dT%H%M%SZ)-$scenario}
mkdir -p "$out"
out=$(cd "$out" && pwd)

compose_main=(docker compose -p "$project_name" -f "$here/compose.yml")
compose_upstream=(docker compose -p "$project_name" -f "$here/compose.yml" -f "$here/compose.upstream.yml")
compose=("${compose_main[@]}")
if [ "$smoke" -eq 1 ]; then
  export BENCH_SEED_USERS=10 BENCH_SEED_NOTES=10
  scenario=$scenario-smoke
fi
export BENCH_UID BENCH_GID
BENCH_UID=$(id -u)
BENCH_GID=$(id -g)

work=$(mktemp -d)
# 計測の k6 コンテナには、回ごとに決まった名前を付けて compose run -d で起動する。
# measure はコマンド置換の subshell で動くため、project/round/side から名前を再構成する。
k6_name() { bench_k6_container_name "$project_name" "$1" "$2"; }
delivery_projects=()
delivery_compose_files=()
delivery_cleanup_failed=0
# shellcheck disable=SC2317 # trap から呼ぶ
cleanup() {
  # 後始末の失敗で、比較の終了コード (0 / 2) を ERR trap の 1 に書き換えない
  trap - ERR
  # 途中で止めると、-d で起動した k6 は動き続ける。
  local r s
  for r in $(seq 1 "$rounds"); do
    for s in base head; do docker rm -f "$(k6_name "$r" "$s")" >/dev/null 2>&1 || true; done
  done
  for i in "${!delivery_projects[@]}"; do
    bench_cleanup_delivery_project "${delivery_projects[$i]}" "${delivery_compose_files[$i]}" || true
  done
  "${compose_main[@]}" --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
  for side in base head; do
    if [ -d "$work/$side" ]; then git -C "$repo" worktree remove --force "$work/$side" >/dev/null 2>&1 || true; fi
  done
  rm -rf "$work"
  if [ -n "$upstream" ]; then docker image rm "$(image_of head)" >/dev/null 2>&1 || true; else docker image rm "$(image_of base)" "$(image_of head)" >/dev/null 2>&1 || true; fi
}
trap cleanup EXIT

log() { echo "[run.sh $(date -u +%H:%M:%S)] $*" >&2; }

# ── 1. image ─────────────────────────────────────────────
image_of() {
  if [ -n "$upstream" ] && [ "$1" = base ]; then echo "$base_ref"; return; fi
  echo "mk-bench-ab-app:$project_name-$1-$$"
}
# 本家の側の回は compose.upstream.yml を重ねる
use_side() {
  if [ -n "$upstream" ] && [ "$1" = base ]; then
    compose=("${compose_upstream[@]}")
  else
    compose=("${compose_main[@]}")
  fi
}
build() {
  local side=$1 commit=$2
  log "building $side ($commit)"
  git -C "$repo" worktree add --detach "$work/$side" "$commit" >/dev/null
  docker build -q -f "$here/Dockerfile.app" -t "$(image_of "$side")" "$work/$side" >/dev/null
}
if [ -n "$upstream" ]; then
  log "pulling $base_ref"
  docker pull -q "$base_ref" >/dev/null
  # tag は付け替えられるので、実際に流した image を digest で残す
  base_commit=$(docker image inspect -f '{{index .RepoDigests 0}}' "$base_ref")
  base_commit=${base_commit#*@}
  # 本家の公式 image は Node.js のプロセスが 4 つ (pnpm run migrateandstart と pnpm start の
  # 外側の 2 つ、server、queue の worker) で、起動のたびに migration を流す。両側とも同じ
  # 上限にする
  export BENCH_APP_MEMORY=2048M
  build head "$head_commit"
else
  build base "$base_commit"
  if [ "$head_commit" = "$base_commit" ]; then
    # 同じ commit なら同じ image を使う。ビルドの差を比較に持ち込まない
    docker tag "$(image_of base)" "$(image_of head)"
  else
    build head "$head_commit"
  fi
fi
"${compose[@]}" --profile tools build -q seed
"${compose[@]}" --profile tools pull -q k6 postgres redis web
if [ "$endpoints" = mixed ]; then "${compose[@]}" build -q blackhole; fi

# medium のデータは 1 回だけ作り、すべての回で同じものを流し込む。ローカルの利用者の
# 鍵は 1 つを全員で共有する (秘密鍵をリポジトリに置かないよう、ここで作る)
if [ "$data" != small ]; then
  profile=$data
  if [ "$smoke" -eq 1 ]; then profile=tiny; fi
  log "generating the $profile data"
  mkdir -p "$work/keys"
  openssl genrsa -out "$work/keys/private.pem" 2048 2>/dev/null
  openssl rsa -in "$work/keys/private.pem" -pubout -out "$work/keys/public.pem" 2>/dev/null
  python3 -I "$repo/tests/bench/data/gen.py" --profile "$profile" --out "$work/data" --host web \
    --public-key "$work/keys/public.pem" --private-key "$work/keys/private.pem" > "$out/data-stats.json"
fi

# ref は利用者が渡す文字列なので、JSON は python で組み立てる
python3 - "$out/run.json" "$base_ref" "$base_commit" "$head_ref" "$head_commit" "$scenario" "$rounds" \
  "$delivery" "$delivery_notes" "$delivery_followers" "$BENCH_TIMELINE_CACHE" \
  "$(uname -r)" "$(nproc)" "$(awk -F': ' '/^model name/ {print $2; exit}' /proc/cpuinfo)" "$(docker version -f '{{.Server.Version}}')" "$upstream" <<'PY'
import json, sys
path, bref, bcommit, href, hcommit, scenario, rounds, delivery, delivery_notes, delivery_followers, timeline_cache, kernel, cpus, model, docker, upstream = sys.argv[1:]
run = {
    "base": {"ref": bref, "commit": bcommit},
    "head": {"ref": href, "commit": hcommit},
    "scenario": scenario,
    "rounds": int(rounds),
    "deliveryEnabled": delivery == "1",
    "deliveryNotes": int(delivery_notes) if delivery == "1" else None,
    "deliveryFollowers": int(delivery_followers) if delivery == "1" else None,
    # Elythia のタイムラインのキャッシュ (#4453)。report の先頭に出す
    "timelineCache": timeline_cache == "true",
    "runner": {"kernel": kernel, "cpus": cpus, "cpu_model": model, "docker": docker},
}
if upstream:
    # benchcompare は labels があると、両側をこの名前で呼び、比 (本家 / Elythia) の節を足す
    run["labels"] = {"base": "本家", "head": "Elythia"}
with open(path, "w") as f:
    json.dump(run, f, indent=2, ensure_ascii=False)
PY

# ── 2. 1 回分 ────────────────────────────────────────────
# 失敗しても止めずに meta.json に理由を残し、次の回へ進む。benchcompare が
# 「比較できない」として理由ごと報告する
services=(app postgres redis web)
if [ "$endpoints" = mixed ]; then services+=(blackhole); fi

# 止まったコンテナも含めて引く。落ちたまま止まっていると ps -q は空を返す
started_at() {
  local s id
  for s in "${services[@]}"; do
    id=$("${compose[@]}" ps -a -q "$s")
    if [ -z "$id" ]; then echo "$s=missing"; continue; fi
    docker inspect -f "$s={{.State.Status}} {{.State.StartedAt}}" "$id"
  done
}

measure() {
  local dir=$1 side=$2 round=$3
  export BENCH_RUN_DIR=$dir
  # 本家の利用者ごとの制限は、seed が基本ロールの rateLimitFactor で決める。seed の間は
  # 0 (制限なし) で、終わったら prod-like は 1 (既定の制限)、unlimited は 0 にする。
  # Elythia の側は環境変数 (BENCH_DISABLE_ENDPOINT_RATE_LIMITS) で決めるので渡さない
  export BENCH_SEED_RATE_LIMIT_FACTOR=''
  if [ -n "$upstream" ] && [ "$side" = base ]; then
    if [ "$disable_limits" = true ]; then BENCH_SEED_RATE_LIMIT_FACTOR=0; else BENCH_SEED_RATE_LIMIT_FACTOR=1; fi
  fi

  # この関数は `if ! reason=$(measure ...)` の中で呼ぶので set -e が効かない。失敗しうる
  # 工程には、すべて `|| { echo <理由>; return 1; }` を付ける
  "${compose[@]}" --profile tools down -v --remove-orphans >/dev/null 2>&1 || { echo "could not tear down the previous stack"; return 1; }
  BENCH_DISABLE_ENDPOINT_RATE_LIMITS=true "${compose[@]}" up -d --wait "${services[@]}" >/dev/null 2>&1 \
    || { echo "stack did not start"; return 1; }
  if [ "$data" = small ]; then
    # SEED_STRICT により、作れなかったものがあれば seed は非 0 で終わる
    "${compose[@]}" --profile tools run --rm seed > "$dir/seed.log" 2>&1 || { echo "seed failed"; return 1; }
    if [ "$endpoints" = mixed ]; then
      # seed の利用者に、blackhole のリモートのフォロワーを付ける (#4455)。この後で app を
      # 起動し直すので、app のキャッシュとずれない
      local follows
      follows=$("${compose[@]}" exec -T postgres psql -U misskey -d misskey -v ON_ERROR_STOP=1 -v followers="$remote_followers" -qAt \
        < "$here/remote_followers.sql" 2>> "$dir/seed.log" | tail -n 1) || follows=''
      [ "$follows" = "$((remote_followers * ${BENCH_SEED_USERS:-50}))" ] \
        || { echo "remote followers were not added (got '$follows')"; return 1; }
    fi
  else
    # app が migration を流し終えた (healthy になった) ところで止め、裏で行を入れる。
    # 動いている app の後ろで入れると、app のキャッシュとずれる
    "${compose[@]}" stop app >/dev/null 2>&1 || { echo "app did not stop before the data load"; return 1; }
    "$repo/tests/bench/data/load.sh" load "$work/data" "${compose[@]}" > "$dir/seed.log" 2>&1 || { echo "data load failed"; return 1; }
    # 本家の利用者ごとの制限は基本ロールの rateLimitFactor で決まる (small では seed が
    # API で決める)。unlimited のときだけ 0 にする。既定は 1 (制限あり)
    if [ "$BENCH_SEED_RATE_LIMIT_FACTOR" = 0 ]; then
      local updated
      updated=$("${compose[@]}" exec -T postgres psql -U misskey -d misskey -v ON_ERROR_STOP=1 -qAtc \
        "UPDATE meta SET policies = policies || '{\"rateLimitFactor\": 0}'::jsonb RETURNING 1" 2>> "$dir/seed.log") || updated=''
      [ "$updated" = 1 ] || { echo "could not turn off the upstream rate limits"; return 1; }
    fi
    # k6 は seed の volume の seed-data.json を読む
    "${compose[@]}" --profile tools run --rm --no-deps --entrypoint sh -v "$work/data:/data:ro" seed \
      -c 'cp /data/seed-data.json /seed/seed-data.json' >> "$dir/seed.log" 2>&1 || { echo "could not copy seed-data.json"; return 1; }
  fi

  "${compose[@]}" stop "${services[@]}" >/dev/null 2>&1 || { echo "stack did not stop"; return 1; }
  # 止めてから起動するので、どのコンテナも cgroup が新しくなる (prod-like では制限の
  # 設定が変わるので app は作り直される)。
  # app だけを後から起動し、起動にかかる時間を測る (#4452)。DB と Redis は先に healthy に
  # しておき、app の起動の時間に混ぜない。migration は seed の前の起動で済んでいるので、
  # ここで測るのは 2 回目以降の起動。どちらの image も起動のたびに migration の確認を流す
  # (本家は pnpm run migrateandstart、Elythia は Dockerfile.app の CMD) ので、その分も入る
  BENCH_DISABLE_ENDPOINT_RATE_LIMITS=$disable_limits "${compose[@]}" up -d --wait postgres redis >/dev/null 2>&1 \
    || { echo "stack did not restart"; return 1; }
  # 待つ上限は compose の healthcheck の予算に合わせる (本家は start_period の 600 秒、
  # Elythia は 2 秒 × 60 回)
  local ready_timeout=120
  if [ -n "$upstream" ] && [ "$side" = base ]; then ready_timeout=600; fi
  # 起動を待つ側は compose up より前に裏で始める (compose の戻りを待つと、その時間が
  # 起動の速い側の値の下限になる)
  local bench_ready_poller
  bench_start_ready_poller "$project_name" app "$ready_timeout" "$dir/ready.txt"
  local poller=$bench_ready_poller
  if ! BENCH_DISABLE_ENDPOINT_RATE_LIMITS=$disable_limits "${compose[@]}" up -d --no-deps app >/dev/null 2>&1; then
    kill "$poller" 2>/dev/null || true
    wait "$poller" 2>/dev/null || true
    echo "app did not start"
    return 1
  fi
  wait "$poller" || { echo "app did not become ready"; return 1; }
  local app_id ready_seconds first_poll ready_polls
  read -r app_id ready_seconds first_poll ready_polls < "$dir/ready.txt" || { echo "could not read the ready time"; return 1; }
  BENCH_DISABLE_ENDPOINT_RATE_LIMITS=$disable_limits "${compose[@]}" up -d --wait "${services[@]}" >/dev/null 2>&1 \
    || { echo "stack did not restart"; return 1; }
  # 負荷をかける前に、何もしていないときの app の CPU とメモリを測る (#4452)
  local idle_seconds=30
  if [ "$smoke" -eq 1 ]; then idle_seconds=5; fi
  bench_measure_idle "$app_id" "$ready_seconds" "$first_poll" "$ready_polls" "$idle_seconds" > "$dir/startup.json" \
    || { echo "could not measure the idle app"; return 1; }
  # Redis のキーは、止めるときの保存で起動し直した後に残る。残っていなければ止める
  if [ "$data" != small ]; then
    "$repo/tests/bench/data/load.sh" check-redis "$work/data" "${compose[@]}" >> "$dir/seed.log" 2>&1 \
      || { echo "the loaded Redis keys did not survive the restart"; return 1; }
  fi

  "${compose[@]}" --profile tools run --rm -e SHORT=1 -e WARMUP=1 -e ENDPOINT_SET="$endpoints" k6 run -q --no-summary /scripts/ab/scenarios.js > "$dir/warmup.log" 2>&1 \
    || { echo "warmup failed"; return 1; }
  # ウォームアップの投稿の配送が捌けてから、受け口の数を 0 に戻し、そこまでの投稿の数を
  # 控える (#4455)
  local mixed_notes_before=0
  local receiver_cpu_before='' blackhole_url=''
  if [ "$endpoints" = mixed ]; then
    # port はコンテナを起動するたびに変わるので、ここで引く
    blackhole_url="http://$("${compose[@]}" port blackhole 80)" || { echo "blackhole port not published"; return 1; }
    local settle=0
    bench_settle_deliveries 5 300 "$blackhole_url" || settle=$?
    case $settle in
      0) ;;
      2) echo "the warmup made no deliveries (check federation and allowedPrivateNetworks)"; return 1 ;;
      3) echo "the delivery count was not reset"; return 1 ;;
      *) echo "warmup deliveries did not settle"; return 1 ;;
    esac
    mixed_notes_before=$(bench_count_mixed_notes "${compose[@]}") || { echo "could not count the warmup notes"; return 1; }
    # 受け口が CPU の上限で止められると、配送が捌けるまでの時間が受け口の速さになる。
    # sampler は k6 の終わりで止めるので、捌けるまで待つ間の分を前後の差で別に取る
    local receiver_cg
    receiver_cg=$(bench_cgroup_dir "$("${compose[@]}" ps -q blackhole)") || { echo "could not find the blackhole cgroup"; return 1; }
    receiver_cpu_before=$(awk '$1 == "nr_periods" { p = $2 } $1 == "nr_throttled" { n = $2 } END { if (p != "" && n != "") print p, n }' "$receiver_cg/cpu.stat")
  fi

  local before after port heap_url ids=() s id k6_id
  before=$(started_at)
  # 本家には Go のヒープが無い。"-" を渡すと sampler は読まない
  heap_url=-
  if [ -z "$upstream" ] || [ "$side" != base ]; then
    port=$("${compose[@]}" port app 3000) || { echo "app port not published"; return 1; }
    heap_url="http://$port/debug/pprof/heap?debug=1"
  fi
  for s in "${services[@]}"; do
    id=$("${compose[@]}" ps -q "$s") || id=''
    if [ -z "$id" ]; then echo "$s is not running"; return 1; fi
    ids+=("$s=$id")
  done
  # k6 のコンテナも資源の記録に加える (#3656)。k6 が CPU の上限で止められると、その待ちが
  # 応答の時間に乗るので、benchcompare が k6 の律速を見分けられるようにする。--rm で前に
  # 置いて待つとコンテナの id を sampler に渡せないので、-d で起動して id を引き、終わるのを
  # docker wait で待つ。START_DELAY は、sampler が k6 を読み始めるまで負荷をかけ始めない
  # ための待ち (秒)
  local k6_container
  k6_container=$(k6_name "$round" "$side")
  docker rm -f "$k6_container" >/dev/null 2>&1 || true
  "${compose[@]}" --profile tools run -d --name "$k6_container" -e SHORT="$smoke" -e START_DELAY=3 -e ENDPOINT_SET="$endpoints" -e SOAK_SECONDS="$((soak * 60))" \
    k6 run -q --summary-export=/out/k6-summary.json /scripts/ab/scenarios.js > "$dir/k6-start.log" 2>&1 \
    || { echo "k6 did not start"; return 1; }
  k6_id=$(docker inspect -f '{{.Id}}' "$k6_container") || { echo "k6 container not found"; return 1; }
  ids+=("k6=$k6_id")
  # 長く流す回は、k6 を起動した後から app のメモリを記録する (#4457)。k6 の起動より前に
  # 始めると、失敗で早く戻ったときに止める道が要る。出力は捨てる (measure は $(...) の中で
  # 動くので、裏の処理が標準出力を持ったままだと、置換が終わらない)
  local memory_sampler=''
  if [ "$soak" -gt 0 ]; then
    local app_cg
    app_cg=$(bench_cgroup_dir "$app_id") || { echo "could not find the app cgroup"; return 1; }
    # 10 秒ごとに取る。10 分より短い回 (手順を確かめる smoke など) は、集計に要る行の数
    # (20 行) に届くよう 1 秒ごとにする
    local memory_interval=10
    if [ "$soak" -lt 10 ]; then memory_interval=1; fi
    bench_sample_memory "$app_cg" "$memory_interval" "$dir/memory.csv" >/dev/null 2>&1 &
    memory_sampler=$!
  fi
  # k6 は計測の終わりに自分で終わり、cgroup が消える。sampler には終わってよいと伝える
  "$here/sampler.sh" --may-exit k6 "$dir/resources.csv" "$heap_url" "${ids[@]}" &
  local sampler=$!
  local k6_status
  k6_status=$(docker wait "$k6_container") || k6_status=wait-failed
  local k6_end_ns
  k6_end_ns=$(date +%s%N)
  local memory_status=0
  if [ -n "$memory_sampler" ]; then
    kill -TERM "$memory_sampler" 2>/dev/null || true
    wait "$memory_sampler" || memory_status=$?
  fi
  docker logs "$k6_container" > "$dir/k6.log" 2>&1 || true
  docker rm -f "$k6_container" >/dev/null 2>&1 || true
  kill -TERM "$sampler"
  local sampler_status=0
  wait "$sampler" || sampler_status=$?
  after=$(started_at)

  # k6 がすぐ落ちると sampler も trap を張る前に止められて失敗するので、k6 を先に見る
  [ "$k6_status" = 0 ] || { echo "k6 exited with $k6_status"; return 1; }
  [ "$sampler_status" -eq 0 ] || { echo "sampler failed"; return 1; }
  # sampler は CPU 時間の逆行で再起動を検出するが、1 秒の間に落ちて戻ると見えない
  [ "$before" = "$after" ] || { echo "a container stopped or restarted during the run"; return 1; }
  # メモリの記録が失敗するのは、app の cgroup が消えて読めなくなったとき。
  # その理由が先に出るよう、コンテナの起動の時刻を比べた後に見る
  [ "$memory_status" -eq 0 ] || { echo "the memory sampler failed"; return 1; }
  # 負荷が終わってから、計測の投稿の配送がすべて受け口に届くまでの時間 (#4455)。期待する
  # 数は、計測の区間に DB にできた投稿の数 × フォロワーの数 (ウォームアップの分は受け口の
  # 数を 0 に戻してある)。待つ間に遅れて投稿ができることがあるので、届いたら数え直し、
  # 増えていれば待ち続ける
  if [ "$endpoints" = mixed ]; then
    local created expected drained recount settled=false
    created=$(bench_count_mixed_notes "${compose[@]}") || { echo "could not count the created notes"; return 1; }
    for _ in 1 2 3 4 5; do
      expected=$(((created - mixed_notes_before) * remote_followers))
      [ "$expected" -gt 0 ] || { echo "no mixed notes were created during the load"; return 1; }
      drained=$(bench_wait_deliveries "$expected" 300 "$k6_end_ns" "$blackhole_url") || { echo "could not read the delivery count"; return 1; }
      recount=$(bench_count_mixed_notes "${compose[@]}") || { echo "could not count the created notes"; return 1; }
      if [ "$recount" = "$created" ]; then settled=true; break; fi
      created=$recount
    done
    [ "$settled" = true ] || { echo "notes kept being created after the load"; return 1; }
    local received=${drained#* } arrived=-
    [ "$received" -gt 0 ] || { echo "no deliveries arrived during the load"; return 1; }
    # 届ききったときは、受け口が記録した最後の 1 件の時刻を取る (外から読む手間を含めない)
    if [ "${drained%% *}" != - ]; then
      arrived=$(bench_blackhole_nth "$expected" "$blackhole_url") || { echo "could not read when the last delivery arrived"; return 1; }
    fi
    local receiver_cpu_after
    receiver_cpu_after=$(awk '$1 == "nr_periods" { p = $2 } $1 == "nr_throttled" { n = $2 } END { if (p != "" && n != "") print p, n }' "$receiver_cg/cpu.stat")
    bench_drain_json "$dir/k6-summary.json" "$expected" "$received" "$arrived" "$receiver_cpu_before" "$receiver_cpu_after" > "$dir/drain.json" \
      || { echo "could not write drain.json"; return 1; }
  fi
  # アクセスログで 1 回数十 MB になるので圧縮して残す
  "${compose[@]}" logs --no-color app 2>&1 | gzip > "$dir/app.log.gz" || true
}

measure_delivery() {
  local dir=$1 round=$2 side=$3
  local queue_compose="$repo/tests/bench/queue/compose.yml"
  local delivery_project="${project_name}-delivery-r${round}-${side}"
  local qcompose=(docker compose -p "$delivery_project" -f "$queue_compose")
  local MKGO_IMAGE QUEUE_BENCH_DELIVERY=1 QUEUE_BENCH_STACKS=mkq QUEUE_BENCH_SEED_FAKER=0
  local OUTBOUND_NOTES=$delivery_notes OUTBOUND_FOLLOWERS=$delivery_followers
  local QUEUE_BENCH_EXPORT_DELIVERY=1 QUEUE_BENCH_DELIVERY_STACK=mkq QUEUE_BENCH_RESULTS=$dir
  MKGO_IMAGE=$(image_of "$side")
  export MKGO_IMAGE QUEUE_BENCH_DELIVERY QUEUE_BENCH_STACKS QUEUE_BENCH_SEED_FAKER
  export OUTBOUND_NOTES OUTBOUND_FOLLOWERS QUEUE_BENCH_EXPORT_DELIVERY
  export QUEUE_BENCH_DELIVERY_STACK QUEUE_BENCH_RESULTS

  "${qcompose[@]}" --profile bench --profile outbound --profile delivery \
    build -q seed driver-outbound deliveryreceiver-mkq \
    > "$dir/delivery-build.log" 2>&1 || { delivery_reason="delivery fixture build failed"; return 1; }
  "${qcompose[@]}" --profile delivery --no-build up -d --wait \
    certs postgres-mkq redis-mkq app-mkq nginx-mkq deliveryreceiver-mkq \
    > "$dir/delivery-compose.log" 2>&1 || { delivery_reason="delivery fixture stack failed to start"; return 1; }
  "${qcompose[@]}" --profile bench run --no-deps --rm seed \
    > "$dir/delivery-seed.log" 2>&1 || { delivery_reason="delivery seed failed"; return 1; }
  bench_restart_delivery_stack "${qcompose[@]}" \
    >> "$dir/delivery-compose.log" 2>&1 || {
      delivery_reason="delivery stack restart or health check failed"
      return 1
    }
  "${qcompose[@]}" --profile outbound run --no-deps --rm driver-outbound \
    > "$dir/delivery-driver.log" 2>&1 || { delivery_reason="delivery driver failed"; return 1; }
  [ -s "$dir/delivery.json" ] || { delivery_reason="delivery.json was not written"; return 1; }
}

run_one() {
  local round=$1 side=$2
  local dir=$out/r$round-$side
  mkdir -p "$dir"
  log "round $round/$rounds: $side"
  export APP_IMAGE
  APP_IMAGE=$(image_of "$side")
  use_side "$side"
  local reason completed=true
  if ! reason=$(measure "$dir" "$side" "$round"); then
    completed=false
    reason=${reason:-failed}
    log "round $round $side: $reason"
    "${compose[@]}" logs --no-color > "$dir/compose.log" 2>&1 || true
  fi
  # 途中で失敗した回の k6 が残っていると、down -v が seed の volume を消せない
  docker rm -f "$(k6_name "$round" "$side")" >/dev/null 2>&1 || true
  local delivery_reason=''
  if [ "$delivery" -eq 1 ] && [ "$completed" = true ]; then
    "${compose[@]}" --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
    local delivery_project="${project_name}-delivery-r${round}-${side}"
    local queue_compose="$repo/tests/bench/queue/compose.yml"
    if [ "${#delivery_project}" -gt 63 ]; then
      delivery_reason="delivery Compose project name exceeds 63 characters"
    elif ! bench_assert_project_available "$delivery_project"; then
      delivery_reason="delivery Compose project name is already in use"
    else
      delivery_projects+=("$delivery_project")
      delivery_compose_files+=("$queue_compose")
      if ! bench_run_delivery_with_cleanup "$delivery_project" "$queue_compose" \
        measure_delivery "$dir" "$round" "$side"; then
        delivery_reason=${delivery_reason:-failed}
      fi
    fi
    if [ -n "$delivery_reason" ]; then
      delivery_reason=${delivery_reason:-failed}
      log "round $round $side delivery: $delivery_reason"
      printf '%s\n' "$delivery_reason" > "$dir/delivery-error.txt"
    fi
    if [ "$delivery_cleanup_failed" -eq 1 ]; then
      echo "run.sh: delivery fixture cleanup failed; stopping before another measurement" >&2
      exit 1
    fi
  fi
  "${compose[@]}" --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
  python3 -c 'import json,sys; print(json.dumps({"side": sys.argv[1], "round": int(sys.argv[2]), "completed": sys.argv[3] == "true", "reason": sys.argv[4]}))' \
    "$side" "$round" "$completed" "${reason:-}" > "$dir/meta.json"
}

# 最初の回だけが image の読み込みなどの初回の負担を負わないよう、計測しない起動を 1 回挟む。
# 本家と比べるときは image が 2 つあるので、両方を 1 回ずつ起動する
burn_in_sides=(base)
if [ -n "$upstream" ]; then burn_in_sides=(base head); fi
for side in "${burn_in_sides[@]}"; do
  log "burn-in ($side)"
  use_side "$side"
  APP_IMAGE=$(image_of "$side") BENCH_DISABLE_ENDPOINT_RATE_LIMITS=$disable_limits "${compose[@]}" up -d --wait "${services[@]}" >/dev/null 2>&1 \
    || { echo "run.sh: the stack did not start ($side)" >&2; "${compose[@]}" logs --no-color app > "$out/burn-in-$side.log" 2>&1 || true; exit 1; }
  "${compose[@]}" --profile tools down -v --remove-orphans >/dev/null 2>&1
done
use_side base

for round in $(seq 1 "$rounds"); do
  if [ $((round % 2)) -eq 1 ]; then order=(base head); else order=(head base); fi
  for side in "${order[@]}"; do run_one "$round" "$side"; done
done

# ── 3. 集計 ──────────────────────────────────────────────
status=0
# go run は子の終了コードを 1 に潰す (2 = 比較できない が区別できなくなる) ので、ビルドしてから実行する
(cd "$repo" && go build -o "$work/benchcompare" ./tools/benchcompare)
"$work/benchcompare" -dir "$out" -md "$out/report.md" -json "$out/report.json" || status=$?
log "report: $out/report.md (exit $status)"
exit "$status"
