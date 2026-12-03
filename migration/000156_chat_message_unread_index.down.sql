-- CONCURRENTLYで作ったindexはCONCURRENTLYでdropして書き込みを止めない。
DROP INDEX CONCURRENTLY IF EXISTS "IDX_chat_message_toUserId_unread";
