-- 落とした索引を同じ定義で作り直す。
-- Elythiaで作ったDBには列note_unread."noteChannelId"が無いので、
-- あるときだけ作る。DOの中ではCONCURRENTLYが使えないので、
-- 普通のCREATE INDEXで作る(downはまれな操作で、
-- この表の書き込みを短いあいだ止める)。
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'note_unread' AND column_name = 'noteChannelId') THEN
    CREATE INDEX IF NOT EXISTS "IDX_6a57f051d82c6d4036c141e107" ON "note_unread" ("noteChannelId");
  END IF;
END $$;
