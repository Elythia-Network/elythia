#!/usr/bin/env bash

# Keep all Compose project names under the benchmark namespace. run.sh also
# checks that a selected name is not already present before it can run `down`.
bench_validate_project_name() {
  local name=$1
  [[ "$name" =~ ^mk-bench-ab-[a-z0-9][a-z0-9_-]{0,19}$ ]]
}

bench_k6_container_name() {
  printf '%s-k6-r%s-%s' "$1" "$2" "$3"
}

bench_assert_project_available() {
  local project=$1 existing name
  if ! existing=$(docker compose ls --all --quiet); then
    echo "run.sh: could not inspect existing Compose projects" >&2
    return 1
  fi
  while IFS= read -r name; do
    if [[ "$name" == "$project" ]]; then
      echo "run.sh: Compose project '$project' already exists; choose a fresh benchmark name" >&2
      return 1
    fi
  done <<< "$existing"
}

bench_cleanup_delivery_project() {
  local project=$1 compose_file=$2
  docker compose -p "$project" -f "$compose_file" \
    --profile bench --profile outbound --profile delivery \
    down -v --remove-orphans --rmi local >/dev/null 2>&1
}

# nginx resolves app-mkq's container address when nginx starts. Restart the
# app first and wait for it to become healthy before restarting nginx.
bench_restart_delivery_stack() {
  local -a compose=("$@")
  "${compose[@]}" restart --no-deps app-mkq || return $?
  "${compose[@]}" --no-build up -d --wait app-mkq || return $?
  "${compose[@]}" restart --no-deps nginx-mkq || return $?
  "${compose[@]}" --no-build up -d --wait nginx-mkq
}

bench_forget_delivery_project() {
  local project=$1 i
  for i in "${!delivery_projects[@]}"; do
    if [[ "${delivery_projects[$i]}" == "$project" ]]; then
      unset "delivery_projects[$i]" "delivery_compose_files[$i]"
    fi
  done
}

# Always tear down a delivery fixture before returning to the HTTP rounds,
# including when its build, setup, seed, or driver fails.
bench_run_delivery_with_cleanup() {
  local project=$1 compose_file=$2 status=0 cleanup_status=0
  shift 2
  "$@" || status=$?
  bench_cleanup_delivery_project "$project" "$compose_file" || cleanup_status=$?
  if [[ "$cleanup_status" -eq 0 ]]; then
    bench_forget_delivery_project "$project"
  else
    delivery_reason="delivery fixture cleanup failed"
    delivery_cleanup_failed=1
    status=1
  fi
  return "$status"
}

# bench_cgroup_dir <container id> prints the cgroup v2 directory of the
# container, from the PID's /proc/<pid>/cgroup (as sampler.sh does), so it does
# not depend on the cgroup driver.
bench_cgroup_dir() {
  local pid rel
  pid=$(docker inspect -f '{{.State.Pid}}' "$1") || return 1
  [[ "$pid" =~ ^[1-9][0-9]*$ ]] || return 1
  rel=$(sed -n 's/^0:://p' "${BENCH_PROC_ROOT:-/proc}/$pid/cgroup") || return 1
  [ -n "$rel" ] || return 1
  printf '%s%s\n' "${BENCH_CGROUP_ROOT:-/sys/fs/cgroup}" "$rel"
}

# bench_wait_ready <compose project> <service> <timeout seconds> [<parent pid>] waits for
# the service's container to start and answer 2xx on /healthz of its
# published port 3000, and prints "<container id> <ready seconds> <first poll
# seconds> <polls>": the seconds from the container's start
# (.State.StartedAt) to the first 2xx answer and to the first poll, with
# millisecond precision, and how many polls it took (#4452). It fails when the
# container stops before it answers, when the parent process is gone, or at
# the timeout.
#
# compose の healthcheck は 2 秒ごとなので、--wait の戻りでは起動の時間を 2 秒の粒度でしか
# 測れない。ここでは 50ms ごとに自分で見る。compose up より前に裏で動かし始め、コンテナは
# compose を通さずにラベルで探す (compose ps / port は 1 回ごとに compose の起動と project の
# 解析が要り、その待ちが起動の速い側の値の下限になる)。1 回目の poll で応答したときは、
# 起動の時間はそれより短い (上限しか分からない) ので、回数を残して集計で見分ける。
# 止まったコンテナ (起動の直後に落ちた) を上限まで待たないよう、見つけた後は port を
# 引けなかったときと 20 回に 1 回、動いているかを見る。見つける前に落ちたものは見分け
# られない (止まった古いコンテナと区別できない) ので、上限まで待つ。
# 裏で動かすので、呼んだ側 (parent pid) が中断されて先に終わったら抜ける (非対話の bash の
# 裏のジョブは SIGINT を無視し、上限まで docker ps を叩き続けるため)
bench_wait_ready() {
  local project=$1 service=$2 timeout=$3 parent=${4:-} deadline id='' port='' running
  local started started_ns first_ns='' ready_ns='' polls=0
  deadline=$(($(date +%s) + timeout))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    if [ -n "$parent" ] && ! kill -0 "$parent" 2>/dev/null; then return 1; fi
    if [ -z "$id" ]; then
      id=$(docker ps -q --no-trunc --filter "label=com.docker.compose.project=$project" \
        --filter "label=com.docker.compose.service=$service") || id=''
      # 同じ service のコンテナが 2 つあれば、どちらを測っているか分からない
      case $id in *[[:space:]]*) return 1 ;; esac
    fi
    if [ -n "$id" ] && [ -z "$port" ]; then
      port=$(docker port "$id" 3000/tcp 2>/dev/null) || port=''
      case $port in *[[:space:]]*) port=${port%%[[:space:]]*} ;; esac
      # 止まったコンテナは port を返さないので、ここで止まりを見ないと上限まで回る
      if [ -z "$port" ]; then
        running=$(docker inspect -f '{{.State.Running}}' "$id") || return 1
        [ "$running" = true ] || return 1
      fi
    fi
    if [ -n "$port" ]; then
      [ -n "$first_ns" ] || first_ns=$(date +%s%N)
      polls=$((polls + 1))
      if curl -fsS -o /dev/null -m 1 "http://$port/healthz" 2>/dev/null; then
        ready_ns=$(date +%s%N)
        break
      fi
      if [ $((polls % 20)) -eq 0 ]; then
        running=$(docker inspect -f '{{.State.Running}}' "$id") || return 1
        [ "$running" = true ] || return 1
      fi
    fi
    sleep 0.05
  done
  [ -n "$ready_ns" ] || return 1
  started=$(docker inspect -f '{{.State.StartedAt}}' "$id") || return 1
  started_ns=$(date -d "$started" +%s%N) || return 1
  [ "$first_ns" -ge "$started_ns" ] || return 1
  awk -v id="$id" -v r="$((ready_ns - started_ns))" -v f="$((first_ns - started_ns))" -v n="$polls" \
    'BEGIN { printf "%s %.3f %.3f %d\n", id, r / 1e9, f / 1e9, n }'
}

# bench_start_ready_poller <compose project> <service> <timeout seconds> <out
# file> starts bench_wait_ready in the background with the calling shell as its
# parent, writing to <out file>, and sets bench_ready_poller to its pid.
#
# $BASHPID はここ (呼んだ shell の中) で展開して渡す。`cmd "$BASHPID" &` と書くと、bash は
# 先に fork して引数を子の側で展開するので、渡るのは子自身の pid になり、親が消えたかの
# 検査が働かない。結果は戻り値ではなく変数で返す ($(...) で受けると subshell になり、
# 親がその subshell になる)
bench_start_ready_poller() {
  local parent=$BASHPID
  bench_wait_ready "$1" "$2" "$3" "$parent" > "$4" &
  bench_ready_poller=$!
}

# bench_measure_idle <container id> <ready seconds> <first poll seconds>
# <polls> <idle seconds> waits idle seconds without load and prints
# startup.json for tools/benchcompare: what bench_wait_ready measured, the CPU
# time the container used while idle, and its memory at the end
# (memory.current, and the anon line of memory.stat) (#4452).
#
# memory.current はページキャッシュを含むので、プロセスが持つメモリ (anon) も並べる
bench_measure_idle() {
  local id=$1 ready=$2 first=$3 polls=$4 idle=$5 dir cpu0 cpu1 current anon
  dir=$(bench_cgroup_dir "$id") || return 1
  cpu0=$(awk '$1 == "usage_usec" { print $2 }' "$dir/cpu.stat") || return 1
  [ -n "$cpu0" ] || return 1
  sleep "$idle"
  cpu1=$(awk '$1 == "usage_usec" { print $2 }' "$dir/cpu.stat") || return 1
  current=$(cat "$dir/memory.current") || return 1
  anon=$(awk '$1 == "anon" { print $2 }' "$dir/memory.stat") || return 1
  [ -n "$cpu1" ] && [ -n "$current" ] && [ -n "$anon" ] || return 1
  printf '{"readySeconds": %s, "firstPollSeconds": %s, "readyPolls": %s, "idleSeconds": %s, "idleCpuUsec": %s, "idleMemoryBytes": %s, "idleAnonBytes": %s}\n' \
    "$ready" "$first" "$polls" "$idle" "$((cpu1 - cpu0))" "$current" "$anon"
}

# bench_blackhole_hits <blackhole URL> prints how many POSTs the blackhole
# receiver (--endpoints mixed, #4455) has taken.
#
# 受け口はホストへ出した port から読む。docker compose exec で中の wget を動かすと、その
# CPU が受け口の cgroup に数えられ、受け口が CPU の上限で止められる原因になる (smoke で、
# 0.2 秒ごとに読んだ回はすべて止められていた)
bench_blackhole_hits() {
  local out
  out=$(curl -fsS -m 2 "$1/stats" 2>/dev/null) || return 1
  [[ $out =~ \"hits\":([0-9]+) ]] || return 1
  printf '%s\n' "${BASH_REMATCH[1]}"
}

# bench_settle_deliveries <quiet seconds> <timeout seconds> <blackhole URL>
# waits until the blackhole's count has not moved for the quiet seconds, then
# resets it to 0 (#4455). It returns 1 when the count kept moving until the
# timeout (or could not be read), 2 when nothing had arrived, and 3 when the
# reset did not take.
#
# ウォームアップの投稿の配送が、計測の数に混ざらないようにする。ウォームアップで何件
# 送るかは k6 の結果を残さないので分からず、数が止まるまで待つ。1 件も届いていなければ、
# 連合の設定などの誤りで配送が起きていないので、計測に進まない
bench_settle_deliveries() {
  local quiet=$1 timeout=$2 url=$3 deadline last='' hits since
  deadline=$(($(date +%s) + timeout))
  since=$(date +%s)
  while [ "$(date +%s)" -lt "$deadline" ]; do
    hits=$(bench_blackhole_hits "$url") || return 1
    if [ "$hits" != "$last" ]; then
      last=$hits
      since=$(date +%s)
    elif [ $(($(date +%s) - since)) -ge "$quiet" ]; then
      [ "$hits" -gt 0 ] || return 2
      curl -fsS -m 2 -X POST "$url/reset" >/dev/null 2>&1 || return 3
      [ "$(bench_blackhole_hits "$url")" = 0 ] || return 3
      return 0
    fi
    sleep 0.5
  done
  return 1
}

# bench_wait_deliveries <expected> <timeout seconds> <start ns> <blackhole URL>
# polls the blackhole until it has taken the expected number of deliveries and
# prints "<seconds> <hits>": the seconds from <start ns> (Unix nanoseconds,
# when the load ended) to that point, with millisecond precision. When the
# timeout (counted from <start ns>) passes first it prints "- <hits>" (the
# deliveries did not drain) (#4455).
bench_wait_deliveries() {
  local expected=$1 timeout=$2 start=$3 url=$4 now hits
  while :; do
    hits=$(bench_blackhole_hits "$url") || return 1
    now=$(date +%s%N)
    if [ "$hits" -ge "$expected" ]; then
      awk -v d="$((now - start))" -v h="$hits" 'BEGIN { printf "%.3f %d\n", d / 1e9, h }'
      return 0
    fi
    if [ $(((now - start) / 1000000000)) -ge "$timeout" ]; then
      printf -- '- %s\n' "$hits"
      return 0
    fi
    sleep 0.2
  done
}

# bench_blackhole_nth <n> <blackhole URL> prints when the n-th POST since the
# last reset reached the blackhole, in Unix nanoseconds (#4455).
bench_blackhole_nth() {
  local out
  out=$(curl -fsS -m 2 "$2/nth?n=$1" 2>/dev/null) || return 1
  [[ $out =~ \"at\":([0-9]+) ]] || return 1
  printf '%s\n' "${BASH_REMATCH[1]}"
}

# bench_count_mixed_notes <compose command...> prints how many notes the k6
# mixed scenario has created ("bench mixed ..." in the text), counted in the
# database (#4455).
#
# k6 の成功の数では数えない。k6 が待ちきれずに失敗と数えた要求でも、サーバーの側では
# ノートができて配送が生まれることがある (smoke で、本家の回に 10 件あった)
bench_count_mixed_notes() {
  local n
  n=$("$@" exec -T postgres psql -U misskey -d misskey -qAt \
    -c "SELECT count(*) FROM note WHERE text LIKE 'bench mixed %'" 2>/dev/null) || return 1
  [[ $n =~ ^[0-9]+$ ]] || return 1
  printf '%s\n' "$n"
}

# bench_drain_json <k6 summary> <expected> <received> <arrived ns or -> <receiver
# "nr_periods nr_throttled" before> <after> prints drain.json for
# tools/benchcompare (#4455).
#
# 負荷の終わりは、投稿のシナリオの区間の終わり (k6 の bench_window_end_ms)。そこから最後の
# 配送が届くまでの秒数で、区間の中に届ききっていれば 0。届ききらなかった (arrived が -)
# ときは null。受け口の cgroup に cpu controller が無いと nr_* が無いので、0 と書くと
# 「止められなかった」と読めてしまう。そのときは null にする
bench_drain_json() {
  python3 -c '
import json, sys
summary, expected, received, arrived, before, after = sys.argv[1:]
end_ms = json.load(open(summary))["metrics"]["bench_window_end_ms{endpoint:mixed-notes-create}"]["value"]
seconds = None if arrived == "-" else max(0.0, (int(arrived) / 1e6 - end_ms) / 1000)
periods = throttled = None
if before and after:
    (p0, n0), (p1, n1) = (map(int, v.split()) for v in (before, after))
    periods, throttled = p1 - p0, n1 - n0
print(json.dumps({"expected": int(expected), "received": int(received), "drainSeconds": seconds,
                  "receiverPeriods": periods, "receiverThrottled": throttled}))
' "$@"
}

# bench_sample_memory <cgroup dir> <interval seconds> <out csv> records the
# cgroup's memory.current and the anon line of memory.stat every interval
# until it is terminated (SIGTERM), as "t_ms,memory_current,anon" (#4457).
#
# 長く流す回 (run.sh --soak) で、メモリが時間とともに増え続けるか (リークなど) を見る。
# sampler.sh の memory.peak は最大値しか残らず、減ったかどうかが分からないので、今の値を
# 別に取る。1 行も書けなければ (cgroup が読めない) 失敗で終わる
bench_sample_memory() {
  local dir=$1 interval=$2 out=$3 stop=0 current anon
  trap 'stop=1' TERM INT
  echo "t_ms,memory_current,anon" > "$out"
  while [ "$stop" -eq 0 ]; do
    current=$(cat "$dir/memory.current" 2>/dev/null) || current=''
    anon=$(awk '$1 == "anon" { print $2 }' "$dir/memory.stat" 2>/dev/null) || anon=''
    [ -n "$current" ] && [ -n "$anon" ] || return 1
    echo "$(date +%s%3N),$current,$anon" >> "$out"
    sleep "$interval" &
    wait $! || true
  done
}
