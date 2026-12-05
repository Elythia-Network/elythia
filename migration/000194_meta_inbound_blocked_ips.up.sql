-- #4340:受信を止めるIPの一覧 (Elythia独自)。
--
-- 1つのアドレスかCIDRの範囲を、正規の形で並べる (admin/update-metaが正規化する)。受信の
-- 入口で、本文を読む前に送り元のIPを照合し、当たれば403を返す。列を足すだけで、TSが書いた
-- 値には触れない。TSは知らない列を読まないので、TSへ戻しても無視される (TSでは止まらない)。
ALTER TABLE "meta" ADD COLUMN IF NOT EXISTS "inboundBlockedIps" varchar(64)[] NOT NULL DEFAULT '{}';
