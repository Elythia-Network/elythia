-- アンテナの未読を、アンテナごとに1行で持つ表を作る(#4583)。
--
-- antenna_note_unread(000037)は、アンテナに合うノートが届くたびに1行を足し、持ち主が
-- そのアンテナを開くまで消さない。開かれないアンテナの行は、合うノートの数だけ増え
-- 続けていた。読むのは「未読があるか」だけなので、行の有無で足りる。
--
-- 同じ表に一意の索引を足して絞らないのは、たまった行を消し終えるまで索引を作れず、
-- その間に書かれた1行で作るのに失敗するため。ノートのidを持たないので、ノートの削除
-- でこの表を引くことも無くなる。
--
-- **表を作る文だけを置く。** 外部キーのために"antenna"と"user"に書き込みを止めるlockを
-- 取るので、行を移す文(000221)と同じトランザクションに入れない。
CREATE TABLE IF NOT EXISTS "antenna_unread" (
    "antennaId" varchar(32) PRIMARY KEY REFERENCES "antenna"("id") ON DELETE CASCADE,
    "userId" varchar(32) NOT NULL REFERENCES "user"("id") ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS "IDX_antenna_unread_userId" ON "antenna_unread" ("userId");
