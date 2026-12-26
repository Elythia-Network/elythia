-- 000038と同じ名前と定義の外部キーを戻す。
--
-- TS版から移したDBには元から無かったので戻さない。TS版が作った表は、000038には無い
-- 列"noteChannelId"を持つので、それで見分ける(000170のdownと同じ)。
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_attribute
        WHERE attrelid = '"note_unread"'::regclass
          AND attname = 'noteChannelId'
          AND NOT attisdropped
    ) AND NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = '"note_unread"'::regclass
          AND conname = 'note_unread_noteUserId_fkey'
    ) THEN
        ALTER TABLE "note_unread"
            ADD CONSTRAINT "note_unread_noteUserId_fkey"
            FOREIGN KEY ("noteUserId") REFERENCES "user"("id") ON DELETE CASCADE;
    END IF;
END
$$;
