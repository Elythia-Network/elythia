-- #4339:連合の配送元のIPを、送ってきたサーバーごとに記録する。
--
-- ドメインを取り直してはサーバーを立て直す相手を、ドメインではなく送ってくるマシンで
-- 見分けるため。記録するのは、受信(inboxへのPOST)の署名をworkerが確かめた後の、
-- 署名した鍵のホストと、受け付けたときの送り元のIP(trustProxyに沿って求めたもの)。
-- 署名を確かめる前の値で記録すると、誰でも任意のホストの名前を名乗って、別のサーバーに
-- IPを結び付けられるため。
--
-- 受信のたびには書かない。署名方式の観測(#2393)と同じく、まとめて書く
-- (internal/core/instance/capability_buffer.go)。最後に見てから90日で、毎日の掃除が
-- 消す。1人で運営しているサーバーでは、IPが個人の自宅を指すことがあるため。
CREATE TABLE IF NOT EXISTS "federation_inbound_ip" (
    "host" varchar(128) NOT NULL,
    "ip" varchar(128) NOT NULL,
    "firstSeenAt" timestamp with time zone NOT NULL,
    "lastSeenAt" timestamp with time zone NOT NULL,
    "count" bigint NOT NULL DEFAULT 1,
    PRIMARY KEY ("host", "ip")
);

-- IPから、同じIPを使ったサーバーを引く(管理画面、#4340の止める前の確認)。
CREATE INDEX IF NOT EXISTS "IDX_federation_inbound_ip_ip" ON "federation_inbound_ip" ("ip");
-- 90日を過ぎた記録を消す毎日の掃除。
CREATE INDEX IF NOT EXISTS "IDX_federation_inbound_ip_lastSeenAt" ON "federation_inbound_ip" ("lastSeenAt");
