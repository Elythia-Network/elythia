-- data loss: 受信を止めるIPの一覧 (meta."inboundBlockedIps") は失われる。
ALTER TABLE "meta" DROP COLUMN IF EXISTS "inboundBlockedIps";
