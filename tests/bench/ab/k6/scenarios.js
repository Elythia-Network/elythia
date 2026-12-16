// base / head の比較 (#3544) で流す k6 のシナリオ。
//
// tests/bench/http と同じ 7 つのエンドポイント (ENDPOINT_SET=core、既定) か、それ以外の
// よく通る 5 つのエンドポイント (ENDPOINT_SET=extra、#4014) か、重い処理の 4 つ
// (ENDPOINT_SET=heavy、#4454) を、1 つずつ順に流す。結果は tools/benchcompare が読む。
// extra と heavy は週 1 回の bench-upstream の時間を延ばさないよう、別の実行に分けてある
// (run.sh --endpoints extra / heavy)。
//
// stream (#4456) は、ストリーミングの接続を STREAM_CONNECTIONS 本張ってローカルタイムラインを
// 購読し、別のシナリオから投稿する。投稿のイベントが購読者に届くまでの遅延 (サーバーが
// 付けた createdAt から受けた時刻まで) と、届かなかったイベントの数を測る。
//
// mixed (#4455) だけは、読み取りと投稿の 4 つを同じ区間に同時に流す。実際のサーバーでは
// 読み取り・投稿・投稿から生まれる配送のジョブが同時に走るので、読み取りの遅延が書き込みと
// キューに引きずられるかを見る (配送の受け口とリモートのフォロワーは run.sh が用意する)。
//
// 負荷は constant-arrival-rate (open-loop) で、エンドポイントごとの率 (lib/config.js の
// arrivalRates) で送る (#3656)。応答が遅れても送る間隔は変わらないので、両側で同じ件数を
// 同じ間隔で送り、その件数を捌く時間を比べる。VU が足りずに送れなかった分は k6 が
// dropped_iterations に数え、benchcompare はそのエンドポイントを比較不能にする。
//
// **エンドポイントごとに、benchcompare が要求する 8 つの sub-metric すべてに
// threshold を置く。** k6 の --summary-export は threshold の付いた sub-metric しか
// 出さない。1 つでも欠けると benchcompare はその回を読めないとして exit 1 で止まる
// (失敗率を 0 と読んで比較を続けると、失敗の差で速く見える側を見逃すため)。
// threshold はどれも必ず通る形にして、k6 自身は止めない。dropped_iterations には
// シナリオの tags (endpoint) が付かないので、scenario タグ (シナリオ名 = エンドポイント名)
// で絞る。
//
// SHORT=1 のときは、同じエンドポイントを同じ率で 5 秒ずつ流す。ウォームアップ (結果は
// 捨てる) と、run.sh --smoke (手順が通るかだけを見る) で使う。
//
// WARMUP=1 はウォームアップの実行で付ける。reactions-create が計測の実行と同じ
// (利用者, ノート) の組を使わないよう、使うノートの範囲を分けるため。
//
// START_DELAY (秒) は、最初のシナリオを始めるまでの待ち。run.sh は k6 を起動してから
// そのコンテナを資源の記録 (sampler) に加えるので、その間に負荷をかけ始めないよう待たせる。
//
// 各エンドポイントの区間 (予定の開始と終了、Unix ミリ秒) を gauge
// (bench_window_start_ms / bench_window_end_ms) に書く。benchcompare は、この区間で k6 の
// コンテナが CPU の上限で止められた割合を出し、k6 が律速になったエンドポイントを比較不能に
// する (#3656)。
import exec from "k6/execution";
// k6 0.55 には k6/websockets が無い (unknown module)。k6 を上げたら移す
import { WebSocket } from "k6/experimental/websockets";
import { clearTimeout, setTimeout } from "k6/timers";
import encoding from "k6/encoding";
import { check, sleep } from "k6";
import { SharedArray } from "k6/data";
import { Counter, Gauge, Trend } from "k6/metrics";
import { MisskeyClient } from "../lib/client.js";
import { arrivalRates, ARRIVAL_DURATION, SCENARIO_DURATION } from "../lib/config.js";

const SHORT = __ENV.SHORT === "1";
const WARMUP = __ENV.WARMUP === "1";
const ENDPOINT_SET = __ENV.ENDPOINT_SET || "core";
const SHORT_DURATION = 5;
const START_DELAY = Number(__ENV.START_DELAY || 0);

const client = new MisskeyClient(__ENV.TARGET_URL);
// 既定の 60 秒だと、詰まった回が 1 分ずつ伸びる。10 秒で打ち切って timeout として数える
client.params.timeout = "10s";

const rateLimited = new Counter("bench_rate_limited");
const timeouts = new Counter("bench_timeouts");
const windowStart = new Gauge("bench_window_start_ms");
const windowEnd = new Gauge("bench_window_end_ms");
// stream の購読者のイベント (#4456)。tools/benchcompare は bench_event_latency を持つ
// エンドポイントを、HTTP の指標の代わりにこの 3 つで読む
const eventLatency = new Trend("bench_event_latency", true);
const events = new Counter("bench_events");
const eventErrors = new Counter("bench_event_errors");
// 購読者が受けるはずのイベントの数は、source のシナリオの成功した要求 1 件につき、この値
// (接続の数) だけ (#4456)。tools/benchcompare がこれで届かなかったイベントを数える
const eventFanout = new Gauge("bench_event_fanout");

const seed = new SharedArray("seed", function () {
  return [JSON.parse(open("/seed/seed-data.json"))];
});
// SharedArray は添字で読むたびに要素を JSON.parse し直す。要素は seed 全体 (約 63KB、
// 1 回約 4ms) なので、iteration ごとに seed[0] を読むと k6 (CPU 0.75) がそれだけで
// 飽和し、毎秒約 160 件で頭打ちになっていた (#3656)。使う値は VU の初期化で 1 回だけ
// 取り出し、iteration の中では SharedArray に触れない
const seedData = seed[0];
const tokens = seedData.tokens;
const username = seedData.username;
const userIds = seedData.userIds;
const noteIds = seedData.noteIds;
const noteOwners = seedData.noteOwners;
const reaction = seedData.reaction;
// heavy の seed だけが書く (絵文字・ハッシュタグ・検索語・写真のファイル名、#4454)
const heavy = seedData.heavy;

// 認証の要るエンドポイントは、iteration ごとに利用者を順に替える。VU ごとに
// 固定すると、notes/create の利用者ごとの上限 (1 時間に 300) に数人だけが当たり、
// prod-like で 429 を測ることになる。
//
// 50 人に均すと、上限は 50 × 300 = 15000 件。seed は制限を外して流すので数に入らず、
// 使うのはウォームアップと計測だけになる (到着率で 1050 件、lib/config.js)。上限に当たると、
// 429 の率の差で benchcompare が「比較不能」にするので、黙って誤った判定にはならない
function token() {
  return tokens[exec.scenario.iterationInTest % tokens.length];
}

const endpointSets = {
  core: [
    { name: "ping", exec: "ping" },
    { name: "meta", exec: "meta" },
    { name: "local-timeline", exec: "localTimeline" },
    { name: "users-show", exec: "usersShow" },
    { name: "i", exec: "i" },
    { name: "notes-create", exec: "notesCreate" },
    { name: "home-timeline", exec: "homeTimeline" },
  ],
  extra: [
    { name: "notifications", exec: "notifications" },
    { name: "notes-show", exec: "notesShow" },
    { name: "users-notes", exec: "usersNotes" },
    { name: "reactions-create", exec: "reactionsCreate" },
    { name: "drive-files-create", exec: "driveFilesCreate" },
  ],
  // photo-upload は最後に置く。写真の処理は 1 件で 1 秒前後かかり、詰まると区間の終わりにも
  // 処理が残る。本家は要求が切られても処理を続け、Elythia はやめるので、次の区間に流れ込む
  // CPU が両側で違ってしまう
  heavy: [
    { name: "emoji-reaction", exec: "emojiReaction" },
    { name: "notes-search", exec: "notesSearch" },
    { name: "hashtag-timeline", exec: "hashtagTimeline" },
    { name: "photo-upload", exec: "photoUpload" },
  ],
  // 名前は core と分ける (lib/config.js の率が違い、結果の表で見分けるため)
  mixed: [
    { name: "mixed-local-timeline", exec: "mixedLocalTimeline" },
    { name: "mixed-home-timeline", exec: "mixedHomeTimeline" },
    { name: "mixed-i", exec: "mixedI" },
    { name: "mixed-notes-create", exec: "mixedNotesCreate" },
  ],
  // 購読 (subscribe) のシナリオは到着率ではなく、接続の数だけ VU を張りっぱなしにする
  stream: [
    { name: "stream-local-timeline", exec: "streamSubscribe", subscribe: true },
    { name: "stream-notes-create", exec: "streamNotesCreate" },
  ],
};
// stream の接続の数。購読の VU 1 つが 1 本の接続を持つ
const STREAM_CONNECTIONS = 100;
// 購読は投稿より STREAM_MARGIN 秒早く始めて遅く終える。投稿の前に接続と購読が揃っていれば、
// どの購読者もすべての投稿を受けるはずなので、受けた数と「投稿の成功の数 × 接続の数」の差を
// 届かなかったイベントと数えられる (揃うのが投稿に間に合わなかった分も、そこに入る)
const STREAM_MARGIN = SHORT ? 2 : 5;
// 購読の終わり側には、さらに STREAM_TAIL 秒を足す。投稿の最後の応答は区間の終わりから
// gracefulStop (1 秒) まで返りうるので、そのイベントが届くまでの余裕を残す (購読者は区間の
// 終わりの 0.5 秒前に閉じる)
const STREAM_TAIL = 1.5;
// mixed と stream は全部のシナリオを同じ時刻から始める
const CONCURRENT = ENDPOINT_SET === "mixed" || ENDPOINT_SET === "stream";
// ウォームアップの直後に計測を始めるので、ウォームアップでは photo-upload を先頭に回す。
// 最後のままだと、切られた写真の処理 (本家は続ける) が計測の最初の区間に流れ込む。先頭に
// 置けば、残りはウォームアップの次の区間に入り、捨てられる。リアクションの組はウォーム
// アップと計測で範囲を分けているので、並びを変えても重ならない
const endpoints = (() => {
  const set = endpointSets[ENDPOINT_SET];
  if (!set || !(WARMUP && ENDPOINT_SET === "heavy")) return set;
  return [...set.filter((e) => e.name === "photo-upload"), ...set.filter((e) => e.name !== "photo-upload")];
})();
if (!endpoints) throw new Error(`unknown ENDPOINT_SET: ${ENDPOINT_SET}`);
// リアクションのシナリオ (extra の reactions-create、heavy の emoji-reaction) が使う
const reacts = ENDPOINT_SET === "extra" || ENDPOINT_SET === "heavy";
if (ENDPOINT_SET === "heavy" && !(heavy && heavy.emojiReaction && heavy.hashtag && heavy.searchQuery && heavy.photo)) {
  // seed が heavy の準備をしていない (SEED_HEAVY を渡していない) と、絵文字やハッシュタグが
  // 無いまま 4xx か空の応答を測ることになる
  throw new Error("seed-data.json has no heavy section (run the seed with SEED_HEAVY=1)");
}
if (reacts && !(Array.isArray(noteOwners) && noteOwners.length === noteIds.length)) {
  // 持ち主が分からないと、自分のノートへのリアクションを避けられない。自分のノートへの
  // リアクションは、本家でも Elythia でも通知を作らない (本家は注目のランキングの更新も
  // 飛ばす) ので、測りたい処理を通らない
  throw new Error("seed-data.json has no noteOwners matching noteIds");
}

// 1 つのシナリオの長さ (秒)。区間の gauge にも使う
// run.sh --soak (#4457) は、mixed の組の計測の区間を SOAK_SECONDS 秒に伸ばす (ウォームアップ
// には渡さない)
const SOAK_SECONDS = Number(__ENV.SOAK_SECONDS || 0);
if (SOAK_SECONDS > 0 && ENDPOINT_SET !== "mixed") throw new Error("SOAK_SECONDS needs ENDPOINT_SET=mixed");
const duration = SOAK_SECONDS > 0 ? SOAK_SECONDS : SHORT ? SHORT_DURATION : ARRIVAL_DURATION;
// VU は最初に maxVUs まで作っておく。k6 は送る時刻に空いた VU が無いと、その iteration を
// dropped_iterations に数えて落としてから VU を足す (毎秒 100 件、1 件 0.5 秒で 50 VU が要る
// ところを preAllocatedVUs 10 で流すと、5 秒で 41 件落ちた。100 にすると 0 件)。途中で VU を
// 足すと、その初期化 (スクリプトの評価と seed の取り出し) の CPU も計測の区間に入る。
// VU はシナリオの間で使い回すので、作るのは初期化のときの 100 個だけ。100 個が全部応答を
// 待っているほど遅いときは、送れなかった分が dropped_iterations に数えられる
//
// heavy は 30 にする。写真 (約 2.5MB) は VU ごとに init で読み込む (open は VU の間で共有
// されない) ので、100 個では k6 のメモリの上限 (512M) に近づく。heavy の率は低く、30 個で
// 足りる (足りなければ dropped_iterations に出る)
//
// mixed はシナリオが同時に走り、VU はシナリオごとに作られるので、1 つあたり 50 にする
// (4 つで 200 個)
const PRE_ALLOCATED_VUS = ENDPOINT_SET === "heavy" ? 30 : CONCURRENT ? 50 : 100;
const MAX_VUS = PRE_ALLOCATED_VUS;

const scenarios = {};
const thresholds = {};
endpoints.forEach((e, idx) => {
  if (e.subscribe) {
    scenarios[e.name] = {
      executor: "constant-vus",
      vus: STREAM_CONNECTIONS,
      duration: `${duration + 2 * STREAM_MARGIN + STREAM_TAIL}s`,
      gracefulStop: "1s",
      exec: e.exec,
      tags: { endpoint: e.name },
      startTime: `${START_DELAY}s`,
    };
    thresholds[`bench_event_latency{endpoint:${e.name}}`] = ["p(95)>=0"];
    thresholds[`bench_events{endpoint:${e.name}}`] = ["count>=0"];
    thresholds[`bench_event_errors{endpoint:${e.name}}`] = ["count>=0"];
    thresholds[`bench_event_fanout{endpoint:${e.name},source:stream-notes-create}`] = ["value>=0"];
    thresholds[`bench_window_start_ms{endpoint:${e.name}}`] = ["value>=0"];
    thresholds[`bench_window_end_ms{endpoint:${e.name}}`] = ["value>=0"];
    return;
  }
  const rate = arrivalRates[e.name];
  if (!(rate > 0)) throw new Error(`no arrival rate for ${e.name} in lib/config.js`);
  scenarios[e.name] = {
    executor: "constant-arrival-rate",
    rate,
    timeUnit: "1s",
    duration: `${duration}s`,
    preAllocatedVUs: PRE_ALLOCATED_VUS,
    maxVUs: MAX_VUS,
    // 次のシナリオまでの 1 秒の間に終わらせ、区間を重ねない
    gracefulStop: "1s",
    exec: e.exec,
    tags: { endpoint: e.name },
    startTime: `${START_DELAY + (ENDPOINT_SET === "stream" ? STREAM_MARGIN : 0) + (CONCURRENT ? 0 : idx) * (SHORT ? SHORT_DURATION + 1 : SCENARIO_DURATION)}s`,
  };
  thresholds[`dropped_iterations{scenario:${e.name}}`] = ["count>=0"];
  thresholds[`http_req_duration{endpoint:${e.name},expected_response:true}`] = ["p(95)>=0"];
  thresholds[`http_reqs{endpoint:${e.name}}`] = ["count>=0"];
  thresholds[`http_req_failed{endpoint:${e.name}}`] = ["rate>=0"];
  thresholds[`bench_rate_limited{endpoint:${e.name}}`] = ["count>=0"];
  thresholds[`bench_timeouts{endpoint:${e.name}}`] = ["count>=0"];
  thresholds[`bench_window_start_ms{endpoint:${e.name}}`] = ["value>=0"];
  thresholds[`bench_window_end_ms{endpoint:${e.name}}`] = ["value>=0"];
});

export const options = {
  scenarios,
  thresholds,
  summaryTrendStats: ["med", "p(95)", "p(99)"],
};

function record(endpoint, res) {
  // 区間はシナリオごとに決まった値なので、VU ごとに最初の iteration でだけ書く
  if (exec.vu.iterationInScenario === 0) {
    const start = exec.scenario.startTime;
    windowStart.add(start, { endpoint });
    windowEnd.add(start + duration * 1000, { endpoint });
  }
  if (res.status === 429) rateLimited.add(1, { endpoint });
  // 1050 は k6 の request timeout
  if (res.error_code === 1050) timeouts.add(1, { endpoint });
  // notes/reactions/create は 204 を返す
  check(res, { [`${endpoint} 2xx`]: (r) => r.status >= 200 && r.status < 300 });
}

export function ping() {
  record("ping", client.ping());
}

export function meta() {
  record("meta", client.meta());
}

export function localTimeline() {
  record("local-timeline", client.localTimeline(20));
}

export function usersShow() {
  record("users-show", client.usersShow(username));
}

export function i() {
  record("i", client.i(token()));
}

export function notesCreate() {
  const text = `bench ${exec.scenario.iterationInTest}-${__VU}-${__ITER}`;
  record("notes-create", client.createNote(text, token()));
}

export function homeTimeline() {
  record("home-timeline", client.homeTimeline(token(), 20));
}

// stream の購読者 (#4456)。1 つの iteration で 1 本の接続を開き、購読の区間の終わりまで
// 張ったまま、投稿のイベントの遅延と数を記録する。
//
// 届かなかったイベントは、ここでは数えない。tools/benchcompare が「投稿のシナリオの成功の数
// × 接続の数」(bench_event_fanout) と受けた数の差で数える。購読者が自分で通し番号の抜けを
// 数えると、途中で切れた接続のその後や、1 件も受けないまま終わった接続を見落とし、投稿の
// 失敗 1 件が接続の数だけの抜けにもなるため
export function streamSubscribe() {
  const endpoint = "stream-local-timeline";
  const start = exec.scenario.startTime;
  const end = start + (duration + 2 * STREAM_MARGIN + STREAM_TAIL) * 1000;
  if (exec.vu.iterationInScenario === 0) {
    // k6 が止められた割合を見る区間は、イベントが届く投稿の区間 (前後の余裕と接続を張る間を
    // 含めると、薄まって見える)
    windowStart.add(start + STREAM_MARGIN * 1000, { endpoint });
    windowEnd.add(start + (STREAM_MARGIN + duration) * 1000, { endpoint });
    eventFanout.add(STREAM_CONNECTIONS, { endpoint, source: "stream-notes-create" });
  } else {
    // つなぎ直す前に待つ。接続が続けて断られたときに、休まずに張り直し続けない
    sleep(1);
  }
  // 区間の残りが短ければ接続しない (constant-vus は残り時間があると次の iteration を始める)
  if (end - 500 - Date.now() < 1000) return;
  let closedByUs = false;
  let timer = null;
  const ws = new WebSocket(`${__ENV.TARGET_URL.replace(/^http/, "ws")}/streaming?i=${tokens[(__VU - 1) % tokens.length]}`);
  ws.addEventListener("open", () => {
    ws.send(JSON.stringify({ type: "connect", body: { channel: "localTimeline", id: "1", params: {} } }));
    // 残りは開いた後に測り直す (接続を張るのにかかった時間を引く)
    timer = setTimeout(() => {
      closedByUs = true;
      ws.close();
    }, Math.max(0, end - 500 - Date.now()));
  });
  ws.addEventListener("message", (msg) => {
    // 受けた時刻は、読む前に取る
    const received = Date.now();
    // イベントは毎秒 (投稿の数 × 接続の数) 件届き、1 件が数 KB ある。JSON.parse で丸ごと読むと
    // k6 (CPU 0.75) が CPU の上限で止められ、遅延に k6 の待ちが乗る (smoke で区切りの 22〜31%)。
    // 本文と、最初の createdAt (ノートの JSON の 2 番目の項目で、投稿者の情報より前) だけを
    // 取り出す
    if (!/"text":"bench stream \d+"/.test(msg.data)) return;
    const created = /"createdAt":"([^"]+)"/.exec(msg.data);
    if (!created) return;
    eventLatency.add(received - Date.parse(created[1]), { endpoint });
    events.add(1, { endpoint });
  });
  ws.addEventListener("close", () => {
    // こちらが閉じる前に切れた (つなげなかったときも含む) ら、接続の失敗として数え、タイマーを
    // 外して iteration を終える。残り時間があれば、constant-vus が次の iteration でつなぎ直す。
    // error の後には必ず close が来るので、error では数えない (二重に数えない)
    if (closedByUs) return;
    eventErrors.add(1, { endpoint });
    if (timer !== null) clearTimeout(timer);
  });
}

export function streamNotesCreate() {
  // 本文に通し番号を入れ、ほかの組の投稿 (bench mixed など) と見分ける
  record("stream-notes-create", client.createNote(`bench stream ${exec.scenario.iterationInTest}`, token()));
}

export function mixedLocalTimeline() {
  record("mixed-local-timeline", client.localTimeline(20));
}

export function mixedHomeTimeline() {
  record("mixed-home-timeline", client.homeTimeline(token(), 20));
}

export function mixedI() {
  record("mixed-i", client.i(token()));
}

export function mixedNotesCreate() {
  const text = `bench mixed ${exec.scenario.iterationInTest}-${__VU}-${__ITER}`;
  record("mixed-notes-create", client.createNote(text, token()));
}

export function notifications() {
  record("notifications", client.notifications(token(), 20));
}

// ノートと利用者は iteration ごとに順に替える。同じものだけを引くと、DB のキャッシュに
// 載った 1 件を測ることになる
export function notesShow() {
  const id = noteIds[exec.scenario.iterationInTest % noteIds.length];
  record("notes-show", client.notesShow(id, token()));
}

// 対象の利用者は、要求する利用者 (token()) の次の人にする。同じ人だと、本家の
// users/notes の自分を見るときの経路 (isSelf) だけを測ることになる
export function usersNotes() {
  const i = exec.scenario.iterationInTest;
  record("users-notes", client.usersNotes(userIds[(i + 1) % userIds.length], token(), 20));
}

// 同じ利用者は同じノートに 2 回リアクションできない。small のデータでは、seed は noteIds の
// 奇数の位置のノートにしか付けない (seed.py)。medium のデータでは、noteIds は k6 の利用者
// (同時に開いている 150 人) のノートで、その人たちからのリアクションは作っていない
// (tests/bench/data/gen.py)。どちらでも、偶数の位置のノートを持ち主ごとに並べて
// 使えば組が重ならない。p 番目に使うノートは、持ち主 p % 人数 の slot 番目 (slot = floor(p / 人数)) で、
// 持ち主を順に替えて 1 人に通知と同じ行の更新が集まらないようにする。1 つのノートに
// 持ち主以外の全員が 1 回ずつ付けたら次のノートへ進む。
//
// ウォームアップは slot 0 から、計測は slot の半分の位置から使うので、両者の組は
// 重ならない。small の 50 人 × 50 ノート (偶数の位置は 1 人 25 個) では、ウォームアップが
// 100 件 ÷ 49 で 3 個 (slot 0)、計測が毎秒 20 件・30 秒の 600 件 ÷ 49 で 13 個 (slot 12)。
// --smoke の 10 人 × 10 ノート (1 人 5 個) では、どちらも 5 秒の 100 件 ÷ 9 で 12 個で、
// ウォームアップが slot 0〜1、計測が slot 2〜3。medium の 150 人 × 20 ノート (1 人 10 個) では、
// ウォームアップが 100 件 ÷ 149 で 1 個 (slot 0)、計測が 600 件 ÷ 149 で 5 個 (slot 5)
const reactionNotes = (() => {
  if (!reacts) return [];
  const byOwner = tokens.map(() => []);
  for (let k = 0; k < noteIds.length; k += 2) byOwner[noteOwners[k]].push(k);
  return byOwner;
})();
const reactionSlots = Math.min(...reactionNotes.map((n) => n.length));
const reactionStart = WARMUP ? 0 : Math.floor(reactionSlots / 2) * tokens.length;
const reactionEnd = WARMUP ? Math.floor(reactionSlots / 2) * tokens.length : reactionSlots * tokens.length;

function reactionPair(endpoint, iteration) {
  const others = tokens.length - 1;
  const p = reactionStart + Math.floor(iteration / others);
  if (p >= reactionEnd) {
    // 例外で iteration を落とすだけでは、要求の数が減るだけで benchcompare が気付かない。
    // k6 ごと止めて、その回を失敗にする (run.sh が「k6 exited with」として残す)
    exec.test.abort(`${endpoint} ran out of notes at iteration ${iteration}`);
  }
  const owner = p % tokens.length;
  const note = reactionNotes[owner][Math.floor(p / tokens.length)];
  const user = (owner + 1 + (iteration % others)) % tokens.length;
  return { noteId: noteIds[note], token: tokens[user] };
}

export function reactionsCreate() {
  const p = reactionPair("reactions-create", exec.scenario.iterationInTest);
  record("reactions-create", client.createReaction(p.noteId, reaction, p.token));
}

// カスタム絵文字のリアクション (#4454)。組の選び方は reactions-create と同じ。heavy の
// seed はリアクションを付けないので、偶数の位置のノートはまだ誰も付けていない
export function emojiReaction() {
  const p = reactionPair("emoji-reaction", exec.scenario.iterationInTest);
  record("emoji-reaction", client.createReaction(p.noteId, heavy.emojiReaction, p.token));
}

// 検索とハッシュタグのタイムラインは、空の結果でも 200 を返す。seed の不備や方針の
// 書き漏れで空になると、組み立てを通らないぶん速く見えるので、k6 ごと止めてその回を
// 失敗にする (run.sh が「k6 exited with」として残す)
//
// Elythia (Go の JSON encoder) は末尾に改行を付けるので、前後の空白を除いて比べる
function requireNonEmpty(endpoint, res) {
  if (res.status === 200 && typeof res.body === "string" && res.body.trim() === "[]") {
    exec.test.abort(`${endpoint} returned no notes`);
  }
  return res;
}

export function notesSearch() {
  record("notes-search", requireNonEmpty("notes-search", client.searchNotes(heavy.searchQuery, token(), 20)));
}

export function hashtagTimeline() {
  record("hashtag-timeline", requireNonEmpty("hashtag-timeline", client.notesByTag(heavy.hashtag, token(), 20)));
}

// 1x1 の PNG。本家も Elythia も、公式の frontend と同じく force=true で上げるので、
// 同じ内容でも毎回保存する (client.js の uploadFile)
const png = encoding.b64decode(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HBgTAAAAC0lEQVR42mNk+M8AAAMCAQDJQ2ozAAAAAElFTkSuQmCC",
);

// heavy の写真 (#4454)。init で読むので VU ごとに 1 つ持つ (上の PRE_ALLOCATED_VUS)
const photo = ENDPOINT_SET === "heavy" ? open(`/seed/${heavy.photo}`, "b") : null;

// 写真の処理 (blurhash・サムネイル・縮小版) は、どちらも読めない画像や途中で切られた要求では
// 飛ばして 200 を返しうる。軽い処理だけで返った応答は速く見えるので、blurhash と幅を見て、
// 写真として処理されていなければ k6 ごと止める (1 件/秒なので応答を読む負担は小さい)
export function photoUpload() {
  const name = `bench-photo-${exec.scenario.iterationInTest}.jpg`;
  const res = client.uploadFile(name, photo, "image/jpeg", token());
  if (res.status === 200) {
    let file;
    try {
      file = res.json();
    } catch (e) {
      // 200 で JSON でない応答は、例外で iteration が落ちるだけで、どこにも数えられない
      exec.test.abort(`photo-upload returned a body that is not JSON: ${String(res.body).slice(0, 200)}`);
    }
    if (!file || !file.blurhash || !file.properties || file.properties.width !== 3000) {
      exec.test.abort(`photo-upload was not processed as a photo: ${res.body.slice(0, 200)}`);
    }
  }
  record("photo-upload", res);
}

export function driveFilesCreate() {
  const name = `bench-${exec.scenario.iterationInTest}.png`;
  record("drive-files-create", client.uploadFile(name, png, "image/png", token()));
}
