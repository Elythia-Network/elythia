#!/usr/bin/env bash
set -Eeuo pipefail

here=$(cd "$(dirname "$0")" && pwd)
. "$here/run_helpers.sh"
delivery_projects=()
delivery_compose_files=()
delivery_cleanup_failed=0

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat > "$tmp/docker" <<'DOCKER'
#!/usr/bin/env bash
set -eu
printf 'docker:%s\n' "$*" >> "$BENCH_HELPER_TEST_LOG"
if [[ "$*" == "compose ls --all --quiet" ]]; then
  printf '%s\n' "${BENCH_HELPER_TEST_PROJECTS:-}"
fi
case "$*" in
  "inspect -f {{.State.Pid}} "*) printf '%s\n' "${BENCH_HELPER_TEST_PID:-}" ;;
  "inspect -f {{.State.StartedAt}} "*) printf '%s\n' "${BENCH_HELPER_TEST_STARTED:-}" ;;
  "inspect -f {{.State.Running}} "*) printf '%s\n' "${BENCH_HELPER_TEST_RUNNING:-true}" ;;
  "ps -q --no-trunc --filter label=com.docker.compose.project=mk-bench-ab-ready --filter label=com.docker.compose.service=app")
    # BENCH_HELPER_TEST_PS_EMPTY 回だけ、まだコンテナが無いことにする
    n=$(cat "$BENCH_HELPER_TEST_PS_COUNT" 2>/dev/null || echo 0)
    echo $((n + 1)) > "$BENCH_HELPER_TEST_PS_COUNT"
    if [ "$n" -ge "${BENCH_HELPER_TEST_PS_EMPTY:-0}" ]; then printf '%b' "${BENCH_HELPER_TEST_IDS:-}"; fi ;;
  "port abc 3000/tcp") printf '%b' "${BENCH_HELPER_TEST_PORTS:-}" ;;
  *"exec -T postgres psql -U misskey -d misskey -qAt -c SELECT count(*) FROM note WHERE text LIKE 'bench mixed %'")
    printf '%s\n' "${BENCH_HELPER_TEST_NOTES:-}" ;;
esac
exit "${BENCH_HELPER_TEST_DOCKER_EXIT:-0}"
DOCKER
chmod +x "$tmp/docker"
export PATH="$tmp:$PATH"
export BENCH_HELPER_TEST_LOG="$tmp/commands.log"

if bench_validate_project_name mk; then
  echo "unsafe project name was accepted" >&2
  exit 1
fi
bench_validate_project_name mk-bench-ab-safe_1
[[ "$(bench_k6_container_name mk-bench-ab-run1 2 base)" == "mk-bench-ab-run1-k6-r2-base" ]]
[[ "$(bench_k6_container_name mk-bench-ab-run1 2 base)" != "$(bench_k6_container_name mk-bench-ab-run2 2 base)" ]]
max_project=mk-bench-ab-aaaaaaaaaaaaaaaaaaaa
bench_validate_project_name "$max_project"
if bench_validate_project_name mk-bench-ab-Uppercase; then
  echo "uppercase project name was accepted" >&2
  exit 1
fi
for invalid_project in \
  mk-bench-ab-bad/name \
  mk-bench-ab-aaaaaaaaaaaaaaaaaaaaa; do
  if bench_validate_project_name "$invalid_project"; then
    echo "invalid project name was accepted: $invalid_project" >&2
    exit 1
  fi
done
max_k6_name=$(bench_k6_container_name "$max_project" 12 head)
[[ "$max_k6_name" == "$max_project-k6-r12-head" ]]
[[ "$max_k6_name" =~ ^[a-z0-9][a-z0-9_-]*$ ]]
[[ "${#max_k6_name}" -le 63 ]]

export BENCH_HELPER_TEST_PROJECTS=mk-bench-ab-existing
if bench_assert_project_available mk-bench-ab-existing; then
  echo "existing project name was accepted" >&2
  exit 1
fi
if [[ $(cat "$BENCH_HELPER_TEST_LOG") == *"down"* ]]; then
  echo "collision check issued a destructive down" >&2
  exit 1
fi

fail_driver() {
  printf 'driver:failed\n' >> "$BENCH_HELPER_TEST_LOG"
  return 17
}
export BENCH_HELPER_TEST_PROJECTS=
delivery_projects+=(mk-bench-ab-safe_1-delivery-r1-base)
delivery_compose_files+=(/tmp/isolated-compose.yml)
status=0
bench_run_delivery_with_cleanup mk-bench-ab-safe_1-delivery-r1-base \
  /tmp/isolated-compose.yml fail_driver || status=$?
[[ "$status" -eq 17 ]]
commands=$(cat "$BENCH_HELPER_TEST_LOG")
[[ "$commands" == *"driver:failed"*"docker:compose -p mk-bench-ab-safe_1-delivery-r1-base -f /tmp/isolated-compose.yml --profile bench --profile outbound --profile delivery down -v --remove-orphans --rmi local"* ]]
[[ "${#delivery_projects[@]}" -eq 0 ]]

succeed_driver() { return 0; }
delivery_projects+=(mk-bench-ab-safe_1-delivery-r2-head)
delivery_compose_files+=(/tmp/isolated-compose.yml)
export BENCH_HELPER_TEST_DOCKER_EXIT=1
status=0
bench_run_delivery_with_cleanup mk-bench-ab-safe_1-delivery-r2-head \
  /tmp/isolated-compose.yml succeed_driver || status=$?
[[ "$status" -eq 1 ]]
[[ "$delivery_cleanup_failed" -eq 1 ]]
[[ "${#delivery_projects[@]}" -eq 1 ]]

: > "$BENCH_HELPER_TEST_LOG"
export BENCH_HELPER_TEST_DOCKER_EXIT=0
bench_restart_delivery_stack docker compose -p mk-bench-ab-order -f /tmp/order-compose.yml
expected_restart_order=$(cat <<'EXPECTED'
docker:compose -p mk-bench-ab-order -f /tmp/order-compose.yml restart --no-deps app-mkq
docker:compose -p mk-bench-ab-order -f /tmp/order-compose.yml --no-build up -d --wait app-mkq
docker:compose -p mk-bench-ab-order -f /tmp/order-compose.yml restart --no-deps nginx-mkq
docker:compose -p mk-bench-ab-order -f /tmp/order-compose.yml --no-build up -d --wait nginx-mkq
EXPECTED
)
[[ "$(cat "$BENCH_HELPER_TEST_LOG")" == "$expected_restart_order" ]]
# 起動の時間と、何もしていないときの資源 (#4452)
cat > "$tmp/curl" <<'CURL'
#!/usr/bin/env bash
# 受け口 (blackhole、#4455) の口。数はファイルから返し、ファイルが無ければ読めなかったことにする
url="${!#}"
case $url in
  */stats)
    [ -f "${BENCH_HELPER_TEST_HITS:-/nonexistent}" ] || exit 7
    if [ -n "${BENCH_HELPER_TEST_STATS_BODY:-}" ]; then printf '%s' "$BENCH_HELPER_TEST_STATS_BODY"; exit 0; fi
    printf '{"hits":%s}' "$(cat "$BENCH_HELPER_TEST_HITS")"
    exit 0 ;;
  */nth\?n=*)
    printf '%s\n' "$url" > "$BENCH_HELPER_TEST_HITS.nth-url"
    printf '%s' "${BENCH_HELPER_TEST_NTH_BODY:-}"
    exit 0 ;;
  */reset)
    # POST で呼ばれたときだけ。BENCH_HELPER_TEST_RESET_BROKEN のときは、成功を返すが 0 に戻らない
    [[ " $* " == *" -X POST "* ]] || exit 22
    [ -n "${BENCH_HELPER_TEST_RESET_BROKEN:-}" ] || echo 0 > "$BENCH_HELPER_TEST_HITS"
    exit 0 ;;
esac
# BENCH_HELPER_TEST_CURL_FAILS 回だけ失敗してから成功する。失敗するときは 0.2 秒かける
# (偽の sleep は待たないので、1 回目の確認から応答までの時間をここで作る)
n=$(cat "$BENCH_HELPER_TEST_CURL_COUNT" 2>/dev/null || echo 0)
echo $((n + 1)) > "$BENCH_HELPER_TEST_CURL_COUNT"
printf '%s\n' "${!#}" > "$BENCH_HELPER_TEST_CURL_COUNT.url"
if [ "$n" -lt "${BENCH_HELPER_TEST_CURL_FAILS:-0}" ]; then
  [ "${BENCH_HELPER_TEST_CURL_FAILS:-0}" -gt 100 ] || /bin/sleep 0.2
  exit 1
fi
CURL
cat > "$tmp/sleep" <<'SLEEP'
#!/usr/bin/env bash
# 待っている間に app が CPU を使ったことにする
if [ -n "${BENCH_HELPER_TEST_CGROUP:-}" ]; then
  printf 'usage_usec 1250000\nuser_usec 1\n' > "$BENCH_HELPER_TEST_CGROUP/cpu.stat"
fi
# 待つたびに受け口の数を 1 増やす (配送が届き続けている)
if [ -n "${BENCH_HELPER_TEST_HITS_GROW:-}" ]; then
  echo $(($(cat "$BENCH_HELPER_TEST_HITS") + 1)) > "$BENCH_HELPER_TEST_HITS"
fi
SLEEP
chmod +x "$tmp/curl" "$tmp/sleep"
export BENCH_HELPER_TEST_CURL_COUNT="$tmp/curl-count"

mkdir -p "$tmp/proc/4242" "$tmp/cg/system.slice/docker-abc.scope"
printf '0::/system.slice/docker-abc.scope\n' > "$tmp/proc/4242/cgroup"
export BENCH_PROC_ROOT="$tmp/proc" BENCH_CGROUP_ROOT="$tmp/cg" BENCH_HELPER_TEST_PID=4242
[[ "$(bench_cgroup_dir abc)" == "$tmp/cg/system.slice/docker-abc.scope" ]]
# 止まったコンテナは PID が 0 になる。/proc/0 を読ませない (読めるファイルがあっても)
mkdir -p "$tmp/proc/0"
printf '0::/\n' > "$tmp/proc/0/cgroup"
BENCH_HELPER_TEST_PID=0
if bench_cgroup_dir abc >/dev/null 2>&1; then
  echo "a stopped container's cgroup was accepted" >&2
  exit 1
fi
BENCH_HELPER_TEST_PID=4242

# 起動から 1 秒より前の時刻を起点にし、コンテナが見つかるまで 2 回空振りし、2 回失敗して
# から応答させる。1 秒以上で、待ちの上限 (10 秒) より短い
export BENCH_HELPER_TEST_STARTED BENCH_HELPER_TEST_CURL_FAILS=2 BENCH_HELPER_TEST_PS_COUNT="$tmp/ps-count"
export BENCH_HELPER_TEST_PS_EMPTY=2 BENCH_HELPER_TEST_IDS='abc\n' BENCH_HELPER_TEST_PORTS='127.0.0.1:32768\n'
BENCH_HELPER_TEST_STARTED=$(date -u -d '-1 second' +%Y-%m-%dT%H:%M:%S.%NZ)
ready=$(bench_wait_ready mk-bench-ab-ready app 10)
read -r ready_id ready_s first_s polls <<< "$ready"
[[ "$ready_id" == abc ]]
[[ "$ready_s" =~ ^[0-9]+\.[0-9]{3}$ ]] && [[ "$first_s" =~ ^[0-9]+\.[0-9]{3}$ ]]
# 1 回目の確認の時刻は、失敗した 2 回 (0.2 秒ずつ) の分だけ応答より前
awk -v r="$ready_s" -v f="$first_s" 'BEGIN { exit !(r >= 1 && r < 10 && f >= 1 && r - f >= 0.35) }'
[[ "$(cat "$BENCH_HELPER_TEST_CURL_COUNT.url")" == http://127.0.0.1:32768/healthz ]]
[[ "$polls" -eq 3 ]]
[[ "$(cat "$BENCH_HELPER_TEST_CURL_COUNT")" -eq 3 ]]
[[ "$(cat "$BENCH_HELPER_TEST_PS_COUNT")" -eq 3 ]]
# 1 回目の poll で応答したら、回数は 1
rm -f "$BENCH_HELPER_TEST_CURL_COUNT" "$BENCH_HELPER_TEST_PS_COUNT"
BENCH_HELPER_TEST_CURL_FAILS=0 BENCH_HELPER_TEST_PS_EMPTY=0
[[ "$(bench_wait_ready mk-bench-ab-ready app 10 | awk '{ print $4 }')" -eq 1 ]]
# IPv4 と IPv6 の両方に publish されていたら、最初の行を使う
rm -f "$BENCH_HELPER_TEST_CURL_COUNT"
BENCH_HELPER_TEST_PORTS='127.0.0.1:32768\n[::1]:32768\n'
bench_wait_ready mk-bench-ab-ready app 10 >/dev/null
[[ "$(cat "$BENCH_HELPER_TEST_CURL_COUNT.url")" == http://127.0.0.1:32768/healthz ]]
BENCH_HELPER_TEST_PORTS='127.0.0.1:32768\n'
# 同じ service のコンテナが 2 つあれば、どちらを測っているか分からないので失敗する
BENCH_HELPER_TEST_IDS='abc\ndef\n'
before=$(date +%s)
if bench_wait_ready mk-bench-ab-ready app 10 >/dev/null; then
  echo "two containers of one service were measured" >&2
  exit 1
fi
[[ $(($(date +%s) - before)) -lt 5 ]]
BENCH_HELPER_TEST_IDS='abc\n'
# 応答しないまま上限を過ぎたら失敗する
rm -f "$BENCH_HELPER_TEST_CURL_COUNT"
BENCH_HELPER_TEST_CURL_FAILS=1000000
if bench_wait_ready mk-bench-ab-ready app 1 >/dev/null; then
  echo "an app that never answered was reported ready" >&2
  exit 1
fi
# 起動の直後に止まったら、上限 (10 秒) まで待たずに失敗する
export BENCH_HELPER_TEST_RUNNING=false
before=$(date +%s)
if bench_wait_ready mk-bench-ab-ready app 10 >/dev/null; then
  echo "a stopped app was reported ready" >&2
  exit 1
fi
[[ $(($(date +%s) - before)) -lt 5 ]]
# port を引く前に止まっても (止まったコンテナは port を返さない)、上限まで待たない
before=$(date +%s)
if BENCH_HELPER_TEST_PORTS='' bench_wait_ready mk-bench-ab-ready app 10 >/dev/null; then
  echo "a stopped app without a port was reported ready" >&2
  exit 1
fi
[[ $(($(date +%s) - before)) -lt 5 ]]
unset BENCH_HELPER_TEST_RUNNING
# 呼んだ側が先に終わっていたら、上限まで待たずに抜ける
true &
gone=$!
wait "$gone"
before=$(date +%s)
if bench_wait_ready mk-bench-ab-ready app 10 "$gone" >/dev/null; then
  echo "a poller whose parent was gone kept running" >&2
  exit 1
fi
[[ $(($(date +%s) - before)) -lt 5 ]]
# 裏で始めると、呼んだ shell が親になる。呼んだ shell が先に終わったら、上限 (10 秒) まで
# 待たずに抜ける
( bench_start_ready_poller mk-bench-ab-ready app 10 "$tmp/ready-orphan"; echo "$bench_ready_poller" > "$tmp/poller-pid" )
orphan=$(cat "$tmp/poller-pid")
for _ in $(seq 50); do kill -0 "$orphan" 2>/dev/null || break; /bin/sleep 0.1; done
if kill -0 "$orphan" 2>/dev/null; then
  echo "a poller outlived the shell that started it" >&2
  exit 1
fi
# 呼んだ shell が生きていれば、最後まで待って結果を書く
rm -f "$BENCH_HELPER_TEST_CURL_COUNT"
BENCH_HELPER_TEST_CURL_FAILS=1
bench_start_ready_poller mk-bench-ab-ready app 10 "$tmp/ready-live"
wait "$bench_ready_poller"
[[ "$(awk '{ print $1, $4 }' "$tmp/ready-live")" == "abc 2" ]]
BENCH_HELPER_TEST_CURL_FAILS=1000000
# 生きている呼び出し元なら続ける
rm -f "$BENCH_HELPER_TEST_CURL_COUNT"
BENCH_HELPER_TEST_CURL_FAILS=0
bench_wait_ready mk-bench-ab-ready app 10 "$$" >/dev/null
BENCH_HELPER_TEST_CURL_FAILS=1000000
# 起動の時刻が 1 回目の確認より後なら (時計が合わない)、測れていないとして失敗する
rm -f "$BENCH_HELPER_TEST_CURL_COUNT"
BENCH_HELPER_TEST_CURL_FAILS=0
saved_started=$BENCH_HELPER_TEST_STARTED
BENCH_HELPER_TEST_STARTED=$(date -u -d '+1 hour' +%Y-%m-%dT%H:%M:%S.%NZ)
if bench_wait_ready mk-bench-ab-ready app 10 >/dev/null; then
  echo "a start after the first poll was accepted" >&2
  exit 1
fi
BENCH_HELPER_TEST_STARTED=$saved_started
BENCH_HELPER_TEST_CURL_FAILS=1000000
# コンテナが現れないまま上限を過ぎたら失敗する
BENCH_HELPER_TEST_IDS=''
if bench_wait_ready mk-bench-ab-ready app 1 >/dev/null; then
  echo "a missing container was reported ready" >&2
  exit 1
fi
BENCH_HELPER_TEST_IDS='abc\n'

cg="$tmp/cg/system.slice/docker-abc.scope"
printf 'usage_usec 1000000\nuser_usec 1\n' > "$cg/cpu.stat"
printf '314572800\n' > "$cg/memory.current"
printf 'anon 209715200\nfile 104857600\n' > "$cg/memory.stat"
export BENCH_HELPER_TEST_CGROUP="$cg"
idle_json=$(bench_measure_idle abc 2.345 0.051 40 30)
[[ "$idle_json" == '{"readySeconds": 2.345, "firstPollSeconds": 0.051, "readyPolls": 40, "idleSeconds": 30, "idleCpuUsec": 250000, "idleMemoryBytes": 314572800, "idleAnonBytes": 209715200}' ]]
python3 -c 'import json, sys; json.loads(sys.argv[1])' "$idle_json"
# memory.stat に anon が無ければ失敗する (空の値を JSON に書かない)
printf 'file 104857600\n' > "$cg/memory.stat"
if bench_measure_idle abc 2.345 0.051 40 30 >/dev/null; then
  echo "a cgroup without anon was measured" >&2
  exit 1
fi
unset BENCH_HELPER_TEST_CGROUP
# --timeline-cache の値が app に届く配線 (#4453)。compose.yml の行と、run.sh が値を
# 決める case を名指しで見る (ほかに確かめる経路が無い)
grep -Fqx '      MK_ENABLETIMELINECACHE: "${BENCH_TIMELINE_CACHE:-false}"' "$here/compose.yml"
grep -Fqx '  off) export BENCH_TIMELINE_CACHE=false ;;' "$here/run.sh"
grep -Fqx '  on) export BENCH_TIMELINE_CACHE=true ;;' "$here/run.sh"
# 受け口の数を読み、ウォームアップの配送が止まるのを待ち、計測の配送が届ききるまでを測る (#4455)
export BENCH_HELPER_TEST_HITS="$tmp/hits"
echo 7 > "$BENCH_HELPER_TEST_HITS"
[[ "$(bench_blackhole_hits http://127.0.0.1:9)" == 7 ]]
# 数が止まっていれば、0 に戻して抜ける
bench_settle_deliveries 1 10 http://127.0.0.1:9
[[ "$(cat "$BENCH_HELPER_TEST_HITS")" == 0 ]]
# 0 に戻す操作が効かなければ、3 で失敗する (前の配送が計測の数に混ざる)
echo 7 > "$BENCH_HELPER_TEST_HITS"
status=0
BENCH_HELPER_TEST_RESET_BROKEN=1 bench_settle_deliveries 1 10 http://127.0.0.1:9 || status=$?
[[ "$status" -eq 3 ]]
# 1 件も届いていなければ、2 で失敗する (連合の設定の誤りなどで配送が起きていない)
echo 0 > "$BENCH_HELPER_TEST_HITS"
status=0
bench_settle_deliveries 1 10 http://127.0.0.1:9 || status=$?
[[ "$status" -eq 2 ]]
# N 件目が届いた時刻を受け口から読む。形の違う応答は失敗にする
[[ "$(BENCH_HELPER_TEST_NTH_BODY='{"at":1900000004000000000}' bench_blackhole_nth 5 http://127.0.0.1:9)" == 1900000004000000000 ]]
[[ "$(cat "$BENCH_HELPER_TEST_HITS.nth-url")" == 'http://127.0.0.1:9/nth?n=5' ]]
if BENCH_HELPER_TEST_NTH_BODY='404 page not found' bench_blackhole_nth 5 http://127.0.0.1:9 >/dev/null; then
  echo "a missing arrival time was accepted" >&2
  exit 1
fi
# 形の違う応答は、数として読まない
if BENCH_HELPER_TEST_STATS_BODY='{"other":1}' bench_blackhole_hits http://127.0.0.1:9 >/dev/null; then
  echo "a stats body without hits was read as a count" >&2
  exit 1
fi
# 届き続けている間は 0 に戻さず、上限で 1 で失敗する
echo 7 > "$BENCH_HELPER_TEST_HITS"
status=0
BENCH_HELPER_TEST_HITS_GROW=1 bench_settle_deliveries 1 2 http://127.0.0.1:9 || status=$?
[[ "$status" -eq 1 ]]
[[ "$(cat "$BENCH_HELPER_TEST_HITS")" != 0 ]]
# 期待した数に届いたら、負荷の終わりからの秒数と数を出す
echo 3000 > "$BENCH_HELPER_TEST_HITS"
start=$(( $(date +%s%N) - 1500000000 ))
read -r drain_s drain_hits <<< "$(bench_wait_deliveries 3000 10 "$start" http://127.0.0.1:9)"
[[ "$drain_hits" == 3000 ]]
awk -v s="$drain_s" 'BEGIN { exit !(s >= 1.5 && s < 10) }'
# 届くまで待つ (待つたびに 1 件ずつ届く)
echo 2995 > "$BENCH_HELPER_TEST_HITS"
read -r drain_s drain_hits <<< "$(BENCH_HELPER_TEST_HITS_GROW=1 bench_wait_deliveries 3000 10 "$(date +%s%N)" http://127.0.0.1:9)"
[[ "$drain_hits" == 3000 ]] && [[ "$drain_s" != - ]]
# 上限までに届ききらなければ、秒数の代わりに - を出す
echo 10 > "$BENCH_HELPER_TEST_HITS"
[[ "$(bench_wait_deliveries 3000 1 "$(( $(date +%s%N) - 2000000000 ))" http://127.0.0.1:9)" == "- 10" ]]
# 数が読めなければ失敗する
rm -f "$BENCH_HELPER_TEST_HITS"
if bench_wait_deliveries 3000 1 "$(date +%s%N)" http://127.0.0.1:9 >/dev/null; then
  echo "an unreadable delivery count was accepted" >&2
  exit 1
fi
unset BENCH_HELPER_TEST_HITS
# mixed の投稿は DB で数える。数でない応答は失敗にする
[[ "$(BENCH_HELPER_TEST_NOTES=42 bench_count_mixed_notes docker compose -p p)" == 42 ]]
if BENCH_HELPER_TEST_NOTES='ERROR' bench_count_mixed_notes docker compose -p p >/dev/null; then
  echo "a non-numeric note count was accepted" >&2
  exit 1
fi
# drain.json の組み立て。最後の配送の時刻から区間の終わりを引き、区間の中なら 0 (#4455)
printf '{"metrics":{"bench_window_end_ms{endpoint:mixed-notes-create}":{"value":1900000000000}}}' > "$tmp/summary.json"
[[ "$(bench_drain_json "$tmp/summary.json" 300 300 1900000001500000000 "100 5" "160 7")" == '{"expected": 300, "received": 300, "drainSeconds": 1.5, "receiverPeriods": 60, "receiverThrottled": 2}' ]]
[[ "$(bench_drain_json "$tmp/summary.json" 300 300 1899999999000000000 "" "")" == '{"expected": 300, "received": 300, "drainSeconds": 0.0, "receiverPeriods": null, "receiverThrottled": null}' ]]
[[ "$(bench_drain_json "$tmp/summary.json" 300 120 - "100 5" "160 7")" == '{"expected": 300, "received": 120, "drainSeconds": null, "receiverPeriods": 60, "receiverThrottled": 2}' ]]
# 区間の終わりが summary に無ければ失敗する
printf '{"metrics":{}}' > "$tmp/summary.json"
if bench_drain_json "$tmp/summary.json" 300 300 1 "" "" >/dev/null 2>&1; then
  echo "a summary without the window end was accepted" >&2
  exit 1
fi
grep -Fqx '  mixed) export BENCH_SEED_REACTIONS_PER_USER=0 BENCH_SEED_HEAVY=0 ;;' "$here/run.sh"
grep -Fqx '  stream) export BENCH_SEED_REACTIONS_PER_USER=0 BENCH_SEED_HEAVY=0 ;;' "$here/run.sh"
# ストリーミングは nginx で upgrade を通す (#4456)
grep -Fqx '      proxy_set_header Connection "upgrade";' "$here/nginx.conf"
grep -Fqx 'if [ "$endpoints" = mixed ]; then services+=(blackhole); fi' "$here/run.sh"

# 長く流す回のメモリの記録 (#4457)。止めるまで、今のメモリと匿名メモリを書き続ける
mem_cg="$tmp/memcg"
mkdir -p "$mem_cg"
printf '314572800\n' > "$mem_cg/memory.current"
printf 'anon 209715200\nfile 1\n' > "$mem_cg/memory.stat"
bench_sample_memory "$mem_cg" 0 "$tmp/memory.csv" &
sampler_pid=$!
for _ in $(seq 50); do [ "$(wc -l < "$tmp/memory.csv")" -ge 3 ] && break; /bin/sleep 0.05; done
kill -TERM "$sampler_pid"
wait "$sampler_pid"
[[ "$(head -n 1 "$tmp/memory.csv")" == "t_ms,memory_current,anon" ]]
[[ "$(wc -l < "$tmp/memory.csv")" -ge 3 ]]
[[ "$(sed -n 2p "$tmp/memory.csv")" =~ ^[0-9]{13},314572800,209715200$ ]]
# cgroup が読めなくなったら (コンテナが落ちた) 失敗で終わる
rm "$mem_cg/memory.stat"
# (trap が test の shell に残らないよう、subshell で呼ぶ)
status=0
(bench_sample_memory "$mem_cg" 0 "$tmp/memory2.csv") || status=$?
[[ "$status" -eq 1 ]]
grep -Fqx '    --soak) soak=$2; shift 2 ;;' "$here/run.sh"
# 0 始まり (08 など) は 8 進数と読まれて算術で落ちるので、引数の時点で断る
grep -Fqx "case \$soak in '' | *[!0-9]* | 0?*) usage ;; esac" "$here/run.sh"

# --endpoints heavy の準備を seed に渡す配線 (#4454)。compose.yml の行と、run.sh が値を
# 決める case を名指しで見る
grep -Fqx '      SEED_HEAVY: "${BENCH_SEED_HEAVY:-0}"' "$here/compose.yml"
grep -Fqx '  heavy) export BENCH_SEED_REACTIONS_PER_USER=0 BENCH_SEED_HEAVY=1 ;;' "$here/run.sh"
grep -Fqx '  core) export BENCH_SEED_REACTIONS_PER_USER=0 BENCH_SEED_HEAVY=0 ;;' "$here/run.sh"
grep -Fqx '  extra) export BENCH_SEED_REACTIONS_PER_USER=10 BENCH_SEED_HEAVY=0 ;;' "$here/run.sh"
grep -Fqx 'if [ "$endpoints" = heavy ] && [ "$data" != small ]; then echo "run.sh: --endpoints heavy needs --data small" >&2; exit 1; fi' "$here/run.sh"
echo "run helper checks passed"
