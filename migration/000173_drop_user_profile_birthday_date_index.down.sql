-- 落とした索引を同じ定義で作り直す。
-- Elythiaで作ったDBには関数get_birthday_dateが無いので、あるときだけ作る。
-- DOの中ではCONCURRENTLYが使えないので、
-- 普通のCREATE INDEXで作る(downはまれな操作で、
-- この表の書き込みを短いあいだ止める)。
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = current_schema() AND p.proname = 'get_birthday_date') THEN
    CREATE INDEX IF NOT EXISTS "IDX_USERPROFILE_BIRTHDAY_DATE" ON "user_profile" (get_birthday_date(birthday));
  END IF;
END $$;
