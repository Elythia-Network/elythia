-- --endpoints mixed (#4455) の seed の後に、run.sh が psql で流す。すべてのローカルの
-- 利用者に、blackhole (すべての POST に 204 を返す受け口) のリモートの利用者を
-- :followers 人ずつフォローさせ、投稿が配送のジョブを生むようにする。
--
-- 本家と Elythia は同じ DB の形 (Elythia は本家の DB の形を保つ) なので、同じ SQL を両側に
-- 流す。行の id は aidx の形 (16 文字の英小文字と数字) で、先頭 8 文字の時刻の部分を
-- 0 にする (aidx の起点の時刻。未来の時刻にすると、id から作成日時を読む処理で負の
-- 経過時間になる)。
-- 同じ seed の DB に 2 回流すと一意制約で落ちる (run.sh は回ごとに down -v から始める)。

-- Elythia は新しいサーバーの連合を 'none' で始めるので、配送のジョブを作らない。本家は
-- 'all' で始まるが、両側で揃える (tests/bench/queue の seed と同じ)
UPDATE meta SET federation = 'all';

-- 本家は初めての相手への配送が同時に走ると instance の行の作成が競合し、一意制約の
-- 違反で失敗して約 60 秒後の再試行に回る (docs/queue-bench.md)。先に登録しておく
INSERT INTO instance (id, host, "firstRetrievedAt")
VALUES ('00000000bhinst00', 'blackhole', now());

-- 受け口の inbox は利用者ごとに分ける。同じ sharedInbox だと 1 つのノートの配送が
-- 1 件にまとまり、フォロワーの数だけ配送のジョブが生まれない
INSERT INTO "user" (id, username, "usernameLower", host, uri, inbox, "sharedInbox")
SELECT '00000000bu' || lpad(g::text, 6, '0'),
       'black' || g,
       'black' || g,
       'blackhole',
       'http://blackhole/users/' || g,
       'http://blackhole/inbox/' || g,
       'http://blackhole/inbox/' || g
FROM generate_series(1, :followers) AS g;

INSERT INTO following (id, "followerId", "followeeId", "followerHost", "followeeHost",
                       "followerInbox", "followeeInbox", "followerSharedInbox", "followeeSharedInbox")
SELECT '00000000bf' || lpad(row_number() OVER (ORDER BY r.id, l.id)::text, 6, '0'),
       r.id, l.id, 'blackhole', NULL, r.inbox, NULL, r."sharedInbox", NULL
FROM "user" AS r
CROSS JOIN "user" AS l
-- フォローさせるのは seed の利用者 (benchadmin と benchuserN) だけ。両側で数を揃える
-- (instance.actor などのシステムの利用者は、本家と Elythia で同じとは限らない)
WHERE r.host = 'blackhole' AND l.host IS NULL AND l.username LIKE 'bench%';

-- 入った行の数を返す (run.sh が期待した数と照らす)
SELECT count(*) FROM following WHERE "followerHost" = 'blackhole';
