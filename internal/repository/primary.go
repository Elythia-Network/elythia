package repository

import (
	"gorm.io/gorm"
	"gorm.io/plugin/dbresolver"
)

// OnPrimary returns a handle on db whose reads go to the primary even when
// read replicas are configured. A repository built on it reads its own writes.
//
// Clauses が返す *gorm.DB は使い回す前提の形ではない (GORM の chain method) ので、
// Session で包む。レプリカの無い構成では db と同じに振る舞う。
func OnPrimary(db *gorm.DB) *gorm.DB {
	return db.Clauses(dbresolver.Write).Session(&gorm.Session{})
}
