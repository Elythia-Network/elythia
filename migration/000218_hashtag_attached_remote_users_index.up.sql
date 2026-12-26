-- hashtagの"attachedRemoteUsersCount"に、0でない行だけの部分索引を張る。
--
-- 「みつける」の利用者の画面が、リモートの利用者の多い順にタグを引くのに使う。2本だけを
-- 部分索引にする理由と、本家と同じ名前にする理由は000217と同じ。
-- CONCURRENTLYで書き込みを止めずに作る(トランザクションの外でしか流せないので、
-- 1ファイル1文にする)。失敗したときの回復はdocs/deployment.mdの
-- 「大きな表にindexを足すmigration」にある。
CREATE INDEX CONCURRENTLY IF NOT EXISTS "IDX_0b03cbcd7e6a7ce068efa8ecc2" ON "hashtag" ("attachedRemoteUsersCount") WHERE "attachedRemoteUsersCount" <> 0;
