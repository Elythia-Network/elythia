-- CONCURRENTLYで作った索引はCONCURRENTLYで落として書き込みを止めない。
DROP INDEX CONCURRENTLY IF EXISTS "IDX_chat_message_toRoomId_id";
