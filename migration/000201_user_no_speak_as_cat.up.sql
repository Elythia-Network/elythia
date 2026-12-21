-- #4499: 猫にしていても、投稿の文章を「にゃ」化しない設定 (Elythia独自)。
--
-- 否定の形で持ち、既定は false (今までどおり「にゃ」化する)。列を足すだけで、TSが
-- 書いた値には触れない。TSは知らない列を読まない。
ALTER TABLE "user" ADD COLUMN IF NOT EXISTS "noSpeakAsCat" boolean NOT NULL DEFAULT false;
