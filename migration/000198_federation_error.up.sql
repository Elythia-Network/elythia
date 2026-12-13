-- #4419:連合の失敗(受信・送信・鍵の取得)を、相手ごとに後から追えるように残す。
--
-- 今はコンテナのログの警告にしか残らず、本番へ反映するたびに消える。失敗だけを残し、
-- 本文とIPは残さない。404・410(相手が消えた)、送信の429、ブロックや配信停止による
-- 送信の見送りは記録しない(internal/core/federrlog)。
--
-- 受信のたびには書かない。同じ(向き, ホスト, actor, こちらの利用者, 理由, verified)の失敗を
-- 1分ごとに1行にまとめ、件数を数えて書く(federrlog.Buffer)。相手が落ちていても
-- 表が膨らまないようにするため。7日より古い行は毎日の掃除が消す。
--
-- 署名を確かめる前の受信の失敗(署名が壊れているなど)の"host"と"actorUri"は、
-- keyIdから読んだ相手の申告で、確かめた値ではない。"verified"がfalseの行がそれで、
-- 誰でも任意の相手を名乗って書かせられる(その相手が失敗したことを意味しない)。
CREATE TABLE IF NOT EXISTS "federation_error" (
    "id" varchar(32) NOT NULL,
    -- 1分の窓の中で初めて起きた時刻。"id"はこの時刻から作る。
    "createdAt" timestamp with time zone NOT NULL,
    "lastSeenAt" timestamp with time zone NOT NULL,
    "count" bigint NOT NULL DEFAULT 1,
    -- 'inbound' / 'outbound' / 'key_fetch'
    "direction" varchar(16) NOT NULL,
    "host" varchar(128) NOT NULL,
    "actorUri" varchar(512),
    -- こちらの利用者(送信の署名者、受信の宛先の個人のinbox)。利用者を消しても
    -- 行は残す(FKを張らない)。7日で消えるため。
    "localUserId" varchar(32),
    "activityType" varchar(64),
    "activityId" varchar(512),
    "reason" varchar(64) NOT NULL,
    "httpStatus" integer,
    "message" varchar(256) NOT NULL DEFAULT '',
    -- 相手(host / actorUri)を確かめた値で残したか。確かめた署名、こちらが送った
    -- 配送、こちらが取りに行った鍵の行だけが true。受信の activityType / activityId は
    -- どちらでも相手が送った本文から読んだ値。
    "verified" boolean NOT NULL DEFAULT false,
    CONSTRAINT "PK_federation_error" PRIMARY KEY ("id")
);

-- 毎日の掃除(7日より古い行を消す)。
CREATE INDEX IF NOT EXISTS "IDX_federation_error_createdAt" ON "federation_error" ("createdAt");
-- 管理APIの絞り込み。どれも新しい順(idの降順)に読む。idは"createdAt"から作るので、
-- idの順は時刻の順になる(本家と同じくページ送りはidで行う)。絞り込まない一覧は主キーで読む。
CREATE INDEX IF NOT EXISTS "IDX_federation_error_host_id" ON "federation_error" ("host", "id");
CREATE INDEX IF NOT EXISTS "IDX_federation_error_actorUri_id" ON "federation_error" ("actorUri", "id");
CREATE INDEX IF NOT EXISTS "IDX_federation_error_localUserId_id" ON "federation_error" ("localUserId", "id");
-- 理由だけで絞る一覧 (#4420 の画面で、理由を選んで見る形を想定)。理由は26種類あり、
-- 珍しい理由を主キーの順に探すと表を長く読むため。向き (3種類) だけで絞る形は、
-- どの向きも行の多くを占めるので、主キーの順に読んで足りる。
CREATE INDEX IF NOT EXISTS "IDX_federation_error_reason_id" ON "federation_error" ("reason", "id");
