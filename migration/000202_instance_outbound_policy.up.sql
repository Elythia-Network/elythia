-- #4510: 連合先のサーバーごとの、外向きの接続の経路とaddress family (Elythia独自、親 #3482)。
--
-- 既定はどちらも 'default' (サーバー全体の設定どおり)。列を足すだけで、TSが書いた値には
-- 触れない。TSは知らない列を読まない。
--   outboundRoute:         default / direct (proxyも中継も使わない) / proxy (中継を使わない) / relay (中継を先に)
--   outboundAddressFamily: default / ipv4 / ipv6 / prefer-ipv4 / prefer-ipv6
ALTER TABLE "instance"
    ADD COLUMN IF NOT EXISTS "outboundRoute" varchar(16) NOT NULL DEFAULT 'default',
    ADD COLUMN IF NOT EXISTS "outboundAddressFamily" varchar(16) NOT NULL DEFAULT 'default';

-- 列に入れてよい値を検査する。流し直しても失敗しないよう、落としてから足す。
-- 足したばかりの列は全行が 'default' なので通る。
ALTER TABLE "instance" DROP CONSTRAINT IF EXISTS "CHK_instance_outboundRoute";
ALTER TABLE "instance" ADD CONSTRAINT "CHK_instance_outboundRoute"
    CHECK ("outboundRoute" IN ('default', 'direct', 'proxy', 'relay'));

ALTER TABLE "instance" DROP CONSTRAINT IF EXISTS "CHK_instance_outboundAddressFamily";
ALTER TABLE "instance" ADD CONSTRAINT "CHK_instance_outboundAddressFamily"
    CHECK ("outboundAddressFamily" IN ('default', 'ipv4', 'ipv6', 'prefer-ipv4', 'prefer-ipv6'));
