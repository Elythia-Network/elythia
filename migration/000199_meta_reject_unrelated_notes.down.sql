-- data loss: 関係の無い投稿を受け取らないか (meta."rejectUnrelatedNotes") は失われる。戻した後は本家と同じく受け取る。
ALTER TABLE "meta" DROP COLUMN IF EXISTS "rejectUnrelatedNotes";
