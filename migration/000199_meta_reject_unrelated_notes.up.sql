-- #4433:フォロー関係も宛先も無いサーバーからinboxに届いた投稿 (Create・Announce) を
-- 受け取らないか (Elythia独自)。
--
-- 既定はtrue。既存のサーバーも、更新した時点で受け取らなくなる (運営者と合意済み)。
-- 列を足すだけで、TSが書いた値には触れない。TSは知らない列を読まない。
ALTER TABLE "meta" ADD COLUMN IF NOT EXISTS "rejectUnrelatedNotes" boolean NOT NULL DEFAULT true;
