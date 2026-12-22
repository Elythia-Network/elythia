-- data loss: 連合先ごとの経路とaddress familyの設定 (instance."outboundRoute" / "outboundAddressFamily") は失われる。戻した後は、すべての連合先がサーバー全体の設定どおりに接続される。
ALTER TABLE "instance" DROP CONSTRAINT IF EXISTS "CHK_instance_outboundAddressFamily";
ALTER TABLE "instance" DROP CONSTRAINT IF EXISTS "CHK_instance_outboundRoute";
ALTER TABLE "instance" DROP COLUMN IF EXISTS "outboundAddressFamily";
ALTER TABLE "instance" DROP COLUMN IF EXISTS "outboundRoute";
