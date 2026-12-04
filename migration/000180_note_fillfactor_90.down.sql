-- fillfactorを既定(100)に戻す。既に作られたページはそのまま。
ALTER TABLE "note" RESET (fillfactor);
